package jobs

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Cameron356/librarry/internal/store"
)

const jobsCapsXML = `<caps><server title="T" version="1"/><limits max="100" default="50"/>` +
	`<searching><search available="yes" supported="yes"/></searching>` +
	`<categories><category id="7000" name="Books"/></categories></caps>`

func jobsRSSItem(title, guid, author string) string {
	return fmt.Sprintf(`<item><title>%s</title><guid>%s</guid><link>http://idx/dl/%s</link>`+
		`<torznab:attr name="format" value="epub"/><torznab:attr name="year" value="2019"/>`+
		`<torznab:attr name="author" value="%s"/><torznab:attr name="seeders" value="9"/>`+
		`<torznab:attr name="size" value="1000"/></item>`, title, guid, guid, author)
}

func jobsTorznabServer(t *testing.T, items ...string) *httptest.Server {
	t.Helper()
	rss := `<?xml version="1.0"?><rss version="2.0" xmlns:torznab="http://torznab.com/schemas/2015/feed"><channel>` +
		strings.Join(items, "") + `</channel></rss>`
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("t") == "caps" {
			_, _ = w.Write([]byte(jobsCapsXML))
			return
		}
		_, _ = w.Write([]byte(rss))
	}))
	t.Cleanup(srv.Close)
	return srv
}

func disableLibgenRow(t *testing.T, e *jobEnv) {
	t.Helper()
	ctx := context.Background()
	rows, err := e.DB.ListIndexers(ctx)
	if err != nil {
		t.Fatal(err)
	}
	for i := range rows {
		if rows[i].Kind == "libgen" {
			rows[i].Enabled = false
			if err := e.DB.UpdateIndexer(ctx, &rows[i]); err != nil {
				t.Fatal(err)
			}
		}
	}
}

func addJobsTorznab(t *testing.T, e *jobEnv, name, url string, priority int) {
	t.Helper()
	x := &store.Indexer{Name: name, Kind: "torznab", URL: url, APIKey: "k", APIPath: "/api",
		Categories: "[7000]", Priority: priority, Enabled: true,
		EnableAutomaticSearch: true, EnableInteractiveSearch: true, Extra: "{}"}
	if err := e.DB.CreateIndexer(context.Background(), x); err != nil {
		t.Fatal(err)
	}
}

func TestRSSSyncDedupeBlocklistAndNewVolumeRule(t *testing.T) {
	e := newJobEnv(t)
	ctx := context.Background()
	disableLibgenRow(t, e)
	s1 := e.mkSeries(t, "Levon Cade", "Chuck Dixon", []string{"levon", "cade"}, int64Ptr(1))
	s2 := e.mkSeries(t, "John Stone", "Jane Doe", []string{"john", "stone"}, int64Ptr(5))
	s3 := e.mkSeries(t, "Third Series", "Alex Roe", []string{"third", "series"}, int64Ptr(2))
	s4 := e.mkSeries(t, "Fourth Series", "John Smith", []string{"fourth", "series"}, int64Ptr(9))
	s5 := e.mkSeries(t, "No Last Num", "Bob Brown", []string{"no", "last"}, nil)

	// Pre-seed a search history row for s3 with a different guid: title dedupe.
	histData, _ := json.Marshal(map[string]any{"origin": "job"})
	old := &store.History{SeriesID: &s3.ID, Series: s3.Name, Title: "Third Series One", EventType: "search",
		DownloadID: "old-guid", Data: string(histData), IndexerID: int64Ptr(999)}
	if err := e.DB.CreateHistory(ctx, old); err != nil {
		t.Fatal(err)
	}
	// Blocklist s4 candidate by title (global blocklist row).
	if err := e.DB.BlocklistAdd(ctx, nil, nil, "Fourth Series Book", "", "test", "manual", ""); err != nil {
		t.Fatal(err)
	}
	srvA := jobsTorznabServer(t,
		jobsRSSItem("Levon Cade Run", "guid-a", "Chuck Dixon"),
		jobsRSSItem("Third Series One", "guid-c", "Alex Roe"),
		jobsRSSItem("Fourth Series Book", "guid-d", "John Smith"),
		jobsRSSItem("No Last Num Book", "guid-e", "Bob Brown"),
	)
	srvB := jobsTorznabServer(t, jobsRSSItem("John Stone Break", "guid-b", "Jane Doe"))
	addJobsTorznab(t, e, "idx-a", srvA.URL+"/1/api", 10)
	addJobsTorznab(t, e, "idx-b", srvB.URL+"/2/api", 20)

	j := &store.Job{ID: 77, Name: "RSSSync", Args: `{"grab":false}`}
	log := NewLogger(nil, "RSSSync")
	res1, err := handleRSSSync(ctx, j, &e.Deps, log)
	if err != nil {
		t.Fatalf("rss run1: %v", err)
	}
	m1 := res1.(map[string]any)
	if m1["series_scanned"].(int) != 5 {
		t.Fatalf("series_scanned=%v", m1["series_scanned"])
	}
	if m1["queued"].(int) != 2 {
		t.Fatalf("run1 queued=%v want 2 (log=%s)", m1["queued"], log.String())
	}
	if m1["skipped_seen"].(int) != 1 {
		t.Fatalf("run1 skipped_seen=%v want 1", m1["skipped_seen"])
	}
	if m1["blocklisted"].(int) < 1 {
		t.Fatalf("run1 blocklisted=%v want >=1", m1["blocklisted"])
	}
	if m1["grabbed"].(int) != 0 {
		t.Fatalf("run1 grabbed=%v", m1["grabbed"])
	}
	if m1["rss_items"].(int) <= 0 {
		t.Fatalf("run1 rss_items=%v", m1["rss_items"])
	}
	used := m1["indexers_used"].([]string)
	if strings.Join(used, ",") != "idx-a,idx-b" {
		t.Fatalf("indexers_used=%v", used)
	}
	// Queue rows for s1/s2 only; s5 (nil last_num) and s4 (blocklisted) absent.
	items, _, _ := e.DB.ListQueue(ctx, store.QueueFilter{Statuses: []string{"pending"}, Limit: 100})
	if len(items) != 2 {
		t.Fatalf("queue pending=%d (%+v)", len(items), items)
	}
	for _, q := range items {
		if q.Series == s1.Name {
			if q.Num != "2" || q.Title != "Levon Cade Run" || q.CandidateMD5 == "" {
				t.Fatalf("s1 queue row=%+v", q)
			}
		} else if q.Series == s2.Name {
			if q.Num != "6" || q.Title != "John Stone Break" {
				t.Fatalf("s2 queue row=%+v", q)
			}
		} else {
			t.Fatalf("unexpected series queued: %+v", q)
		}
	}
	for _, sid := range []int64{s4.ID, s5.ID} {
		if _, qerr := e.DB.QueueByItemKey(ctx, fmt.Sprintf("%s|%s", map[int64]string{s4.ID: "Fourth Series", s5.ID: "No Last Num"}[sid], map[int64]string{s4.ID: "Fourth Series Book", s5.ID: "No Last Num Book"}[sid])); qerr == nil {
			t.Fatalf("series %d should not be queued", sid)
		}
	}
	if after, _ := e.DB.GetSeries(ctx, s1.ID); after.LastNum == nil || *after.LastNum != 1 {
		t.Fatalf("last_num must not bump without grab: %+v", after.LastNum)
	}

	// Second run: everything seen (guid and title dedupe).
	res2, err := handleRSSSync(ctx, j, &e.Deps, log)
	if err != nil {
		t.Fatalf("rss run2: %v", err)
	}
	m2 := res2.(map[string]any)
	if m2["queued"].(int) != 0 {
		t.Fatalf("run2 queued=%v want 0", m2["queued"])
	}
	if m2["skipped_seen"].(int) != 3 {
		t.Fatalf("run2 skipped_seen=%v want 3", m2["skipped_seen"])
	}
	if m2["new_volumes"].(int) != 3 {
		t.Fatalf("new_volumes=%v want 3", m2["new_volumes"])
	}
}

