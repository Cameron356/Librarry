package grab

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Cameron356/librarry/internal/config"
	"github.com/Cameron356/librarry/internal/crypto"
	"github.com/Cameron356/librarry/internal/downloadclients"
	"github.com/Cameron356/librarry/internal/store"
)

type fakeClient struct {
	mu            sync.Mutex
	name          string
	protocol      string
	addID         string
	addErr        error
	addCalls      []downloadclients.AddRequest
	statuses      map[string]downloadclients.Status
	statusErr     error
	statusCalls   int
	removeCalls   []string
	removeErr     error
	lastDeleteFlg bool
}

func (f *fakeClient) Kind() string     { return "fake" }
func (f *fakeClient) Name() string     { return f.name }
func (f *fakeClient) Protocol() string { return f.protocol }
func (f *fakeClient) Test(ctx context.Context) downloadclients.TestResult {
	return downloadclients.TestResult{OK: true, Message: "fake ok", Details: map[string]any{}}
}
func (f *fakeClient) Add(ctx context.Context, req downloadclients.AddRequest) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.addCalls = append(f.addCalls, req)
	if f.addErr != nil {
		return "", f.addErr
	}
	if f.addID == "" {
		return "dl-" + fmt.Sprint(len(f.addCalls)), nil
	}
	return f.addID, nil
}
func (f *fakeClient) Status(ctx context.Context, ids []string) (map[string]downloadclients.Status, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.statusCalls++
	if f.statusErr != nil {
		return nil, f.statusErr
	}
	out := map[string]downloadclients.Status{}
	for _, id := range ids {
		if st, ok := f.statuses[id]; ok {
			out[id] = st
		} else {
			out[id] = downloadclients.Status{ID: id, State: "unknown"}
		}
	}
	return out, nil
}
func (f *fakeClient) Remove(ctx context.Context, id string, deleteFiles bool) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.removeCalls = append(f.removeCalls, id)
	f.lastDeleteFlg = deleteFiles
	return f.removeErr
}

type grabEnv struct {
	DB      *store.DB
	Cfg     *config.Settings
	Box     *crypto.Box
	Env     *Env
	Client  *fakeClient
	DC      *store.DownloadClient
	Indexer *store.Indexer
	Clock   time.Time
	Home    string
}

