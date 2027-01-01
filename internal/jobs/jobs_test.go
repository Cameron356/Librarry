package jobs

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Cameron356/librarry/internal/config"
	"github.com/Cameron356/librarry/internal/crypto"
	"github.com/Cameron356/librarry/internal/store"
)

type jobEnv struct {
	DB   *store.DB
	Cfg  *config.Settings
	Box  *crypto.Box
	Deps Deps
	Stub *httptest.Server
	Home string
}

const stubMD5 = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"

func libgenStubHandler() http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if strings.Contains(r.URL.RawQuery, "req=") || strings.Contains(r.URL.Path, "index.php") {
			fmt.Fprintf(w, `<html><table><tr>
<td><a href="edition.php?id=1">Levon Cade Run</a></td><td>Chuck Dixon</td><td>x</td><td>2010</td><td>English</td><td>x</td><td>1 Mb</td><td>epub</td><td><a href="ads.php?md5=%s">ads</a></td>
</tr></table></html>`, stubMD5)
			return
		}
		w.WriteHeader(200)
		_, _ = w.Write([]byte("<html>libgen</html>"))
	}
}

func newJobEnv(t *testing.T) *jobEnv {
	t.Helper()
	home := t.TempDir()
	stub := httptest.NewServer(libgenStubHandler())
	t.Cleanup(stub.Close)
	cfg := &config.Settings{
		Home:           home,
		Work:           filepath.Join(home, "work"),
		Logs:           filepath.Join(home, "logs"),
		Backend:        "local",
		LibraryDir:     filepath.Join(home, "library"),
		LibgenBase:     stub.URL,
		LibgenFallback: stub.URL,
		DatabasePath:   filepath.Join(home, "librarry.db"),
		API: config.APIConfig{
			Listen: "127.0.0.1:0", RequestLog: true,
			ReadTimeout: 30 * time.Second, WriteTimeout: 120 * time.Second, ShutdownGrace: 5 * time.Second,
		},
		Auth: config.AuthConfig{
			Mode: "local", CookieName: "librarry_session", SessionTTL: time.Hour,
			AdminUsername: "admin",
		},
		Scheduler: config.SchedulerConfig{Enabled: true, Tick: time.Second},
	}
	if err := cfg.Ensure(); err != nil {
		t.Fatal(err)
	}
	config.SetActive(cfg)
	ctx := context.Background()
	db, err := store.Open(ctx, cfg.DatabasePath)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	key, err := crypto.LoadOrCreateKey(filepath.Join(home, "secret.key"))
	if err != nil {
		t.Fatal(err)
	}
	box, _ := crypto.NewBox(key)
	return &jobEnv{
		DB: db, Cfg: cfg, Box: box, Stub: stub, Home: home,
		Deps: Deps{DB: db, Cfg: cfg, Box: box, Version: "0.2.0"},
	}
}

func (e *jobEnv) mkSeries(t *testing.T, name, author string, match []string, lastNum *int64) *store.Series {
	t.Helper()
	ctx := context.Background()
	s := &store.Series{Name: name, Author: author, Match: match, Monitored: true,
		Status: "continuing", LastNum: lastNum, Sources: []string{"api"}}
	if author != "" {
		if id, n, err := e.DB.EnsureAuthor(ctx, author); err == nil {
			s.AuthorID = &id
			s.Author = n
		}
	}
	if err := e.DB.CreateSeries(ctx, s); err != nil {
		t.Fatal(err)
	}
	return s
}

