package jobs

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"runtime/debug"
	"sync"
	"time"

	"github.com/Cameron356/librarry/internal/config"
	"github.com/Cameron356/librarry/internal/crypto"
	"github.com/Cameron356/librarry/internal/grab"
	"github.com/Cameron356/librarry/internal/store"
)

// Deps holds the shared dependencies passed to job handlers.
type Deps struct {
	DB      *store.DB
	Cfg     *config.Settings
	Box     *crypto.Box
	Log     *slog.Logger
	Version string
	// Remote overrides the ssh ingest/Kavita pipeline for tests; nil uses the
	// real internal/ingest + internal/kavita implementation.
	Remote RemotePipeline
	// GrabEnv overrides grab/QueueSync seams (tests); DB/Cfg/Box/Remote/Now
	// are filled from Deps when unset.
	GrabEnv *grab.Env
	// EnqueueQueueSync enqueues a deduped QueueSync job after a grab.
	EnqueueQueueSync func(ctx context.Context)
	// HTTPClient overrides notification/webhook HTTP calls (tests).
	HTTPClient *http.Client
	// Now overrides time.Now for tests.
	Now func() time.Time
}

func (d *Deps) now() time.Time {
	if d.Now != nil {
		return d.Now()
	}
	return time.Now()
}

// Handler executes one job.
type Handler func(ctx context.Context, j *store.Job, d *Deps, l *Logger) (any, error)

// ErrJobCancelled is returned when a job's context was cancelled.
var ErrJobCancelled = errors.New("job cancelled")

// Manager owns the single worker goroutine and job cancellation.
type Manager struct {
	deps     Deps
	mu       sync.RWMutex
	wake     chan struct{}
	stopCh   chan struct{}
	baseCtx  context.Context
	cancel   context.CancelFunc
	handlers map[string]Handler
	running  map[int64]context.CancelFunc
	wg       sync.WaitGroup
	started  bool
	stopped  bool
	// CurrentJobID is the job the worker is running (0 when idle); tests read it.
	CurrentJobID int64
}

// NewManager builds a manager with the phase-2 handlers registered.
func NewManager(deps Deps) *Manager {
	if deps.Log == nil {
		deps.Log = slog.Default()
	}
	m := &Manager{
		deps:     deps,
		wake:     make(chan struct{}, 1),
		stopCh:   make(chan struct{}),
		handlers: map[string]Handler{},
		running:  map[int64]context.CancelFunc{},
	}
	m.handlers["RefreshSeries"] = handleRefreshSeries
	m.handlers["SearchMissing"] = handleSearchMissing
	m.handlers["SearchSeries"] = handleSearchMissing
	m.handlers["RSSSync"] = handleRSSSync
	m.handlers["ImportScan"] = handleImportScan
	m.handlers["Backup"] = handleBackup
	m.handlers["HealthCheck"] = handleHealthCheck
	m.handlers["QueueSync"] = handleQueueSync
	m.handlers["NewReleases"] = handleNewReleases
	m.handlers["LoanSync"] = handleLoanSync
	m.handlers["ReturnDueLoans"] = handleReturnDueLoans
	m.handlers["HoldSync"] = handleHoldSync
	return m
}

// Register replaces the handler for a job name (tests).
func (m *Manager) Register(name string, h Handler) {
	m.mu.Lock()
	m.handlers[name] = h
	m.mu.Unlock()
}

// Start requeues crashed running jobs and launches the worker goroutine.
func (m *Manager) Start(ctx context.Context) {
	m.mu.Lock()
	if m.started {
		m.mu.Unlock()
		return
	}
	m.started = true
	m.baseCtx, m.cancel = context.WithCancel(context.Background())
	m.mu.Unlock()
	if n, err := m.deps.DB.RequeueRunningOnStart(ctx); err == nil && n > 0 {
		m.deps.Log.Warn("requeued interrupted jobs", "count", n)
	}
	m.wg.Add(1)
	go m.worker()
	m.Wake()
}

// Wake nudges the worker.
func (m *Manager) Wake() {
	select {
	case m.wake <- struct{}{}:
	default:
	}
}

// Stop cancels the running job context and waits for the worker to exit.
func (m *Manager) Stop() {
	m.mu.Lock()
	if !m.started || m.stopped {
		m.mu.Unlock()
		return
	}
	m.stopped = true
	if m.cancel != nil {
		m.cancel()
	}
	close(m.stopCh)
	m.mu.Unlock()
	m.wg.Wait()
}

// Enqueue adds a queued job (deduping against an active job of the same name).
func (m *Manager) Enqueue(ctx context.Context, in store.JobInput) (*store.Job, bool, error) {
	j, dedup, err := m.deps.DB.EnqueueJob(ctx, in)
	if err != nil {
		return nil, false, err
	}
	if !dedup {
		m.Wake()
	}
	return j, dedup, nil
}