func int64Ptr(v int64) *int64 { return &v }

func TestRSSSyncGrabBumpsLastNumOnlyOnSuccess(t *testing.T) {
	// First: grab=false leaves last_num unchanged.
	e := newJobEnv(t)
	ctx := context.Background()
	s := e.mkSeries(t, "Levon Cade", "Chuck Dixon", []string{"levon", "cade"}, int64Ptr(1))
	j := &store.Job{ID: 88, Name: "RSSSync", Args: `{"grab":false}`}
	log := NewLogger(nil, "RSSSync")
	res, err := handleRSSSync(ctx, j, &e.Deps, log)
	if err != nil {
		t.Fatal(err)
	}
	m := res.(map[string]any)
	if m["queued"].(int) != 1 || m["grabbed"].(int) != 0 {
		t.Fatalf("grab=false result=%v", m)
	}
	if after, _ := e.DB.GetSeries(ctx, s.ID); after.LastNum == nil || *after.LastNum != 1 {
		t.Fatalf("last_num=%v want 1", after.LastNum)
	}

	// Second: grab=true downloads via libgen stub and bumps last_num to 2.
	e2 := newJobEnv(t)
	epub := goodEpubBytes(t)
	stub := httptest.NewServer(grabStubHandler(epub))
	t.Cleanup(stub.Close)
	e2.Cfg.LibgenBase = stub.URL
	e2.Cfg.LibgenFallback = stub.URL
	row, _ := e2.DB.IndexerByName(ctx, "libgen")
	extra, _ := json.Marshal(map[string]string{"base_url": stub.URL, "fallback_url": stub.URL})
	row.Extra = string(extra)
	if err := e2.DB.UpdateIndexer(ctx, row); err != nil {
		t.Fatal(err)
	}
	s2 := e2.mkSeries(t, "Levon Cade", "Chuck Dixon", []string{"levon", "cade"}, int64Ptr(1))
	j2 := &store.Job{ID: 89, Name: "RSSSync", Args: `{"grab":true}`}
	log2 := NewLogger(nil, "RSSSync")
	res2, err := handleRSSSync(ctx, j2, &e2.Deps, log2)
	if err != nil {
		t.Fatalf("grab=true rss: %v\nlog:\n%s", err, log2.String())
	}
	m2 := res2.(map[string]any)
	if m2["grabbed"].(int) != 1 || m2["queued"].(int) != 1 {
		t.Fatalf("grab=true result=%v\nlog:\n%s", m2, log2.String())
	}
	after, _ := e2.DB.GetSeries(ctx, s2.ID)
	if after.LastNum == nil || *after.LastNum != 2 {
		t.Fatalf("last_num after grab=%v want 2", after.LastNum)
	}
	items, _, _ := e2.DB.ListQueue(ctx, store.QueueFilter{Limit: 10})
	if len(items) != 1 || items[0].Status != "completed" {
		t.Fatalf("queue after grab=%+v", items)
	}
}