func TestEnqueueDedupe(t *testing.T) {
	e := newJobEnv(t)
	m := NewManager(e.Deps)
	ctx := context.Background()
	j1, dedup, err := m.Enqueue(ctx, store.JobInput{Name: "Backup", TriggerSrc: "api"})
	if err != nil || dedup {
		t.Fatalf("first enqueue: dedup=%v err=%v", dedup, err)
	}
	j2, dedup, err := m.Enqueue(ctx, store.JobInput{Name: "Backup", TriggerSrc: "api"})
	if err != nil || !dedup || j2.ID != j1.ID {
		t.Fatalf("second enqueue: id=%d dedup=%v err=%v", j2.ID, dedup, err)
	}
	// Different name is not deduped.
	j3, dedup, _ := m.Enqueue(ctx, store.JobInput{Name: "HealthCheck", TriggerSrc: "api"})
	if dedup || j3.ID == j1.ID {
		t.Fatalf("HealthCheck should not dedupe with Backup")
	}
	// Once terminal, the same name can be enqueued again.
	if err := e.DB.CancelJob(ctx, j1.ID, "test"); err != nil {
		t.Fatal(err)
	}
	j4, dedup, _ := m.Enqueue(ctx, store.JobInput{Name: "Backup", TriggerSrc: "api"})
	if dedup || j4.ID == j1.ID {
		t.Fatalf("terminal job should not block new enqueue")
	}
}

func TestClaimOrder(t *testing.T) {
	e := newJobEnv(t)
	ctx := context.Background()
	now := time.Now().UTC()
	// Clear seeded nothing; jobs table empty.
	mk := func(name string, prio int, sched time.Time) *store.Job {
		j, _, err := e.DB.EnqueueJob(ctx, store.JobInput{
			Name: name, Priority: prio, ScheduledFor: sched.Format(store.TimeFormat), TriggerSrc: "manual",
		})
		if err != nil {
			t.Fatal(err)
		}
		return j
	}
	low := mk("RefreshSeries", 0, now.Add(-10*time.Second))
	early := mk("ImportScan", 0, now.Add(-20*time.Second))
	high := mk("HealthCheck", 10, now)
	first, err := e.DB.ClaimJob(ctx)
	if err != nil || first == nil || first.ID != high.ID {
		t.Fatalf("first claim = %v err=%v want %d", first, err, high.ID)
	}
	second, err := e.DB.ClaimJob(ctx)
	if err != nil || second == nil || second.ID != early.ID {
		t.Fatalf("second claim = %v err=%v want %d", second, err, early.ID)
	}
	third, err := e.DB.ClaimJob(ctx)
	if err != nil || third == nil || third.ID != low.ID {
		t.Fatalf("third claim = %v err=%v want %d", third, err, low.ID)
	}
	// Future job not claimed yet.
	future := mk("Backup", 0, now.Add(time.Hour))
	none, err := e.DB.ClaimJob(ctx)
	if err != nil || none != nil {
		t.Fatalf("future job claimed: %v err=%v (future id %d)", none, err, future.ID)
	}
}

func waitForJob(t *testing.T, db *store.DB, id int64, statuses ...string) *store.Job {
	t.Helper()
	want := map[string]bool{}
	for _, s := range statuses {
		want[s] = true
	}
	deadline := time.Now().Add(8 * time.Second)
	var last *store.Job
	for time.Now().Before(deadline) {
		j, err := db.GetJob(context.Background(), id)
		if err == nil {
			last = j
			if want[j.Status] {
				return j
			}
		}
		time.Sleep(25 * time.Millisecond)
	}
	t.Fatalf("job %d did not reach %v (last=%+v)", id, statuses, last)
	return nil
}