func newGrabEnv(t *testing.T) *grabEnv {
	t.Helper()
	home := t.TempDir()
	cfg := &config.Settings{
		Home: home, Work: filepath.Join(home, "work"), Logs: filepath.Join(home, "logs"),
		Backend: "local", LibraryDir: filepath.Join(home, "library"), DatabasePath: filepath.Join(home, "librarry.db"),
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
	fc := &fakeClient{name: "fake", protocol: "torrent", addID: "id-seed", statuses: map[string]downloadclients.Status{}}
	dc := &store.DownloadClient{Name: "fake", Kind: "qbittorrent", Protocol: "torrent", Category: "books",
		Priority: 1, Enabled: true, Extra: `{"save_path":"/books"}`}
	if err := db.CreateDownloadClient(ctx, dc); err != nil {
		t.Fatal(err)
	}
	ix := &store.Indexer{Name: "idx", Kind: "torznab", URL: "http://127.0.0.1:1/1/api", APIKey: "key",
		APIPath: "/api", Categories: "[7000]", Priority: 1, Enabled: true,
		EnableAutomaticSearch: true, EnableInteractiveSearch: true, Extra: "{}"}
	if err := db.CreateIndexer(ctx, ix); err != nil {
		t.Fatal(err)
	}
	ge := &grabEnv{DB: db, Cfg: cfg, Box: box, Client: fc, DC: dc, Indexer: ix, Clock: time.Now().UTC(), Home: home}
	ge.Env = &Env{
		DB: db, Cfg: cfg, Box: box, Now: func() time.Time { return ge.Clock },
		ClientFor: func(ctx context.Context, protocol string) (downloadclients.Client, *store.DownloadClient, error) {
			return fc, dc, nil
		},
		ClientByID: func(ctx context.Context, id int64) (downloadclients.Client, *store.DownloadClient, error) {
			if id == dc.ID {
				return fc, dc, nil
			}
			return nil, nil, errors.New("not found")
		},
	}
	return ge
}

func (g *grabEnv) importOK(libPath string) {
	g.Env.Import = func(ctx context.Context, qi *store.QueueItem, path string, clientCompleted bool, log func(string)) (*ImportOutcome, error) {
		return &ImportOutcome{LibraryPath: libPath, LocalPath: libPath, Size: int64Ptr(12000)}, nil
	}
}

func int64Ptr(v int64) *int64 { return &v }

func torrentReq(g *grabEnv, guid, hash, title string) GrabRequest {
	return GrabRequest{
		IndexerID: g.Indexer.ID, GUID: guid, Title: title, Author: "Chuck Dixon",
		Format: "epub", Protocol: "torrent", InfoHash: hash,
		Series: "Levon Cade", Num: "3", Origin: "job:SearchMissing", SizeBytes: 12000,
	}
}

func TestGrabClientDownloadingHistoryAndDedupe(t *testing.T) {
	g := newGrabEnv(t)
	ctx := context.Background()
	hash := strings.Repeat("a", 40)
	req := torrentReq(g, hash, hash, "Run")
	qi, dedup, err := g.Env.Grab(ctx, req)
	if err != nil || dedup {
		t.Fatalf("grab dedup=%v err=%v", dedup, err)
	}
	if qi.Status != "downloading" || qi.DownloadID != "id-seed" || qi.DownloadClientID == nil || *qi.DownloadClientID != g.DC.ID {
		t.Fatalf("queue=%+v", qi)
	}
	if qi.BookID == nil {
		t.Fatal("book not linked")
	}
	b, _ := g.DB.GetBook(ctx, *qi.BookID)
	if b.Status != "grabbed" {
		t.Fatalf("book status=%s", b.Status)
	}
	if len(g.Client.addCalls) != 1 {
		t.Fatalf("add calls=%d", len(g.Client.addCalls))
	}
	if !strings.HasPrefix(g.Client.addCalls[0].URL, "magnet:?xt=urn:btih:"+hash) {
		t.Fatalf("add url=%s", g.Client.addCalls[0].URL)
	}
	if g.Client.addCalls[0].Category != "books" || g.Client.addCalls[0].SavePath != "/books" {
		t.Fatalf("add req=%+v", g.Client.addCalls[0])
	}
	_, total, _ := g.DB.ListHistory(ctx, store.HistoryFilter{EventType: "grabbed", BookID: qi.BookID, Limit: 10})
	if total != 1 {
		t.Fatalf("grabbed history=%d", total)
	}
	// Same release again -> dedupe returns the same row without a new Add.
	qi2, dedup2, err := g.Env.Grab(ctx, req)
	if err != nil || !dedup2 || qi2.ID != qi.ID {
		t.Fatalf("dedupe=%v id=%d err=%v", dedup2, qi2.ID, err)
	}
	if len(g.Client.addCalls) != 1 {
		t.Fatalf("dedupe called Add again: %d", len(g.Client.addCalls))
	}
}

func TestQueueSyncProgressCompletedImport(t *testing.T) {
	g := newGrabEnv(t)
	ctx := context.Background()
	hash := strings.Repeat("b", 40)
	g.Client.addID = "dl1"
	qi, _, err := g.Env.Grab(ctx, torrentReq(g, hash, hash, "Run"))
	if err != nil {
		t.Fatal(err)
	}
	// Tick 1: progress 50%.
	g.Client.statuses = map[string]downloadclients.Status{
		"dl1": {ID: "dl1", State: "downloading", Progress: 50, SizeBytes: 12000, SizeLeftBytes: 6000},
	}
	res, err := g.Env.SyncQueue(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if res.ClientsPolled != 1 || res.RowsPolled != 1 {
		t.Fatalf("res=%+v", res)
	}
	got, _ := g.DB.GetQueueItem(ctx, qi.ID)
	if got.Status != "downloading" || got.Progress == nil || *got.Progress != 50 {
		t.Fatalf("queue after progress=%+v", got)
	}
	// Tick 2: completed -> importing -> completed with file/book/history.
	g.importOK("/lib/Levon Cade/Run.epub")
	g.Client.statuses["dl1"] = downloadclients.Status{
		ID: "dl1", State: "completed", Progress: 100, SizeBytes: 12000, SavePath: "/downloads/Run.epub",
	}
	res, err = g.Env.SyncQueue(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if res.Completed != 1 || res.Failed != 0 {
		t.Fatalf("res=%+v", res)
	}
	got, _ = g.DB.GetQueueItem(ctx, qi.ID)
	if got.Status != "completed" || got.Stage != "verified" || !got.Verified || got.LibraryPath != "/lib/Levon Cade/Run.epub" {
		t.Fatalf("queue after complete=%+v", got)
	}
	if got.File != "/downloads/Run.epub" {
		t.Fatalf("queue file=%q", got.File)
	}
	if _, err := g.DB.GetFileByPath(ctx, "/lib/Levon Cade/Run.epub"); err != nil {
		t.Fatalf("verified file row missing: %v", err)
	}
	b, _ := g.DB.GetBook(ctx, *got.BookID)
	if b.Status != "imported" {
		t.Fatalf("book status=%s", b.Status)
	}
	_, total, _ := g.DB.ListHistory(ctx, store.HistoryFilter{EventType: "imported", BookID: got.BookID, Limit: 10})
	if total != 1 {
		t.Fatalf("imported history=%d", total)
	}
	if g.Client.removeCalls != nil {
		t.Fatalf("unexpected remove calls=%v", g.Client.removeCalls)
	}
}

func TestQueueSyncTransientRetriesThenFailedBlocklist(t *testing.T) {
	g := newGrabEnv(t)
	ctx := context.Background()
	hash := strings.Repeat("c", 40)
	g.Client.addID = "dl-retry"
	qi, _, err := g.Env.Grab(ctx, torrentReq(g, hash, hash, "Retry Book"))
	if err != nil {
		t.Fatal(err)
	}
	// Make updated_at old so unknown status is past grace (120s default).
	old := g.Clock.Add(-10 * time.Minute).Format(store.TimeFormat)
	if _, err := g.DB.Exec(`UPDATE queue SET updated_at=? WHERE id=?`, old, qi.ID); err != nil {
		t.Fatal(err)
	}
	// First tick: unknown past grace -> attempts=1, queued with retry_after.
	g.Client.statuses = map[string]downloadclients.Status{
		"dl-retry": {ID: "dl-retry", State: "unknown"},
	}
	res, err := g.Env.SyncQueue(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if res.Failed != 0 {
		t.Fatalf("res=%+v", res)
	}
	got, _ := g.DB.GetQueueItem(ctx, qi.ID)
	if got.Status != "queued" || got.Attempts != 1 || got.RetryAfter == nil {
		t.Fatalf("after transient=%+v", got)
	}
	// retry_after in the future -> skipped.
	res, _ = g.Env.SyncQueue(ctx)
	got2, _ := g.DB.GetQueueItem(ctx, qi.ID)
	if got2.Attempts != 1 {
		t.Fatalf("retry_after not honored: %+v", got2)
	}
	// Advance past retry_after; Add now fails transiently twice more.
	ra, _ := time.Parse(store.TimeFormat, *got.RetryAfter)
	g.Clock = ra.Add(time.Second)
	g.Client.addErr = errors.New("dial tcp: connection refused")
	res, err = g.Env.SyncQueue(ctx)
	if err != nil {
		t.Fatal(err)
	}
	got, _ = g.DB.GetQueueItem(ctx, qi.ID)
	if got.Attempts != 2 || got.Status != "queued" {
		t.Fatalf("after attempt 2=%+v", got)
	}
	ra2, _ := time.Parse(store.TimeFormat, *got.RetryAfter)
	g.Clock = ra2.Add(time.Second)
	res, err = g.Env.SyncQueue(ctx)
	if err != nil {
		t.Fatal(err)
	}
	got, _ = g.DB.GetQueueItem(ctx, qi.ID)
	if got.Status != "failed" || got.Attempts != 3 {
		t.Fatalf("after max=%+v", got)
	}
	if res.Failed != 1 || res.Blocklisted != 1 {
		t.Fatalf("res=%+v", res)
	}
	entries, total, _ := g.DB.BlocklistList(ctx, store.BlocklistFilter{Limit: 10})
	if total == 0 || entries[0].Reason != "retries_exhausted" || entries[0].Hash != hash {
		t.Fatalf("blocklist=%+v total=%d", entries, total)
	}
	_, btotal, _ := g.DB.ListHistory(ctx, store.HistoryFilter{EventType: "blocked", BookID: qi.BookID, Limit: 10})
	if btotal != 1 {
		t.Fatalf("blocked history=%d", btotal)
	}
}

func TestGrabPermanentAddFailureBlocksImmediately(t *testing.T) {
	g := newGrabEnv(t)
	ctx := context.Background()
	hash := strings.Repeat("d", 40)
	g.Client.addErr = downloadclients.Permanent(errors.New("qbittorrent rejected the torrent add (Fails.)"))
	qi, _, err := g.Env.Grab(ctx, torrentReq(g, hash, hash, "Fails Book"))
	if err != nil {
		t.Fatal(err)
	}
	if qi.Status != "failed" || qi.FailedStage != "download" || qi.Attempts != 0 {
		t.Fatalf("queue=%+v", qi)
	}
	entries, total, _ := g.DB.BlocklistList(ctx, store.BlocklistFilter{Limit: 10})
	if total != 1 || entries[0].Hash != hash || entries[0].Reason != "download_failed" ||
		entries[0].IndexerID == nil || *entries[0].IndexerID != g.Indexer.ID {
		t.Fatalf("blocklist=%+v", entries)
	}
	_, dt, _ := g.DB.ListHistory(ctx, store.HistoryFilter{EventType: "download_failed", BookID: qi.BookID, Limit: 10})
	if dt != 1 {
		t.Fatalf("download_failed history=%d", dt)
	}
	_, bt, _ := g.DB.ListHistory(ctx, store.HistoryFilter{EventType: "blocked", BookID: qi.BookID, Limit: 10})
	if bt != 1 {
		t.Fatalf("blocked history=%d", bt)
	}
}

func TestQueueSyncPermanentClientFailureBlocklistAndRemove(t *testing.T) {
	g := newGrabEnv(t)
	ctx := context.Background()
	hash := strings.Repeat("e", 40)
	g.Client.addID = "dl-fail"
	qi, _, err := g.Env.Grab(ctx, torrentReq(g, hash, hash, "Client Fail"))
	if err != nil {
		t.Fatal(err)
	}
	g.Client.statuses = map[string]downloadclients.Status{
		"dl-fail": {ID: "dl-fail", State: "failed", Message: "CRC mismatch"},
	}
	res, err := g.Env.SyncQueue(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if res.Failed != 1 || res.Blocklisted != 1 {
		t.Fatalf("res=%+v", res)
	}
	got, _ := g.DB.GetQueueItem(ctx, qi.ID)
	if got.Status != "failed" || got.Reason != "CRC mismatch" {
		t.Fatalf("queue=%+v", got)
	}
	if len(g.Client.removeCalls) != 1 || g.Client.removeCalls[0] != "dl-fail" || !g.Client.lastDeleteFlg {
		t.Fatalf("remove calls=%v deleteFiles=%v", g.Client.removeCalls, g.Client.lastDeleteFlg)
	}
	for _, et := range []string{"download_failed", "blocked"} {
		_, n, _ := g.DB.ListHistory(ctx, store.HistoryFilter{EventType: et, BookID: qi.BookID, Limit: 10})
		if n != 1 {
			t.Fatalf("history %s=%d", et, n)
		}
	}
}

func TestGrabBlocklistedAndForce(t *testing.T) {
	g := newGrabEnv(t)
	ctx := context.Background()
	hash := strings.Repeat("f", 40)
	if err := g.DB.BlocklistAdd(ctx, nil, nil, "Blocked Book", hash, "test", "manual", ""); err != nil {
		t.Fatal(err)
	}
	req := torrentReq(g, hash, hash, "Blocked Book")
	req.Origin = "api"
	if _, _, err := g.Env.Grab(ctx, req); !errors.Is(err, ErrBlocklisted) {
		t.Fatalf("want ErrBlocklisted got %v", err)
	}
	req.Force = true
	qi, dedup, err := g.Env.Grab(ctx, req)
	if err != nil || dedup {
		t.Fatalf("force grab dedup=%v err=%v", dedup, err)
	}
	if qi.Status != "downloading" {
		t.Fatalf("queue=%+v", qi)
	}
}

func TestGrabOwnedAndForce(t *testing.T) {
	g := newGrabEnv(t)
	ctx := context.Background()
	s := &store.Series{Name: "Levon Cade", Author: "Chuck Dixon", Monitored: true, Status: "continuing", Sources: []string{"api"}}
	_ = g.DB.CreateSeries(ctx, s)
	b := &store.Book{SeriesID: &s.ID, Title: "Run", Author: "Chuck Dixon", Monitored: true, Status: "imported"}
	_ = g.DB.CreateBook(ctx, b)
	f := &store.File{BookID: b.ID, Path: "/lib/run.epub", Format: "epub", Verified: true, ExistsFlag: true}
	_ = g.DB.CreateFile(ctx, f)
	hash := strings.Repeat("1", 40)
	req := torrentReq(g, hash, hash, "Run")
	req.Origin = "api"
	if _, _, err := g.Env.Grab(ctx, req); !errors.Is(err, ErrOwned) {
		t.Fatalf("want ErrOwned got %v", err)
	}
	req.Force = true
	if _, _, err := g.Env.Grab(ctx, req); err != nil {
		t.Fatalf("force grab err=%v", err)
	}
}

func TestGrabSupersedeCancelsOldAndRemovesFromClient(t *testing.T) {
	g := newGrabEnv(t)
	ctx := context.Background()
	g.Client.addID = "old-dl"
	hashA := strings.Repeat("2", 40)
	old, _, err := g.Env.Grab(ctx, torrentReq(g, hashA, hashA, "Run"))
	if err != nil {
		t.Fatal(err)
	}
	// Point row at fake client id old-dl with statuses so remove called.
	g.Client.addID = "new-dl"
	hashB := strings.Repeat("3", 40)
	neu, _, err := g.Env.Grab(ctx, torrentReq(g, hashB, hashB, "Run"))
	if err != nil {
		t.Fatal(err)
	}
	if neu.ID != old.ID {
		t.Fatalf("supersede should reuse unique item_key row: old=%d new=%d", old.ID, neu.ID)
	}
	if len(g.Client.removeCalls) != 1 || g.Client.removeCalls[0] != "old-dl" {
		t.Fatalf("remove calls=%v", g.Client.removeCalls)
	}
	got, _ := g.DB.GetQueueItem(ctx, neu.ID)
	if got.Status != "downloading" || got.DownloadID != "new-dl" || got.CandidateMD5 != hashB {
		t.Fatalf("superseded row=%+v", got)
	}
}

func TestSyncQueueReimportsCrashLeftImporting(t *testing.T) {
	g := newGrabEnv(t)
	ctx := context.Background()
	qi := &store.QueueItem{
		Series: "Levon Cade", Num: "5", Title: "Crash Book", Author: "Chuck Dixon",
		Status: "importing", Stage: "downloaded", File: "/downloads/crash.epub", LocalPath: "/downloads/crash.epub",
		ItemKey: "Levon Cade|Crash Book", Source: "idx",
	}
	if err := g.DB.CreateQueueItem(ctx, qi); err != nil {
		t.Fatal(err)
	}
	g.importOK("/lib/crash.epub")
	res, err := g.Env.SyncQueue(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if res.Completed != 1 {
		t.Fatalf("res=%+v", res)
	}
	got, _ := g.DB.GetQueueItem(ctx, qi.ID)
	if got.Status != "completed" || !got.Verified {
		t.Fatalf("queue=%+v", got)
	}
}

func TestQueueSyncBatchesOneStatusCall(t *testing.T) {
	g := newGrabEnv(t)
	ctx := context.Background()
	dcID := g.DC.ID
	for i := 0; i < 2; i++ {
		qi := &store.QueueItem{
			Series: "Levon Cade", Num: fmt.Sprint(i + 1), Title: fmt.Sprintf("Batch %d", i),
			Status: "downloading", DownloadClientID: &dcID, DownloadID: fmt.Sprintf("dlb%d", i),
			ItemKey: fmt.Sprintf("Levon Cade|Batch %d", i), Source: "idx",
		}
		if err := g.DB.CreateQueueItem(ctx, qi); err != nil {
			t.Fatal(err)
		}
	}
	g.Client.statuses = map[string]downloadclients.Status{
		"dlb0": {ID: "dlb0", State: "downloading", Progress: 10},
		"dlb1": {ID: "dlb1", State: "paused", Progress: 20},
	}
	res, err := g.Env.SyncQueue(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if res.ClientsPolled != 1 || res.RowsPolled != 2 || g.Client.statusCalls != 1 {
		t.Fatalf("res=%+v statusCalls=%d", res, g.Client.statusCalls)
	}
}

func TestRouteCompletedPathAndImportRouting(t *testing.T) {
	cfg := &config.Settings{Inbox: "/srv/books/inbox", SSHDownloads: "/srv/books/dl"}
	if got := RouteCompletedPath(cfg, "/srv/books/inbox/Book.epub"); got != "inbox" {
		t.Fatalf("inbox route=%s", got)
	}
	if got := RouteCompletedPath(cfg, "/srv/books/dl/dir/Book.epub"); got != "downloads" {
		t.Fatalf("downloads route=%s", got)
	}
	if got := RouteCompletedPath(cfg, "/tmp/other.epub"); got != "outside" {
		t.Fatalf("outside route=%s", got)
	}
	// DefaultImport routes an inbox completion through IngestOnInbox (no scp)
	// and a downloads completion through ScpFrom + IngestItem.
	g := newGrabEnv(t)
	ctx := context.Background()
	g.Cfg.Backend = "ssh"
	g.Cfg.SSHHost = "fake"
	g.Cfg.Inbox = "/srv/books/inbox"
	g.Cfg.SSHDownloads = "/srv/books/dl"
	g.Cfg.Work = filepath.Join(g.Home, "work")
	var calls []string
	g.Env.IngestOnInbox = func(item map[string]any, state map[string]any, log func(string)) (map[string]any, error) {
		calls = append(calls, "inbox")
		return map[string]any{"stage": "ingested", "library_path": "/srv/books/library/Book.epub", "library_size": float64(10)}, nil
	}
	g.Env.ScpFrom = func(remotePath, localPath string) error {
		calls = append(calls, "scp:"+filepath.Base(remotePath))
		return os.MkdirAll(filepath.Dir(localPath), 0o700)
	}
	g.Env.Remote = &fakeRemoteForImport{}
	qi := &store.QueueItem{ID: 42, Series: "Levon Cade", Num: "1", Title: "Book", Author: "Chuck Dixon", Ext: "epub"}
	out, err := g.Env.defaultImport(ctx, qi, "/srv/books/inbox/Book.epub", true, func(string) {})
	if err != nil || out.LibraryPath == "" || len(calls) != 1 || calls[0] != "inbox" {
		t.Fatalf("inbox import out=%+v calls=%v err=%v", out, calls, err)
	}
	out, err = g.Env.defaultImport(ctx, qi, "/srv/books/dl/Book.epub", true, func(string) {})
	if err != nil || out.LibraryPath == "" || len(calls) != 2 || calls[1] != "scp:Book.epub" {
		t.Fatalf("downloads import out=%+v calls=%v err=%v", out, calls, err)
	}
	_, err = g.Env.defaultImport(ctx, qi, "/tmp/loose.epub", true, func(string) {})
	if err == nil || !strings.Contains(err.Error(), "outside [ssh] inbox/downloads") {
		t.Fatalf("outside err=%v", err)
	}
	// Local backend with unreadable completed path fails with the spec message.
	g.Cfg.Backend = "local"
	_, err = g.Env.defaultImport(ctx, qi, "/nonexistent/Book.epub", true, func(string) {})
	if err == nil || !strings.Contains(err.Error(), "completed path not readable locally") {
		t.Fatalf("local unreadable err=%v", err)
	}
}

type fakeRemoteForImport struct{}

func (f *fakeRemoteForImport) IngestItem(item map[string]any, localFile string, state map[string]any, log func(string)) (map[string]any, error) {
	return map[string]any{"stage": "ingested", "library_path": "/srv/books/library/Book.epub", "library_size": float64(10)}, nil
}
func (f *fakeRemoteForImport) ScanAndRefresh(scanWait, refreshWait float64, log func(string)) (map[string]any, error) {
	return map[string]any{"ok": true}, nil
}
func (f *fakeRemoteForImport) DBStatus(series, num *string) (map[string]any, error) {
	if series == nil {
		return map[string]any{"ok": true, "mediaerrors": 0, "match": nil}, nil
	}
	return map[string]any{
		"ok": true, "mediaerrors": 0,
		"match": map[string]any{
			"series": map[string]any{"id": float64(1)},
			"volume": map[string]any{"id": float64(2), "name": "01", "pages": float64(10), "files": []any{"/srv/books/library/Book.epub"}},
		},
	}, nil
}

func TestDirectVerifyFailureBlocklistsCandidate(t *testing.T) {
	g := newGrabEnv(t)
	ctx := context.Background()
	md5 := "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		p := r.URL.Path
		switch {
		case strings.Contains(p, "ads.php"):
			fmt.Fprintf(w, `<html><a href="get.php?md5=%s">download</a></html>`, md5)
		case strings.Contains(p, "get.php"):
			_, _ = w.Write([]byte(strings.Repeat("PK-not-a-real-epub-", 500)))
		case strings.Contains(r.URL.RawQuery, "req=") || strings.Contains(p, "index.php"):
			fmt.Fprintf(w, `<html><table><tr>
<td><a href="edition.php?id=1">Bad Book</a></td><td>Chuck Dixon</td><td>x</td><td>2019</td><td>English</td><td>x</td><td>1 Mb</td><td>epub</td><td><a href="ads.php?md5=%s">ads</a></td>
</tr></table></html>`, md5)
		default:
			_, _ = w.Write([]byte("<html>libgen</html>"))
		}
	}))
	defer srv.Close()
	g.Cfg.LibgenBase = srv.URL
	g.Cfg.LibgenFallback = srv.URL
	row, _ := g.DB.IndexerByName(ctx, "libgen")
	if row == nil {
		row = &store.Indexer{Name: "libgen", Kind: "libgen", Priority: 10, Enabled: true, Extra: "{}"}
		if err := g.DB.CreateIndexer(ctx, row); err != nil {
			t.Fatal(err)
		}
	}
	extra, _ := json.Marshal(map[string]string{"base_url": srv.URL, "fallback_url": srv.URL})
	row.Extra = string(extra)
	_ = g.DB.UpdateIndexer(ctx, row)
	qi, _, err := g.Env.Grab(ctx, GrabRequest{
		IndexerID: row.ID, GUID: md5, Title: "Bad Book", Author: "Chuck Dixon",
		Format: "epub", Protocol: "http", Series: "Levon Cade", Num: "1", Origin: "api",
	})
	if err != nil {
		t.Fatal(err)
	}
	if qi.Status != "failed" || qi.FailedStage != "fetch" {
		t.Fatalf("queue=%+v", qi)
	}
	entries, total, _ := g.DB.BlocklistList(ctx, store.BlocklistFilter{Limit: 10})
	if total != 1 || entries[0].Hash != md5 || entries[0].Reason != "verify_failed" {
		t.Fatalf("blocklist=%+v total=%d", entries, total)
	}
}

func TestMutatingTransitionsRejected(t *testing.T) {
	if err := mustTransition("pending", "completed"); err == nil {
		t.Fatal("pending -> completed must be rejected")
	}
	if err := mustTransition("queued", "downloading"); err != nil {
		t.Fatalf("queued -> downloading: %v", err)
	}
	if err := mustTransition("completed", "downloading"); err == nil {
		t.Fatal("terminal -> downloading must be rejected")
	}
}