// Cancel cancels a queued job (mark cancelled) or signals a running job's context.
func (m *Manager) Cancel(ctx context.Context, id int64) (*store.Job, error) {
	j, err := m.deps.DB.GetJob(ctx, id)
	if err != nil {
		return nil, err
	}
	switch j.Status {
	case "queued":
		if err := m.deps.DB.CancelJob(ctx, id, "cancelled by request"); err != nil {
			return nil, err
		}
		return m.deps.DB.GetJob(ctx, id)
	case "running":
		m.mu.Lock()
		cancel := m.running[id]
		m.mu.Unlock()
		if cancel != nil {
			cancel()
		}
		// Wait briefly for the worker to mark the row cancelled.
		deadline := time.Now().Add(3 * time.Second)
		for time.Now().Before(deadline) {
			if cur, gerr := m.deps.DB.GetJob(ctx, id); gerr == nil {
				if cur.Status != "running" {
					return cur, nil
				}
			}
			time.Sleep(50 * time.Millisecond)
		}
		return m.deps.DB.GetJob(ctx, id)
	default:
		return j, ErrJobNotCancellable
	}
}

// ErrJobNotCancellable is returned when cancelling a terminal job.
var ErrJobNotCancellable = errors.New("job is already terminal")

func (m *Manager) worker() {
	defer m.wg.Done()
	ticker := time.NewTicker(2 * time.Second)
	defer ticker.Stop()
	for {
		select {
		case <-m.stopCh:
			return
		case <-m.wake:
		case <-ticker.C:
		}
		for {
			m.mu.RLock()
			stopped := m.stopped
			m.mu.RUnlock()
			if stopped {
				return
			}
			ctx := context.Background()
			j, err := m.deps.DB.ClaimJob(ctx)
			if err != nil {
				m.deps.Log.Error("claim job failed", "err", err)
				break
			}
			if j == nil {
				break
			}
			m.runJob(j)
		}
	}
}

func (m *Manager) runJob(j *store.Job) {
	logger := NewLogger(m.deps.Log.With("job_id", j.ID, "job_name", j.Name), j.Name)
	logger.Logf("start %s job_id=%d attempt=%d/%d", j.Name, j.ID, j.Attempts, j.MaxAttempts)
	startedAt := store.Now()
	if j.StartedAt != nil {
		startedAt = *j.StartedAt
	}
	m.mu.Lock()
	ctx, cancel := context.WithCancel(m.baseCtx)
	m.running[j.ID] = cancel
	m.CurrentJobID = j.ID
	handler := m.handlers[j.Name]
	m.mu.Unlock()
	defer func() {
		cancel()
		m.mu.Lock()
		delete(m.running, j.ID)
		m.CurrentJobID = 0
		m.mu.Unlock()
	}()

	var result any
	var runErr error
	if handler == nil {
		runErr = fmt.Errorf("unknown job handler %s", j.Name)
	} else {
		func() {
			defer func() {
				if rec := recover(); rec != nil {
					runErr = fmt.Errorf("panic: %v", rec)
					logger.Logf("panic: %v\n%s", rec, string(debug.Stack()))
				}
			}()
			result, runErr = handler(ctx, j, &m.deps, logger)
		}()
	}

	now := m.deps.now().UTC()
	if runErr == nil {
		raw, _ := json.Marshal(result)
		if len(raw) == 0 {
			raw = []byte("{}")
		}
		msg := summaryMessage(result)
		logger.Logf("succeeded: %s", msg)
		_ = m.deps.DB.FinishJob(context.Background(), j.ID, startedAt, string(raw), msg, logger.String())
		m.deps.Log.Info("job succeeded", "job_id", j.ID, "name", j.Name, "result", string(raw))
		return
	}
	if ctx.Err() != nil || errors.Is(runErr, ErrJobCancelled) {
		logger.Logf("cancelled: %v", runErr)
		_ = m.deps.DB.SetJobCancelled(context.Background(), j.ID, startedAt, "cancelled: "+runErr.Error(), logger.String())
		m.deps.Log.Info("job cancelled", "job_id", j.ID, "name", j.Name)
		return
	}
	logger.Logf("failed: %v", runErr)
	if j.Attempts < j.MaxAttempts {
		delay := 30 * time.Second << uint(j.Attempts-1)
		if delay > 15*time.Minute {
			delay = 15 * time.Minute
		}
		sched := now.Add(delay).Format(store.TimeFormat)
		_ = m.deps.DB.RetryJob(context.Background(), j.ID, sched, runErr.Error(), logger.String())
		m.deps.Log.Warn("job will retry", "job_id", j.ID, "name", j.Name, "attempt", j.Attempts,
			"max_attempts", j.MaxAttempts, "next", sched, "err", runErr)
		return
	}
	_ = m.deps.DB.FailJob(context.Background(), j.ID, startedAt, runErr.Error(), logger.String())
	m.deps.Log.Error("job failed", "job_id", j.ID, "name", j.Name, "err", runErr)
}

func summaryMessage(result any) string {
	switch r := result.(type) {
	case map[string]any:
		if m, ok := r["message"].(string); ok && m != "" {
			return m
		}
	}
	raw, _ := json.Marshal(result)
	s := string(raw)
	if len(s) > 400 {
		s = s[:400]
	}
	return s
}
