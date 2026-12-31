package store

import (
	"context"
	"path/filepath"
	"testing"

	"github.com/Cameron356/librarry/internal/config"
)

func openPhase2DB(t *testing.T) *DB {
	t.Helper()
	home := t.TempDir()
	config.SetActive(&config.Settings{Home: home, DatabasePath: filepath.Join(home, "librarry.db"),
		LibgenBase: "https://libgen.gl", LibgenFallback: "https://libgen.bz"})
	d, err := Open(context.Background(), filepath.Join(home, "librarry.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { d.Close() })
	return d
}

func TestSeriesBookFileCountsAndCRUD(t *testing.T) {
	ctx := context.Background()
	d := openPhase2DB(t)
	s := &Series{Name: "Levon Cade", Author: "Dixon, Chuck", Monitored: true, Sources: []string{"api"}}
	if aid, name, err := d.EnsureAuthor(ctx, s.Author); err != nil || name != "Chuck Dixon" {
		t.Fatalf("EnsureAuthor: %d %q %v", aid, name, err)
	} else {
		s.AuthorID = &aid
		s.Author = name
	}
	if err := d.CreateSeries(ctx, s); err != nil {
		t.Fatal(err)
	}
	if s.NameNorm != "levon cade" {
		t.Fatalf("name_norm=%q", s.NameNorm)
	}
	if _, err := d.SeriesByNorm(ctx, "LEVON  CADE"); err != nil {
		t.Fatalf("SeriesByNorm: %v", err)
	}
	b1 := &Book{SeriesID: &s.ID, Title: "Run", SeriesIndexRaw: "3", Author: "Chuck Dixon", Monitored: true}
	b2 := &Book{SeriesID: &s.ID, Title: "Second", Monitored: true}
	for _, b := range []*Book{b1, b2} {
		if err := d.CreateBook(ctx, b); err != nil {
			t.Fatal(err)
		}
	}
	if b1.TitleNorm != "run" {
		t.Fatalf("title_norm=%q", b1.TitleNorm)
	}
	if _, err := d.BookBySeriesTitle(ctx, &s.ID, "run"); err != nil {
		t.Fatalf("BookBySeriesTitle: %v", err)
	}
	// Verified file on b1 only.
	sz := int64(1234)
	f := &File{BookID: b1.ID, Path: "/lib/run.epub", Format: "epub", Size: &sz, Verified: true, ExistsFlag: true}
	if err := d.CreateFile(ctx, f); err != nil {
		t.Fatal(err)
	}
	got, err := d.GetSeries(ctx, s.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.BookCount != 2 || got.OwnedCount != 1 || got.MissingCount != 1 {
		t.Fatalf("counts: book=%d owned=%d missing=%d", got.BookCount, got.OwnedCount, got.MissingCount)
	}
	// Filters and pagination.
	mon := true
	list, total, err := d.ListSeries(ctx, SeriesFilter{Monitored: &mon, Query: "cade", Limit: 1})
	if err != nil || total != 1 || len(list) != 1 {
		t.Fatalf("ListSeries total=%d len=%d err=%v", total, len(list), err)
	}
	books, btotal, err := d.ListBooks(ctx, BookFilter{SeriesID: &s.ID, HasFile: boolPtr(true), Limit: 10})
	if err != nil || btotal != 1 || books[0].ID != b1.ID {
		t.Fatalf("ListBooks has_file total=%d err=%v", btotal, err)
	}
	// Files and editions.
	if fs, err := d.ListFilesByBook(ctx, b1.ID); err != nil || len(fs) != 1 {
		t.Fatalf("ListFilesByBook len=%d err=%v", len(fs), err)
	}
	// Queue + history + blocklist.
	q := &QueueItem{BookID: &b1.ID, SeriesID: &s.ID, Series: s.Name, Title: "Run", Status: "pending"}
	if err := d.CreateQueueItem(ctx, q); err != nil {
		t.Fatal(err)
	}
	if q.ItemKey != "Levon Cade|Run" {
		t.Fatalf("item_key=%q", q.ItemKey)
	}
	if got, err := d.QueueByItemKey(ctx, "Levon Cade|Run"); err != nil || got.ID != q.ID {
		t.Fatalf("QueueByItemKey: %v", err)
	}
	q.Status = "completed"
	q.Verified = true
	if err := d.UpdateQueueItem(ctx, q); err != nil {
		t.Fatal(err)
	}
	h := &History{BookID: &b1.ID, SeriesID: &s.ID, Series: s.Name, Title: "Run", EventType: "imported", Data: `{"path":"/lib/run.epub"}`}
	if err := d.CreateHistory(ctx, h); err != nil {
		t.Fatal(err)
	}
	if ok, err := d.HasImportedHistory(ctx, b1.ID, "/lib/run.epub"); err != nil || !ok {
		t.Fatalf("HasImportedHistory=%v %v", ok, err)
	}
	hs, htotal, _ := d.ListHistory(ctx, HistoryFilter{EventType: "imported", BookID: &b1.ID, Limit: 10})
	if htotal != 1 || hs[0].ID != h.ID {
		t.Fatalf("ListHistory total=%d", htotal)
	}
	if err := d.BlocklistAdd(ctx, &b1.ID, &s.ID, "Run", "abc123", "libgen", "manual", ""); err != nil {
		t.Fatal(err)
	}
	if hashes, err := d.BlocklistedHashes(ctx); err != nil || !hashes["abc123"] {
		t.Fatalf("BlocklistedHashes=%v %v", hashes, err)
	}
	// Series tracked counts and cascade.
	qN, hN, err := d.SeriesTrackedCounts(ctx, s.ID)
	if err != nil || qN != 1 || hN != 1 {
		t.Fatalf("tracked counts q=%d h=%d err=%v", qN, hN, err)
	}
	if err := d.CascadeDeleteSeries(ctx, s.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := d.GetSeries(ctx, s.ID); err != ErrNotExist {
		t.Fatalf("series still exists: %v", err)
	}
	if n, _ := d.QueueCountByStatus(ctx, "completed"); n != 0 {
		t.Fatalf("queue rows not cascaded: %d", n)
	}
}

func TestUsersSessionsAPIKeys(t *testing.T) {
	ctx := context.Background()
	d := openPhase2DB(t)
	u := &User{Username: "Admin", PasswordHash: "scrypt$x", Role: "admin", AuthSource: "local"}
	if err := d.CreateUser(ctx, u); err != nil {
		t.Fatal(err)
	}
	if u.UsernameNorm != "admin" {
		t.Fatalf("username_norm=%q", u.UsernameNorm)
	}
	if got, err := d.GetUserByName(ctx, "admin"); err != nil || got.ID != u.ID {
		t.Fatalf("GetUserByName: %v", err)
	}
	if n, err := d.CountEnabledAdmins(ctx); err != nil || n != 1 {
		t.Fatalf("CountEnabledAdmins=%d %v", n, err)
	}
	exp := "2030-01-01T00:00:00.000Z"
	sess := &Session{ID: "s1", UserID: u.ID, TokenHash: "h1", ExpiresAt: exp}
	if err := d.CreateSession(ctx, sess); err != nil {
		t.Fatal(err)
	}
	if got, err := d.SessionByTokenHash(ctx, "h1"); err != nil || got.ID != "s1" {
		t.Fatalf("SessionByTokenHash: %v", err)
	}
	if err := d.TouchSession(ctx, "s1"); err != nil {
		t.Fatal(err)
	}
	if err := d.RevokeSession(ctx, "s1"); err != nil {
		t.Fatal(err)
	}
	if got, _ := d.SessionByTokenHash(ctx, "h1"); got.RevokedAt == nil {
		t.Fatal("session not revoked")
	}
	if n, err := d.SweepExpiredSessions(ctx); err != nil || n != 1 {
		t.Fatalf("SweepExpiredSessions=%d %v", n, err)
	}
	k := &APIKey{Name: "prowlarr", KeyHash: "kh", Prefix: "lr_AbC12", Role: "admin", Enabled: true}
	if err := d.CreateAPIKey(ctx, k); err != nil {
		t.Fatal(err)
	}
	if got, err := d.APIKeyByHash(ctx, "kh"); err != nil || got.ID != k.ID {
		t.Fatalf("APIKeyByHash: %v", err)
	}
	if got, err := d.APIKeyByName(ctx, "prowlarr"); err != nil || got.ID != k.ID {
		t.Fatalf("APIKeyByName: %v", err)
	}
	if err := d.TouchAPIKeyLastUsed(ctx, k.ID, Now()); err != nil {
		t.Fatal(err)
	}
	if n, _ := d.CountAPIKeys(ctx); n != 1 {
		t.Fatalf("CountAPIKeys=%d", n)
	}
	if err := d.DeleteAPIKey(ctx, k.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := d.APIKeyByHash(ctx, "kh"); err != ErrNotExist {
		t.Fatalf("deleted key still found: %v", err)
	}
	// Last-admin safeguard is at the API layer; store allows role changes.
	u.Role = "user"
	if err := d.UpdateUser(ctx, u); err != nil {
		t.Fatal(err)
	}
	if n, _ := d.CountEnabledAdmins(ctx); n != 0 {
		t.Fatalf("admin count=%d", n)
	}
	if err := d.DeleteUser(ctx, u.ID); err != nil {
		t.Fatal(err)
	}
}

func TestJobsStoreLifecycle(t *testing.T) {
	ctx := context.Background()
	d := openPhase2DB(t)
	j, dedup, err := d.EnqueueJob(ctx, JobInput{Name: "ImportScan", TriggerSrc: "api"})
	if err != nil || dedup {
		t.Fatalf("enqueue: dedup=%v err=%v", dedup, err)
	}
	if j.MaxAttempts != 3 || j.Status != "queued" {
		t.Fatalf("job=%+v", j)
	}
	j2, dedup, err := d.EnqueueJob(ctx, JobInput{Name: "ImportScan", TriggerSrc: "api"})
	if err != nil || !dedup || j2.ID != j.ID {
		t.Fatalf("dedupe: id=%d dedup=%v err=%v", j2.ID, dedup, err)
	}
	claimed, err := d.ClaimJob(ctx)
	if err != nil || claimed == nil || claimed.ID != j.ID || claimed.Attempts != 1 || claimed.Status != "running" {
		t.Fatalf("claimed=%+v err=%v", claimed, err)
	}
	// Second claim while running yields nothing.
	if none, err := d.ClaimJob(ctx); err != nil || none != nil {
		t.Fatalf("second claim=%v err=%v", none, err)
	}
	// Retry requeues with scheduled_for and message.
	future := Now()
	if err := d.RetryJob(ctx, j.ID, future, "boom", "logline"); err != nil {
		t.Fatal(err)
	}
	j, _ = d.GetJob(ctx, j.ID)
	if j.Status != "queued" || j.Message != "boom" {
		t.Fatalf("after retry: %+v", j)
	}
	// Crash recovery: set running then requeue.
	_, _ = d.Exec(`UPDATE jobs SET status='running' WHERE id=?`, j.ID)
	if n, err := d.RequeueRunningOnStart(ctx); err != nil || n != 1 {
		t.Fatalf("RequeueRunningOnStart=%d %v", n, err)
	}
	j, _ = d.GetJob(ctx, j.ID)
	if j.Status != "queued" || j.Message != "requeued after restart" {
		t.Fatalf("after requeue: %+v", j)
	}
	// Claim again and finish.
	if _, err := d.ClaimJob(ctx); err != nil {
		t.Fatal(err)
	}
	if err := d.FinishJob(ctx, j.ID, Now(), `{"ok":true}`, "done", "log"); err != nil {
		t.Fatal(err)
	}
	j, _ = d.GetJob(ctx, j.ID)
	if j.Status != "succeeded" || j.FinishedAt == nil || j.DurationMs == nil {
		t.Fatalf("after finish: %+v", j)
	}
	if last, err := d.LastFinishedJob(ctx, "ImportScan"); err != nil || last == nil || last.ID != j.ID {
		t.Fatalf("LastFinishedJob: %v %v", last, err)
	}
	// Cancel job flow.
	j3, _, _ := d.EnqueueJob(ctx, JobInput{Name: "Backup", TriggerSrc: "manual"})
	if err := d.CancelJob(ctx, j3.ID, "cancelled by request"); err != nil {
		t.Fatal(err)
	}
	got, _ := d.GetJob(ctx, j3.ID)
	if got.Status != "cancelled" {
		t.Fatalf("status=%s", got.Status)
	}
	list, total, err := d.ListJobs(ctx, JobFilter{Name: "ImportScan", Limit: 10})
	if err != nil || total != 1 || len(list) != 1 {
		t.Fatalf("ListJobs total=%d err=%v", total, err)
	}
	if all, atotal, _ := d.ListJobs(ctx, JobFilter{Limit: 10}); atotal != 2 {
		t.Fatalf("all jobs total=%d len=%d", atotal, len(all))
	}
}

func TestIndexersDownloadClientsCredentialsSettings(t *testing.T) {
	ctx := context.Background()
	d := openPhase2DB(t)
	// Seeded libgen indexer.
	idx, err := d.ListIndexers(ctx)
	if err != nil || len(idx) != 1 || idx[0].Name != "libgen" || idx[0].Priority != 10 {
		t.Fatalf("seeded indexers=%+v err=%v", idx, err)
	}
	x := &Indexer{Name: "prowlarr", Kind: "torznab", URL: "http://x/1/api", APIKey: "k", Priority: 5, Enabled: true,
		EnableAutomaticSearch: true, EnableInteractiveSearch: true}
	if err := d.CreateIndexer(ctx, x); err != nil {
		t.Fatal(err)
	}
	if err := d.SetIndexerTest(ctx, x.ID, true, "ok"); err != nil {
		t.Fatal(err)
	}
	x2, _ := d.GetIndexer(ctx, x.ID)
	if x2.LastTestOK == nil || !*x2.LastTestOK || x2.LastTestAt == nil {
		t.Fatalf("test fields=%+v", x2)
	}
	if err := d.DeleteIndexer(ctx, x.ID); err != nil {
		t.Fatal(err)
	}

	dc := &DownloadClient{Name: "sab", Kind: "sabnzbd", Protocol: "http", Host: "h", Priority: 1, Enabled: true}
	if err := d.CreateDownloadClient(ctx, dc); err != nil {
		t.Fatal(err)
	}
	if err := d.SetDownloadClientTest(ctx, dc.ID, false, "nope"); err != nil {
		t.Fatal(err)
	}
	list, _ := d.ListDownloadClients(ctx)
	if len(list) != 1 || list[0].LastTestOK == nil || *list[0].LastTestOK {
		t.Fatalf("download clients=%+v", list)
	}
	if err := d.DeleteDownloadClient(ctx, dc.ID); err != nil {
		t.Fatal(err)
	}

	c := &Credential{Kind: "libby_card", Label: "DoD", SecretEnc: []byte{1, 2, 3}, SecretFields: `["pin"]`, SecretMask: "••••1234",
		Status: "unknown", Priority: 10, Enabled: true}
	if err := d.CreateCredential(ctx, c); err != nil {
		t.Fatal(err)
	}
	if err := d.SetCredentialTest(ctx, c.ID, "ok", "fine", true); err != nil {
		t.Fatal(err)
	}
	got, _ := d.GetCredential(ctx, c.ID)
	if got.Status != "ok" || got.LastTestOK == nil || !*got.LastTestOK {
		t.Fatalf("credential=%+v", got)
	}
	if creds, _ := d.ListCredentials(ctx, "libby_card"); len(creds) != 1 {
		t.Fatalf("ListCredentials kind filter=%d", len(creds))
	}
	if q := d.QuotaForCredential(ctx, c.ID); q != nil {
		t.Fatalf("quota should be nil, got %+v", q)
	}
	if err := d.DeleteCredential(ctx, c.ID); err != nil {
		t.Fatal(err)
	}

	// Settings list + set.
	settings, err := d.ListSettings(ctx)
	if err != nil || len(settings) < 14 {
		t.Fatalf("settings count=%d err=%v", len(settings), err)
	}
	if err := d.SetSetting(ctx, "backup.keep", "3"); err != nil {
		t.Fatal(err)
	}
	v, err := d.GetSetting(ctx, "backup.keep")
	if err != nil || v != "3" {
		t.Fatalf("GetSetting=%q %v", v, err)
	}
	if _, err := d.GetSetting(ctx, "missing.key"); err != ErrNotExist {
		t.Fatalf("missing setting err=%v", err)
	}
}

func boolPtr(b bool) *bool { return &b }