func TestRetryBackoffToFailed(t *testing.T) {
	e := newJobEnv(t)
	ctx := context.Background()
	e.Cfg.Scheduler.Enabled = false
	m := NewManager(e.Deps)
	m.Register("HealthCheck", func(ctx context.Context, j *store.Job, d *Deps, l *Logger) (any, error) {
		return nil, fmt.Errorf("boom")
	})
	m.Start(ctx)
	t.Cleanup(m.Stop)
	j, _, err := m.Enqueue(ctx, store.JobInput{Name: "HealthCheck", TriggerSrc: "api", MaxAttempts: 2})
	if err != nil {
		t.Fatal(err)
	}
	// First attempt fails -> requeued with backoff ~30s.
	deadline := time.Now().Add(8 * time.Second)
	for time.Now().Before(deadline) {
		j, _ = e.DB.GetJob(ctx, j.ID)
		if j != nil && j.Status == "queued" && j.Attempts >= 1 {
			break
		}
		time.Sleep(25 * time.Millisecond)
	}
	if j.Attempts != 1 || j.Message != "boom" {
		t.Fatalf("after first failure: attempts=%d message=%q status=%s", j.Attempts, j.Message, j.Status)
	}
	sched, err := time.Parse(store.TimeFormat, j.ScheduledFor)
	if err != nil {
		t.Fatal(err)
	}
	delta := time.Until(sched)
	if delta < 20*time.Second || delta > 45*time.Second {
		t.Fatalf("backoff delta=%v want ~30s", delta)
	}
	// Fast-forward the schedule and wake the worker.
	_, err = e.DB.Exec(`UPDATE jobs SET scheduled_for = ? WHERE id = ?`,
		time.Now().UTC().Add(-time.Second).Format(store.TimeFormat), j.ID)
	if err != nil {
		t.Fatal(err)
	}
	m.Wake()
	j = waitForJob(t, e.DB, j.ID, "failed")
	if j.Attempts != 2 || j.Message != "boom" || j.FinishedAt == nil {
		t.Fatalf("after final failure: %+v", j)
	}
}

func TestCrashRecoveryRequeues(t *testing.T) {
	e := newJobEnv(t)
	ctx := context.Background()
	// Simulate a crashed running job.
	res, err := e.DB.ExecContext(ctx,
		`INSERT INTO jobs(name, args, status, attempts, max_attempts, trigger_src, scheduled_for, started_at)
		 VALUES('RefreshSeries', '{}', 'running', 1, 2, 'manual', ?, ?)`, store.Now(), store.Now())
	if err != nil {
		t.Fatal(err)
	}
	id, _ := res.LastInsertId()
	m := NewManager(e.Deps)
	m.Register("RefreshSeries", func(ctx context.Context, j *store.Job, d *Deps, l *Logger) (any, error) {
		return map[string]any{"ok": true}, nil
	})
	m.Start(ctx)
	t.Cleanup(m.Stop)
	j := waitForJob(t, e.DB, id, "succeeded")
	if j.Attempts != 2 {
		t.Fatalf("attempts=%d want 2 (requeued job gets claimed once more)", j.Attempts)
	}
}

func TestCancelQueuedAndRunning(t *testing.T) {
	e := newJobEnv(t)
	ctx := context.Background()
	m := NewManager(e.Deps)
	// Queued: schedule in the future so it is not claimed.
	j, _, err := e.DB.EnqueueJob(ctx, store.JobInput{
		Name: "Backup", TriggerSrc: "manual",
		ScheduledFor: time.Now().UTC().Add(time.Hour).Format(store.TimeFormat),
	})
	if err != nil {
		t.Fatal(err)
	}
	got, err := m.Cancel(ctx, j.ID)
	if err != nil || got.Status != "cancelled" {
		t.Fatalf("cancel queued: %+v err=%v", got, err)
	}
	// Terminal -> not cancellable.
	if _, err := m.Cancel(ctx, j.ID); err != ErrJobNotCancellable {
		t.Fatalf("expected ErrJobNotCancellable, got %v", err)
	}
	// Running: handler blocks until ctx done.
	started := make(chan struct{})
	m.Register("HealthCheck", func(ctx context.Context, j *store.Job, d *Deps, l *Logger) (any, error) {
		close(started)
		<-ctx.Done()
		return nil, ctx.Err()
	})
	m.Start(ctx)
	t.Cleanup(m.Stop)
	runJob, _, err := m.Enqueue(ctx, store.JobInput{Name: "HealthCheck", TriggerSrc: "api"})
	if err != nil {
		t.Fatal(err)
	}
	select {
	case <-started:
	case <-time.After(5 * time.Second):
		t.Fatal("handler did not start")
	}
	got, err = m.Cancel(ctx, runJob.ID)
	if err != nil || got.Status != "cancelled" {
		t.Fatalf("cancel running: %+v err=%v", got, err)
	}
}

