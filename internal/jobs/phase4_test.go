package jobs

import (
	"context"
	"strings"
	"sync"
	"testing"

	"github.com/Cameron356/librarry/internal/downloadclients"
	"github.com/Cameron356/librarry/internal/grab"
	"github.com/Cameron356/librarry/internal/store"
)

type jobsFakeClient struct {
	mu          sync.Mutex
	statuses    map[string]downloadclients.Status
	statusCalls int
	removes     []string
}

func (f *jobsFakeClient) Kind() string     { return "fake" }
func (f *jobsFakeClient) Name() string     { return "fake" }
func (f *jobsFakeClient) Protocol() string { return "torrent" }
func (f *jobsFakeClient) Test(ctx context.Context) downloadclients.TestResult {
	return downloadclients.TestResult{OK: true, Message: "ok", Details: map[string]any{}}
}
func (f *jobsFakeClient) Add(ctx context.Context, req downloadclients.AddRequest) (string, error) {
	return "new-id", nil
}
func (f *jobsFakeClient) Status(ctx context.Context, ids []string) (map[string]downloadclients.Status, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.statusCalls++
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
func (f *jobsFakeClient) Remove(ctx context.Context, id string, deleteFiles bool) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.removes = append(f.removes, id)
	return nil
}

func TestQueueSyncBatchingAndImport(t *testing.T) {
	e := newJobEnv(t)
	ctx := context.Background()
	fc := &jobsFakeClient{statuses: map[string]downloadclients.Status{
		"dl-a": {ID: "dl-a", State: "downloading", Progress: 33, SizeBytes: 1000, SizeLeftBytes: 670},
		"dl-b": {ID: "dl-b", State: "completed", Progress: 100, SavePath: "/downloads/Book.epub", SizeBytes: 1000},
	}}
	dc := &store.DownloadClient{Name: "fake", Kind: "qbittorrent", Protocol: "torrent", Category: "books",
		Priority: 1, Enabled: true, Extra: "{}"}
	if err := e.DB.CreateDownloadClient(ctx, dc); err != nil {
		t.Fatal(err)
	}
	importCalls := 0
	e.Deps.GrabEnv = &grab.Env{
		ClientByID: func(ctx context.Context, id int64) (downloadclients.Client, *store.DownloadClient, error) {
			if id == dc.ID {
				return fc, dc, nil
			}
			return nil, nil, nil
		},
		Import: func(ctx context.Context, qi *store.QueueItem, path string, clientCompleted bool, log func(string)) (*grab.ImportOutcome, error) {
			importCalls++
			if !clientCompleted || path != "/downloads/Book.epub" {
				t.Errorf("import path=%q clientCompleted=%v", path, clientCompleted)
			}
			return &grab.ImportOutcome{LibraryPath: "/lib/Book.epub", LocalPath: "/lib/Book.epub"}, nil
		},
	}
	for _, it := range []struct {
		id, title, dl string
	}{
		{"dl-a", "Book A", "dl-a"}, {"dl-b", "Book B", "dl-b"},
	} {
		qi := &store.QueueItem{
			Series: "Levy", Num: "1", Title: it.title, Status: "downloading",
			DownloadClientID: &dc.ID, DownloadID: it.dl, Source: "idx",
			ItemKey: "Levy|" + it.title,
			Pick:    `{"indexer_id":1,"indexer":"idx","protocol":"torrent","guid":"g","title":"` + it.title + `","infohash":"hash` + it.title + `"}`,
		}
		if err := e.DB.CreateQueueItem(ctx, qi); err != nil {
			t.Fatal(err)
		}
	}
	j := &store.Job{ID: 90, Name: "QueueSync", Args: "{}"}
	log := NewLogger(nil, "QueueSync")
	resAny, err := handleQueueSync(ctx, j, &e.Deps, log)
	if err != nil {
		t.Fatal(err)
	}
	m := resAny.(map[string]any)
	if m["clients_polled"].(int) != 1 || m["rows_polled"].(int) != 2 || m["completed"].(int) != 1 {
		t.Fatalf("result=%v", m)
	}
	if fc.statusCalls != 1 {
		t.Fatalf("status calls=%d want 1 per client per tick", fc.statusCalls)
	}
	if importCalls != 1 {
		t.Fatalf("importCalls=%d", importCalls)
	}
	items, _, _ := e.DB.ListQueue(ctx, store.QueueFilter{SeriesID: nil, Limit: 10})
	byTitle := map[string]store.QueueItem{}
	for _, q := range items {
		byTitle[q.Title] = q
	}
	if byTitle["Book A"].Status != "downloading" || byTitle["Book A"].Progress == nil || *byTitle["Book A"].Progress != 33 {
		t.Fatalf("Book A=%+v", byTitle["Book A"])
	}
	if byTitle["Book B"].Status != "completed" || !byTitle["Book B"].Verified || byTitle["Book B"].Stage != "verified" {
		t.Fatalf("Book B=%+v", byTitle["Book B"])
	}
}

