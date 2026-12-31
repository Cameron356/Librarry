package jobs

import (
	"context"
	"encoding/json"
	"time"

	"github.com/Cameron356/librarry/internal/store"
)

// JobDef describes one scheduled job type.
type JobDef struct {
	Name            string
	FirstDelay      time.Duration
	DefaultInterval time.Duration
}

// JobDefs lists the scheduled jobs in staggered first-run order.
var JobDefs = []JobDef{
	{"HealthCheck", 5 * time.Second, time.Hour},
	{"RefreshSeries", 60 * time.Second, 24 * time.Hour},
	{"ImportScan", 120 * time.Second, 2 * time.Minute},
	{"QueueSync", 30 * time.Second, 30 * time.Second},
	{"Backup", 15 * time.Minute, 24 * time.Hour},
	{"RSSSync", time.Hour, 14 * 24 * time.Hour},
	{"SearchMissing", 2 * time.Hour, 7 * 24 * time.Hour},
	{"NewReleases", 3 * time.Hour, 6 * time.Hour},
	{"LoanSync", 3 * time.Minute, time.Hour},
	{"ReturnDueLoans", 5 * time.Minute, 15 * time.Minute},
	{"HoldSync", 4 * time.Minute, 30 * time.Minute},
}

// ComputeNext returns when a job is next due.
// due = lastFinished + interval; if never finished, due = startedAt + firstDelay.
func ComputeNext(startedAt time.Time, lastFinished *time.Time, interval, firstDelay time.Duration) time.Time {
	if lastFinished != nil {
		return lastFinished.Add(interval)
	}
	return startedAt.Add(firstDelay)
}

// IntervalFor reads scheduler.<Name>.interval_seconds from settings, falling back to def.
func IntervalFor(ctx context.Context, d *store.DB, name string, def time.Duration) time.Duration {
	raw, err := d.GetSetting(ctx, "scheduler."+name+".interval_seconds")
	if err != nil {
		return def
	}
	var v any
	if json.Unmarshal([]byte(raw), &v) != nil {
		return def
	}
	switch t := v.(type) {
	case float64:
		if t > 0 {
			return time.Duration(t) * time.Second
		}
	case string:
		var n float64
		if json.Unmarshal([]byte(t), &n) == nil && n > 0 {
			return time.Duration(n) * time.Second
		}
	}
	return def
}

// JobSchedule is a scheduler row for GET /system/status.
type JobSchedule struct {
	Name            string  `json:"name"`
	IntervalSeconds int64   `json:"interval_seconds"`
	LastRunAt       *string `json:"last_run_at"`
	NextRunAt       string  `json:"next_run_at"`
}

// Schedules computes the scheduler table for a set of definitions at time now.
func Schedules(ctx context.Context, d *store.DB, startedAt, now time.Time) ([]JobSchedule, error) {
	out := []JobSchedule{}
	for _, def := range JobDefs {
		interval := IntervalFor(ctx, d, def.Name, def.DefaultInterval)
		last, err := d.LastFinishedJob(ctx, def.Name)
		if err != nil {
			return nil, err
		}
		var lastT *time.Time
		var lastStr *string
		if last != nil && last.FinishedAt != nil {
			if t, perr := time.Parse(store.TimeFormat, *last.FinishedAt); perr == nil {
				lastT = &t
			}
			v := *last.FinishedAt
			lastStr = &v
		}
		next := ComputeNext(startedAt, lastT, interval, def.FirstDelay)
		out = append(out, JobSchedule{
			Name:            def.Name,
			IntervalSeconds: int64(interval.Seconds()),
			LastRunAt:       lastStr,
			NextRunAt:       next.UTC().Format(store.TimeFormat),
		})
	}
	return out, nil
}

// Scheduler enqueues due jobs on a ticker.
type Scheduler struct {
	M         *Manager
	StartedAt time.Time
	// Now overrides time.Now for tests.
	Now func() time.Time
}

func NewScheduler(m *Manager) *Scheduler {
	return &Scheduler{M: m, StartedAt: time.Now().UTC()}
}

func (s *Scheduler) now() time.Time {
	if s.Now != nil {
		return s.Now()
	}
	return time.Now()
}

// Tick runs one scheduler pass and returns the names enqueued.
func (s *Scheduler) Tick(ctx context.Context) []string {
	enqueued := []string{}
	d := s.M.deps.DB
	if raw, err := d.GetSetting(ctx, "scheduler.enabled"); err == nil && raw == "false" {
		return enqueued
	}
	now := s.now().UTC()
	for _, def := range JobDefs {
		interval := IntervalFor(ctx, d, def.Name, def.DefaultInterval)
		last, err := d.LastFinishedJob(ctx, def.Name)
		if err != nil {
			continue
		}
		var lastT *time.Time
		if last != nil && last.FinishedAt != nil {
			if t, perr := time.Parse(store.TimeFormat, *last.FinishedAt); perr == nil {
				lastT = &t
			}
		}
		due := ComputeNext(s.StartedAt, lastT, interval, def.FirstDelay)
		if now.Before(due) {
			continue
		}
		active, err := d.ActiveJobByName(ctx, def.Name)
		if err != nil || active != nil {
			continue
		}
		_, dedup, err := s.M.Enqueue(ctx, store.JobInput{
			Name:         def.Name,
			TriggerSrc:   "scheduler",
			ScheduledFor: now.Format(store.TimeFormat),
		})
		if err != nil {
			s.M.deps.Log.Error("scheduler enqueue failed", "job", def.Name, "err", err)
			continue
		}
		if !dedup {
			enqueued = append(enqueued, def.Name)
		}
	}
	return enqueued
}

// Run loops on the configured tick until ctx is cancelled.
func (s *Scheduler) Run(ctx context.Context) {
	tick := 15 * time.Second
	if s.M.deps.Cfg != nil && s.M.deps.Cfg.Scheduler.Tick > 0 {
		tick = s.M.deps.Cfg.Scheduler.Tick
	}
	t := time.NewTicker(tick)
	defer t.Stop()
	// First pass shortly after start so tests with small ticks see it quickly.
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			s.Tick(ctx)
		}
	}
}