func TestPanicRecovery(t *testing.T) {
	e := newJobEnv(t)
	ctx := context.Background()
	m := NewManager(e.Deps)
	m.Register("HealthCheck", func(ctx context.Context, j *store.Job, d *Deps, l *Logger) (any, error) {
		panic("kaboom")
	})
	m.Start(ctx)
	t.Cleanup(m.Stop)
	j, _, _ := m.Enqueue(ctx, store.JobInput{Name: "HealthCheck", TriggerSrc: "api", MaxAttempts: 1})
	got := waitForJob(t, e.DB, j.ID, "failed")
	if !strings.Contains(got.Message, "panic: kaboom") {
		t.Fatalf("message=%q", got.Message)
	}
}

func TestSchedulerDueCalculationAndStagger(t *testing.T) {
	e := newJobEnv(t)
	ctx := context.Background()
	m := NewManager(e.Deps)
	t0 := time.Date(2026, 12, 31, 12, 0, 0, 0, time.UTC)
	sched := NewScheduler(m)
	sched.StartedAt = t0
	now := t0
	sched.Now = func() time.Time { return now }

	// No jobs due at t0.
	if got := sched.Tick(ctx); len(got) != 0 {
		t.Fatalf("jobs due at t0: %v", got)
	}
	// HealthCheck first delay is 5s.
	now = t0.Add(4 * time.Second)
	if got := sched.Tick(ctx); len(got) != 0 {
		t.Fatalf("due at t0+4s: %v", got)
	}
	now = t0.Add(6 * time.Second)
	got := sched.Tick(ctx)
	if len(got) != 1 || got[0] != "HealthCheck" {
		t.Fatalf("due at t0+6s: %v", got)
	}
	j, _ := e.DB.ActiveJobByName(ctx, "HealthCheck")
	if j == nil || j.TriggerSrc != "scheduler" {
		t.Fatalf("scheduled job=%+v", j)
	}
	// Active job blocks a second enqueue on the next tick.
	if got := sched.Tick(ctx); len(got) != 0 {
		t.Fatalf("duplicate scheduler enqueue: %v", got)
	}
	// RefreshSeries stagger 60s and QueueSync first-run 30s are both due.
	now = t0.Add(61 * time.Second)
	got = sched.Tick(ctx)
	if len(got) != 2 || got[0] != "RefreshSeries" || got[1] != "QueueSync" {
		t.Fatalf("due at t0+61s: %v", got)
	}
	// ImportScan stagger 120s.
	now = t0.Add(121 * time.Second)
	got = sched.Tick(ctx)
	if len(got) != 1 || got[0] != "ImportScan" {
		t.Fatalf("due at t0+121s: %v", got)
	}
	// Backup 15m, RSSSync 1h, SearchMissing 2h.
	now = t0.Add(15*time.Minute + time.Second)
	got = sched.Tick(ctx)
	if !containsStr(got, "Backup") {
		t.Fatalf("due at t0+15m: %v", got)
	}
	now = t0.Add(time.Hour + time.Second)
	if got := sched.Tick(ctx); !containsStr(got, "RSSSync") {
		t.Fatalf("due at t0+1h: %v", got)
	}
	now = t0.Add(2*time.Hour + time.Second)
	if got := sched.Tick(ctx); !containsStr(got, "SearchMissing") {
		t.Fatalf("due at t0+2h: %v", got)
	}

	// Schedules() exposes last_run_at/next_run_at and settings-driven intervals.
	_ = e.DB.SetSetting(ctx, "scheduler.ImportScan.interval_seconds", "600")
	rows, err := Schedules(ctx, e.DB, t0, now)
	if err != nil {
		t.Fatal(err)
	}
	byName := map[string]JobSchedule{}
	for _, r := range rows {
		byName[r.Name] = r
	}
	if byName["ImportScan"].IntervalSeconds != 600 {
		t.Fatalf("ImportScan interval=%d want 600", byName["ImportScan"].IntervalSeconds)
	}
	if byName["SearchMissing"].NextRunAt != t0.Add(2*time.Hour).Format(store.TimeFormat) {
		t.Fatalf("SearchMissing next=%s", byName["SearchMissing"].NextRunAt)
	}
	// After a finish, due = last finished + interval.
	fin := t0.Add(30 * time.Second).Format(store.TimeFormat)
	_, _ = e.DB.Exec(`UPDATE jobs SET status='succeeded', finished_at=? WHERE name='HealthCheck'`, fin)
	next := ComputeNext(t0, ptrTime(t0.Add(30*time.Second)), time.Hour, 5*time.Second)
	if !next.Equal(t0.Add(time.Hour + 30*time.Second)) {
		t.Fatalf("ComputeNext=%v", next)
	}
}