func TestQueueSyncCrashLeftImportingReimport(t *testing.T) {
	e := newJobEnv(t)
	ctx := context.Background()
	calls := 0
	e.Deps.GrabEnv = &grab.Env{
		Import: func(ctx context.Context, qi *store.QueueItem, path string, clientCompleted bool, log func(string)) (*grab.ImportOutcome, error) {
			calls++
			if path != "/downloads/crash.epub" {
				t.Errorf("path=%q", path)
			}
			return &grab.ImportOutcome{LibraryPath: "/lib/crash.epub", LocalPath: "/lib/crash.epub"}, nil
		},
	}
	qi := &store.QueueItem{Series: "Levy", Num: "2", Title: "Crash", Status: "importing",
		Stage: "downloaded", File: "/downloads/crash.epub", LocalPath: "/downloads/crash.epub",
		ItemKey: "Levy|Crash", Source: "idx", Pick: `{"indexer_id":1,"indexer":"idx","protocol":"torrent"}`}
	if err := e.DB.CreateQueueItem(ctx, qi); err != nil {
		t.Fatal(err)
	}
	j := &store.Job{ID: 91, Name: "QueueSync", Args: "{}"}
	log := NewLogger(nil, "QueueSync")
	resAny, err := handleQueueSync(ctx, j, &e.Deps, log)
	if err != nil {
		t.Fatal(err)
	}
	m := resAny.(map[string]any)
	if m["completed"].(int) != 1 || calls != 1 {
		t.Fatalf("result=%v calls=%d", m, calls)
	}
	got, _ := e.DB.GetQueueItem(ctx, qi.ID)
	if got.Status != "completed" || !got.Verified {
		t.Fatalf("queue=%+v", got)
	}
}

func TestQueueSyncRemovedClientFailsAtMaxAttempts(t *testing.T) {
	e := newJobEnv(t)
	ctx := context.Background()
	_ = e.DB.SetSetting(ctx, "queue.max_retries", "1")
	dc := &store.DownloadClient{Name: "gone", Kind: "qbittorrent", Protocol: "torrent", Category: "books",
		Priority: 1, Enabled: false, Extra: "{}"}
	if err := e.DB.CreateDownloadClient(ctx, dc); err != nil {
		t.Fatal(err)
	}
	missingID := dc.ID
	qi := &store.QueueItem{Series: "Levy", Num: "3", Title: "Orphan", Status: "downloading",
		DownloadClientID: &missingID, DownloadID: "orphan-dl", ItemKey: "Levy|Orphan", Source: "idx",
		Pick: `{"indexer_id":1,"indexer":"idx","protocol":"torrent","infohash":"orphanhash"}`}
	if err := e.DB.CreateQueueItem(ctx, qi); err != nil {
		t.Fatal(err)
	}
	j := &store.Job{ID: 92, Name: "QueueSync", Args: "{}"}
	log := NewLogger(nil, "QueueSync")
	resAny, err := handleQueueSync(ctx, j, &e.Deps, log)
	if err != nil {
		t.Fatal(err)
	}
	m := resAny.(map[string]any)
	if m["failed"].(int) != 1 {
		t.Fatalf("result=%v", m)
	}
	got, _ := e.DB.GetQueueItem(ctx, qi.ID)
	if got.Status != "failed" || !strings.Contains(got.Reason, "download client removed") {
		t.Fatalf("queue=%+v", got)
	}
}