func ptrTime(t time.Time) *time.Time { return &t }

func TestSearchMissingHandlerCreatesQueueAndHistory(t *testing.T) {
	e := newJobEnv(t)
	ctx := context.Background()
	s := e.mkSeries(t, "Levon Cade", "Chuck Dixon", []string{"cade", "levon"}, nil)
	j := &store.Job{ID: 99, Name: "SearchMissing", SeriesID: &s.ID, Args: `{"grab":false,"limit":2}`}
	log := NewLogger(nil, "SearchMissing")
	counts, err := e.DB.TableCounts(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if counts["queue"] != 0 {
		t.Fatalf("queue not empty: %d", counts["queue"])
	}
	res, err := handleSearchMissing(ctx, j, &e.Deps, log)
	if err != nil {
		t.Fatal(err)
	}
	m := res.(map[string]any)
	if m["queued"].(int) < 1 || m["series_scanned"].(int) != 1 {
		t.Fatalf("result=%v", m)
	}
	items, total, err := e.DB.ListQueue(ctx, store.QueueFilter{Limit: 10})
	if err != nil || total < 1 {
		t.Fatalf("queue rows total=%d err=%v", total, err)
	}
	q := items[0]
	if q.Status != "pending" || q.CandidateMD5 != stubMD5 {
		t.Fatalf("queue item=%+v", q)
	}
	if q.Pick == "" || q.Candidates == "[]" || q.Queries == "[]" {
		t.Fatalf("pick/candidates/queries not populated: %+v", q)
	}
	var pick map[string]any
	if err := json.Unmarshal([]byte(q.Pick), &pick); err != nil || pick["md5"] != stubMD5 {
		t.Fatalf("pick=%s err=%v", q.Pick, err)
	}
	hist, htotal, err := e.DB.ListHistory(ctx, store.HistoryFilter{EventType: "search", Limit: 10})
	if err != nil || htotal < 1 {
		t.Fatalf("history search total=%d err=%v", htotal, err)
	}
	if hist[0].Title == "" || hist[0].Series != "Levon Cade" {
		t.Fatalf("history=%+v", hist[0])
	}
	var hdata map[string]any
	if err := json.Unmarshal([]byte(hist[0].Data), &hdata); err != nil {
		t.Fatalf("history data bad: %v", err)
	}
	if hdata["origin"] != "job" || hdata["md5"] != stubMD5 {
		t.Fatalf("history data=%v", hdata)
	}
	// Books were created for the candidate.
	books, btotal, _ := e.DB.ListBooks(ctx, store.BookFilter{SeriesID: &s.ID, Limit: 10})
	if btotal < 1 || books[0].Title == "" {
		t.Fatalf("book not created: total=%d", btotal)
	}
	// Second run: owned tokens suppress the same candidate.
	res2, err := handleSearchMissing(ctx, j, &e.Deps, log)
	if err != nil {
		t.Fatal(err)
	}
	if res2.(map[string]any)["queued"].(int) != 0 {
		t.Fatalf("second run queued=%v (owned filter failed)", res2)
	}
}

func TestImportScanHandler(t *testing.T) {
	e := newJobEnv(t)
	ctx := context.Background()
	s := e.mkSeries(t, "Levon Cade", "Chuck Dixon", nil, nil)
	b := &store.Book{SeriesID: &s.ID, Title: "Run", SeriesIndexRaw: "3", Author: "Chuck Dixon", Monitored: true, Status: "wanted"}
	if err := e.DB.CreateBook(ctx, b); err != nil {
		t.Fatal(err)
	}
	libPath := filepath.Join(e.Cfg.LibraryDir, "Chuck Dixon", "Levon Cade", "Levon Cade 03 - Run - Chuck Dixon.epub")
	if err := os.MkdirAll(filepath.Dir(libPath), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(libPath, []byte("fake epub bytes"), 0o644); err != nil {
		t.Fatal(err)
	}
	q := &store.QueueItem{
		BookID: &b.ID, SeriesID: &s.ID, Series: s.Name, Num: "3", Title: "Run", Author: "Chuck Dixon",
		ItemKey: s.Name + "|Run", Status: "completed", Stage: "verified", Verified: false,
		LibraryPath: libPath, Ext: "epub", CandidateMD5: stubMD5, Source: "libgen-direct",
	}
	if err := e.DB.CreateQueueItem(ctx, q); err != nil {
		t.Fatal(err)
	}
	// Add a second row whose file is missing.
	b2 := &store.Book{SeriesID: &s.ID, Title: "Missing Thing", Author: "Chuck Dixon", Monitored: true, Status: "wanted"}
	_ = e.DB.CreateBook(ctx, b2)
	q2 := &store.QueueItem{
		BookID: &b2.ID, SeriesID: &s.ID, Series: s.Name, Title: "Missing Thing", Author: "Chuck Dixon",
		ItemKey: s.Name + "|Missing Thing", Status: "completed", Stage: "verified",
		LibraryPath: filepath.Join(e.Cfg.LibraryDir, "nope.epub"), Ext: "epub", Source: "libgen-direct",
	}
	_ = e.DB.CreateQueueItem(ctx, q2)

	j := &store.Job{ID: 7, Name: "ImportScan"}
	log := NewLogger(nil, "ImportScan")
	res, err := handleImportScan(ctx, j, &e.Deps, log)
	if err != nil {
		t.Fatal(err)
	}
	m := res.(map[string]any)
	if m["imported"].(int) != 1 || m["missing_file"].(int) != 1 {
		t.Fatalf("result=%v", m)
	}
	f, err := e.DB.GetFileByPath(ctx, libPath)
	if err != nil || !f.Verified || !f.ExistsFlag {
		t.Fatalf("file row=%+v err=%v", f, err)
	}
	qAfter, _ := e.DB.GetQueueItem(ctx, q.ID)
	if !qAfter.Verified || qAfter.Status != "completed" || qAfter.Stage != "verified" {
		t.Fatalf("queue row=%+v", qAfter)
	}
	bAfter, _ := e.DB.GetBook(ctx, b.ID)
	if bAfter.Status != "imported" {
		t.Fatalf("book status=%s", bAfter.Status)
	}
	has, err := e.DB.HasImportedHistory(ctx, b.ID, libPath)
	if err != nil || !has {
		t.Fatalf("imported history missing: %v", err)
	}
	// Second run: already_imported, no duplicate history.
	res2, err := handleImportScan(ctx, j, &e.Deps, log)
	if err != nil {
		t.Fatal(err)
	}
	m2 := res2.(map[string]any)
	if m2["imported"].(int) != 0 || m2["already_imported"].(int) != 1 {
		t.Fatalf("second run result=%v", m2)
	}
	_, htotal, _ := e.DB.ListHistory(ctx, store.HistoryFilter{EventType: "imported", BookID: &b.ID, Limit: 10})
	if htotal != 1 {
		t.Fatalf("imported history count=%d want 1", htotal)
	}
}

func TestBackupHandlerAndPrune(t *testing.T) {
	e := newJobEnv(t)
	ctx := context.Background()
	if err := e.mkSeriesHelper("Levon Cade", "Chuck Dixon"); err != nil {
		t.Fatal(err)
	}
	_ = e.DB.SetSetting(ctx, "backup.keep", "2")
	now := time.Date(2026, 12, 31, 20, 0, 0, 0, time.UTC)
	e.Deps.Now = func() time.Time { return now }
	log := NewLogger(nil, "Backup")
	paths := []string{}
	for i := 0; i < 3; i++ {
		now = now.Add(time.Second)
		res, err := handleBackup(ctx, &store.Job{ID: int64(i + 1), Name: "Backup"}, &e.Deps, log)
		if err != nil {
			t.Fatalf("backup %d: %v", i, err)
		}
		m := res.(map[string]any)
		p := m["path"].(string)
		paths = append(paths, p)
		if st, err := os.Stat(p); err != nil || st.Size() == 0 {
			t.Fatalf("backup file missing: %v", err)
		}
		keyCopy := strings.TrimSuffix(p, ".db") + "-secret.key"
		st, err := os.Stat(keyCopy)
		if err != nil {
			t.Fatalf("key copy missing: %v", err)
		}
		if st.Mode().Perm() != 0o600 {
			t.Fatalf("key copy mode=%o", st.Mode().Perm())
		}
	}
	// keep=2: oldest pruned.
	if _, err := os.Stat(paths[0]); !os.IsNotExist(err) {
		t.Fatalf("oldest backup not pruned")
	}
	entries, _ := os.ReadDir(filepath.Join(e.Home, "backups"))
	dbCount := 0
	for _, en := range entries {
		if strings.HasSuffix(en.Name(), ".db") {
			dbCount++
		}
	}
	if dbCount != 2 {
		t.Fatalf("db backups kept=%d want 2", dbCount)
	}
	// Newest backup is a restorable DB.
	fresh, err := store.Open(ctx, paths[2])
	if err != nil {
		t.Fatalf("restore failed: %v", err)
	}
	defer fresh.Close()
	v, _ := fresh.UserVersion(ctx)
	if v != 5 {
		t.Fatalf("restored schema version=%d", v)
	}
	_, total, err := fresh.ListSeries(ctx, store.SeriesFilter{Limit: 10})
	if err != nil || total != 1 {
		t.Fatalf("restored series total=%d err=%v", total, err)
	}
	// Backup output should not contain the secret key material.
	if strings.Contains(log.String(), "secret.key") && strings.Contains(log.String(), "0000") {
		t.Fatal("backup log suspicious")
	}
}

func (e *jobEnv) mkSeriesHelper(name, author string) error {
	s := &store.Series{Name: name, Author: author, Monitored: true, Status: "continuing", Sources: []string{"api"}}
	return e.DB.CreateSeries(context.Background(), s)
}

func TestHealthCheckHandler(t *testing.T) {
	e := newJobEnv(t)
	ctx := context.Background()
	log := NewLogger(nil, "HealthCheck")
	res, err := handleHealthCheck(ctx, &store.Job{ID: 1, Name: "HealthCheck"}, &e.Deps, log)
	if err != nil {
		t.Fatal(err)
	}
	m := res.(map[string]any)
	if m["status"] != "ok" {
		t.Fatalf("health=%v", m)
	}
	if _, err := e.DB.GetSetting(ctx, "health.last"); err != nil {
		t.Fatalf("health.last not stored: %v", err)
	}
	if _, err := e.DB.GetSetting(ctx, "health.last_at"); err != nil {
		t.Fatalf("health.last_at not stored: %v", err)
	}
}

func TestRefreshSeriesHandler(t *testing.T) {
	e := newJobEnv(t)
	ctx := context.Background()
	s := e.mkSeries(t, "Levon Cade", "Chuck Dixon", nil, nil)
	log := NewLogger(nil, "RefreshSeries")
	res, err := handleRefreshSeries(ctx, &store.Job{ID: 1, Name: "RefreshSeries", SeriesID: &s.ID}, &e.Deps, log)
	if err != nil {
		t.Fatal(err)
	}
	m := res.(map[string]any)
	if m["series_refreshed"].(int) != 1 || m["provider"] != "none" {
		t.Fatalf("result=%v", m)
	}
	after, _ := e.DB.GetSeries(ctx, s.ID)
	if after.LastRefreshedAt == nil {
		t.Fatal("last_refreshed_at not set")
	}
}

var _ = os.Getenv

func containsStr(list []string, s string) bool {
	for _, x := range list {
		if x == s {
			return true
		}
	}
	return false
}
