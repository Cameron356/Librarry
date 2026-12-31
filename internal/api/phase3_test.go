package api

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Cameron356/librarry/internal/indexers/torznab"
	"github.com/Cameron356/librarry/internal/store"
)

const p3CapsXML = `<caps><server title="Prowlarr" version="1.0"/><limits max="100" default="50"/>` +
	`<searching><search available="yes" supported="yes"/><booksearch available="yes" supported="yes"/><tvsearch available="no" supported="no"/></searching>` +
	`<categories><category id="7000" name="Books"><subcat id="7020" name="EBook"/></category></categories></caps>`

func p3Item(title, guid, infohash string) string {
	return fmt.Sprintf(`<item><title>%s</title><guid>%s</guid><link>http://idx/dl/%s</link>`+
		`<torznab:attr name="infohash" value="%s"/>`+
		`<torznab:attr name="category" value="7000"/><torznab:attr name="category" value="7020"/>`+
		`<torznab:attr name="format" value="epub"/><torznab:attr name="year" value="2019"/>`+
		`<torznab:attr name="author" value="Chuck Dixon"/><torznab:attr name="seeders" value="8"/>`+
		`<torznab:attr name="size" value="1258291"/></item>`, title, guid, guid, infohash)
}

func p3RSS(items ...string) string {
	return `<?xml version="1.0"?><rss version="2.0" xmlns:torznab="http://torznab.com/schemas/2015/feed"><channel>` +
		strings.Join(items, "") + `</channel></rss>`
}

func p3TorznabServer(t *testing.T, rss string, status int) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("t") == "caps" {
			if status != 0 && status != 200 {
				w.WriteHeader(status)
				_, _ = w.Write([]byte("caps down"))
				return
			}
			_, _ = w.Write([]byte(p3CapsXML))
			return
		}
		if status != 0 && status != 200 {
			w.WriteHeader(status)
			_, _ = w.Write([]byte("search down"))
			return
		}
		_, _ = w.Write([]byte(rss))
	}))
	t.Cleanup(srv.Close)
	return srv
}

func p3LibgenServer(t *testing.T, md5, title string) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.Contains(r.URL.RawQuery, "req=") {
			fmt.Fprintf(w, `<html><table><tr>
<td><a href="edition.php?id=1">%s</a></td><td>Chuck Dixon</td><td>x</td><td>2019</td><td>English</td><td>x</td><td>1.2 MB</td><td>epub</td><td><a href="ads.php?md5=%s">ads</a></td>
</tr></table></html>`, title, md5)
			return
		}
		_, _ = w.Write([]byte("<html>libgen</html>"))
	}))
	t.Cleanup(srv.Close)
	return srv
}

func (e *testEnv) setLibgenBase(t *testing.T, url string) {
	t.Helper()
	ctx := context.Background()
	row, err := e.DB.IndexerByName(ctx, "libgen")
	if err != nil {
		t.Fatal(err)
	}
	extra, _ := json.Marshal(map[string]string{"base_url": url, "fallback_url": url})
	row.Extra = string(extra)
	if err := e.DB.UpdateIndexer(ctx, row); err != nil {
		t.Fatal(err)
	}
	e.Cfg.LibgenBase = url
	e.Cfg.LibgenFallback = url
}

func (e *testEnv) createTorznab(t *testing.T, name, url, key string, priority int) int64 {
	t.Helper()
	resp, raw := e.do(t, "POST", "/api/v1/indexer", map[string]any{
		"name": name, "kind": "torznab", "url": url, "api_key": key, "priority": priority,
	}, e.admin())
	if resp.StatusCode != 201 {
		t.Fatalf("create indexer status=%d body=%s", resp.StatusCode, raw)
	}
	return int64(decodeMap(t, raw)["id"].(float64))
}

func TestSearchMergesLibgenAndTorznab(t *testing.T) {
	torznab.ResetCapsCache()
	e := newTestEnv(t)
	lgMD5 := "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	lg := p3LibgenServer(t, lgMD5, "Levon Cade Run")
	e.setLibgenBase(t, lg.URL)

	rss := p3RSS(
		p3Item("Chuck Dixon - Run (Levon Cade #3) [EPUB] (2019)", "1111111111111111111111111111111111111111", "1111111111111111111111111111111111111111"),
	)
	ts := p3TorznabServer(t, rss, 200)
	idxID := e.createTorznab(t, "prowlarr-1", ts.URL+"/1/api", "supersecretkey1234", 20)

	resp, raw := e.do(t, "GET", "/api/v1/search?q=Levon%20Cade%20Run&limit=10", nil, e.admin())
	if resp.StatusCode != 200 {
		t.Fatalf("search status=%d body=%s", resp.StatusCode, raw)
	}
	if strings.Contains(string(raw), "supersecretkey1234") {
		t.Fatalf("search leaked indexer key: %s", raw)
	}
	m := decodeMap(t, raw)
	sources := m["sources_used"].([]any)
	if len(sources) != 2 || sources[0] != "libgen" || sources[1] != "prowlarr-1" {
		t.Fatalf("sources_used=%v", sources)
	}
	results := m["results"].([]any)
	if len(results) != 2 {
		t.Fatalf("results=%d body=%s", len(results), raw)
	}
	for _, rv := range results {
		r := rv.(map[string]any)
		for _, key := range []string{"id", "indexer_id", "indexer", "kind", "protocol", "title", "author",
			"year", "format", "ext", "lang", "size", "size_bytes", "source", "md5", "infohash",
			"categories", "publish_date", "info_url", "guid", "score", "recall", "precision",
			"blocklisted", "owned", "canGrab", "reject_reasons", "also_on"} {
			if _, ok := r[key]; !ok {
				t.Fatalf("result missing %q: %v", key, r)
			}
		}
		if _, has := r["download_url"]; has {
			t.Fatal("search result must not include download_url")
		}
		if _, has := r["magnet_url"]; has {
			t.Fatal("search result must not include magnet_url")
		}
	}
	// The torznab hit is present with its indexer id.
	foundTZ := false
	for _, rv := range results {
		r := rv.(map[string]any)
		if r["indexer"] == "prowlarr-1" {
			foundTZ = true
			if int64(r["indexer_id"].(float64)) != idxID || r["kind"] != "torznab" || r["protocol"] != "torrent" {
				t.Fatalf("torznab hit=%v", r)
			}
		}
	}
	if !foundTZ {
		t.Fatal("mock torznab result missing")
	}

	// Dead indexer produces errors[] entry without leaking keys.
	dead := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
	deadURL := dead.URL
	dead.Close()
	e.createTorznab(t, "dead-idx", deadURL+"/9/api", "deadkeysecret", 30)
	resp, raw = e.do(t, "GET", "/api/v1/search?q=Levon%20Cade%20Run&limit=10", nil, e.admin())
	if resp.StatusCode != 200 {
		t.Fatalf("search with dead status=%d body=%s", resp.StatusCode, raw)
	}
	if strings.Contains(string(raw), "deadkeysecret") || strings.Contains(string(raw), "supersecretkey1234") {
		t.Fatalf("key leaked in search body: %s", raw)
	}
	m = decodeMap(t, raw)
	errs := m["errors"].([]any)
	if len(errs) != 1 {
		t.Fatalf("errors=%v", errs)
	}
	em := errs[0].(map[string]any)
	if em["indexer"] != "dead-idx" || em["message"] == "" {
		t.Fatalf("error entry=%v", em)
	}
}

func TestInteractiveSearchKeyedByIndexerAndFilters(t *testing.T) {
	torznab.ResetCapsCache()
	e := newTestEnv(t)
	ctx := context.Background()
	s := &store.Series{Name: "Levon Cade", Author: "Chuck Dixon", Monitored: true, Status: "continuing", Sources: []string{"api"}}
	if err := e.DB.CreateSeries(ctx, s); err != nil {
		t.Fatal(err)
	}
	b := &store.Book{SeriesID: &s.ID, Title: "Run", Author: "Chuck Dixon", Monitored: true, Status: "wanted"}
	if err := e.DB.CreateBook(ctx, b); err != nil {
		t.Fatal(err)
	}
	rss := p3RSS(
		p3Item("Chuck Dixon - Run (Levon Cade #3) [EPUB] (2019)", "1111111111111111111111111111111111111111", "1111111111111111111111111111111111111111"),
		p3Item("Chuck Dixon - Run Again (Levon Cade #4) [EPUB] (2019)", "2222222222222222222222222222222222222222", "2222222222222222222222222222222222222222"),
		p3Item("Chuck Dixon - Run Omnibus (Levon Cade #3) [EPUB] (2019)", "3333333333333333333333333333333333333333", "3333333333333333333333333333333333333333"),
	)
	ts := p3TorznabServer(t, rss, 200)
	e.createTorznab(t, "prowlarr-1", ts.URL+"/1/api", "k1234567", 20)
	// Blocklist the Run release by 32-hex guid/md5.
	if err := e.DB.BlocklistAdd(ctx, &b.ID, &s.ID, "Run", "1111111111111111111111111111111111111111", "prowlarr-1", "manual", ""); err != nil {
		t.Fatal(err)
	}
	booksBefore, btotal, _ := e.DB.ListBooks(ctx, store.BookFilter{Limit: 100})
	_ = btotal
	resp, raw := e.do(t, "POST", "/api/v1/search/interactive", map[string]any{"book_id": b.ID}, e.admin())
	if resp.StatusCode != 200 {
		t.Fatalf("interactive status=%d body=%s", resp.StatusCode, raw)
	}
	m := decodeMap(t, raw)
	if int64(m["book_id"].(float64)) != b.ID {
		t.Fatalf("book_id echo=%v", m["book_id"])
	}
	results := m["results"].(map[string]any)
	if _, ok := results["libgen"]; !ok {
		t.Fatalf("missing libgen key: %v", results)
	}
	items, ok := results["prowlarr-1"].([]any)
	if !ok || len(items) != 3 {
		t.Fatalf("prowlarr-1 items=%v", results["prowlarr-1"])
	}
	runBlocked := false
	standoffOK := false
	for _, iv := range items {
		it := iv.(map[string]any)
		for _, key := range []string{"id", "indexer_id", "indexer", "guid", "categories", "info_hash",
			"canGrab", "reject_reasons", "magnet_url"} {
			if _, ok := it[key]; !ok {
				t.Fatalf("interactive item missing %q: %v", key, it)
			}
		}
		if !strings.HasPrefix(it["magnet_url"].(string), "magnet:") {
			t.Fatalf("magnet_url=%v", it["magnet_url"])
		}
		title := it["title"].(string)
		if strings.Contains(title, "Run (") {
			runBlocked = true
			if it["canGrab"] != false || it["blocklisted"] != true {
				t.Fatalf("blocked item=%v", it)
			}
			reasons := it["reject_reasons"].([]any)
			found := false
			for _, rv := range reasons {
				if rv == "blocklisted" || rv == "blocklisted_title" {
					found = true
				}
			}
			if !found {
				t.Fatalf("blocklist reason missing: %v", reasons)
			}
		}
		if strings.Contains(title, "Run Again") {
			standoffOK = true
			if it["canGrab"] != true || len(it["reject_reasons"].([]any)) != 0 {
				t.Fatalf("standoff should be grabbable: %v", it)
			}
		}
		if strings.Contains(title, "Omnibus") && it["canGrab"] == true {
			t.Fatalf("omnibus should be rejected: %v", it)
		}
	}
	if !runBlocked || !standoffOK {
		t.Fatalf("expected blocked Run and ok Standoff: runBlocked=%v standoffOK=%v", runBlocked, standoffOK)
	}
	// Never mutates DB.
	after, _, _ := e.DB.ListBooks(ctx, store.BookFilter{Limit: 100})
	if len(after) != len(booksBefore) {
		t.Fatalf("interactive search mutated books: %d -> %d", len(booksBefore), len(after))
	}
}

func TestIndexerCapsAndTestShapes(t *testing.T) {
	torznab.ResetCapsCache()
	e := newTestEnv(t)
	rss := p3RSS(p3Item("Chuck Dixon - Run (Levon Cade #3) [EPUB] (2019)", "1111111111111111111111111111111111111111", "1111111111111111111111111111111111111111"))
	ts := p3TorznabServer(t, rss, 200)
	id := e.createTorznab(t, "prowlarr-caps", ts.URL+"/1/api", "capssecret9999", 20)

	resp, raw := e.do(t, "GET", "/api/v1/indexer/"+itoa(id)+"/caps", nil, e.admin())
	if resp.StatusCode != 200 {
		t.Fatalf("caps status=%d body=%s", resp.StatusCode, raw)
	}
	if strings.Contains(string(raw), "capssecret9999") {
		t.Fatal("caps leaked key")
	}
	cm := decodeMap(t, raw)
	if cm["protocol"] != "torrent" || cm["search"] != true || cm["booksearch"] != true {
		t.Fatalf("caps=%v", cm)
	}
	searching := cm["searching"].(map[string]any)
	if searching["search"] != true || searching["tvsearch"] != false {
		t.Fatalf("searching=%v", searching)
	}
	if cm["default_limit"].(float64) != 50 || cm["max_limit"].(float64) != 100 {
		t.Fatalf("limits=%v", cm)
	}
	cats := cm["categories"].([]any)
	if len(cats) != 1 || cats[0].(map[string]any)["id"].(float64) != 7000 {
		t.Fatalf("categories=%v", cats)
	}

	// Saved test persists last_test_* and returns rich details.
	resp, raw = e.do(t, "POST", "/api/v1/indexer/"+itoa(id)+"/test", nil, e.admin())
	if resp.StatusCode != 200 {
		t.Fatalf("test status=%d body=%s", resp.StatusCode, raw)
	}
	tm := decodeMap(t, raw)
	if tm["ok"] != true || tm["message"] != "caps ok" {
		t.Fatalf("test=%v", tm)
	}
	details := tm["details"].(map[string]any)
	for _, k := range []string{"status", "url_host", "protocol", "server", "limits", "searching", "categories", "category_count"} {
		if _, ok := details[k]; !ok {
			t.Fatalf("test details missing %q: %v", k, details)
		}
	}
	if details["category_count"].(float64) != 1 {
		t.Fatalf("category_count=%v", details["category_count"])
	}
	got, _ := e.DB.GetIndexer(context.Background(), id)
	if got.LastTestOK == nil || !*got.LastTestOK || got.LastTestAt == nil || got.LastTestMessage != "caps ok" {
		t.Fatalf("persisted test fields=%+v", got)
	}

	// Unsaved libgen test details shape.
	lg := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("User-Agent") != "librarry-indexer-test" {
			t.Errorf("ua=%q", r.Header.Get("User-Agent"))
		}
		w.WriteHeader(200)
	}))
	defer lg.Close()
	resp, raw = e.do(t, "POST", "/api/v1/indexer/test", map[string]any{
		"name": "lg", "kind": "libgen", "extra": map[string]any{"base_url": lg.URL},
	}, e.admin())
	if resp.StatusCode != 200 {
		t.Fatalf("unsaved test status=%d body=%s", resp.StatusCode, raw)
	}
	lm := decodeMap(t, raw)
	ld := lm["details"].(map[string]any)
	if lm["ok"] != true || ld["status"].(float64) != 200 || ld["base_url"] != lg.URL {
		t.Fatalf("libgen test=%v", lm)
	}

	// Failure saved test: HTTP 500 -> ok false, message "HTTP 500", persisted.
	bad := p3TorznabServer(t, "", 500)
	badID := e.createTorznab(t, "prowlarr-bad", bad.URL+"/1/api", "badkeysecret", 21)
	resp, raw = e.do(t, "POST", "/api/v1/indexer/"+itoa(badID)+"/test", nil, e.admin())
	if resp.StatusCode != 200 {
		t.Fatalf("bad test status=%d body=%s", resp.StatusCode, raw)
	}
	bm := decodeMap(t, raw)
	if bm["ok"] != false || bm["message"] != "HTTP 500" {
		t.Fatalf("bad test=%v", bm)
	}
	if strings.Contains(string(raw), "badkeysecret") {
		t.Fatal("bad test leaked key")
	}
	gotBad, _ := e.DB.GetIndexer(context.Background(), badID)
	if gotBad.LastTestOK == nil || *gotBad.LastTestOK || gotBad.LastTestMessage != "HTTP 500" {
		t.Fatalf("bad persisted test=%+v", gotBad)
	}
}

func TestProwlarrImportHelper(t *testing.T) {
	e := newTestEnv(t)
	var gotKey string
	var gotPath string
	prowlarr := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotKey = r.Header.Get("X-Api-Key")
		gotPath = r.URL.Path
		fmt.Fprint(w, `[
			{"id":1,"name":"1337x","protocol":"torrent","definition":{"name":"1337x"}},
			{"id":4,"name":"NZBgeek","protocol":"usenet","definition":{"name":"NZB Geek"}},
			{"id":9,"name":"Skipped","protocol":"usenet","definition":{"name":"Other"}}
		]`)
	}))
	defer prowlarr.Close()
	resp, raw := e.do(t, "POST", "/api/v1/indexer/import/prowlarr", map[string]any{
		"url": prowlarr.URL, "api_key": "prowlarrkey123", "protocols": []string{"torrent", "usenet"},
		"categories": []int{7000},
	}, e.admin())
	if resp.StatusCode != 200 {
		t.Fatalf("import status=%d body=%s", resp.StatusCode, raw)
	}
	if gotKey != "prowlarrkey123" || gotPath != "/api/v1/indexer" {
		t.Fatalf("prowlarr call key=%q path=%q", gotKey, gotPath)
	}
	m := decodeMap(t, raw)
	if m["created"].(float64) != 3 || m["updated"].(float64) != 0 || m["skipped"].(float64) != 0 {
		t.Fatalf("import result=%v", m)
	}
	items := m["items"].([]any)
	if len(items) != 3 {
		t.Fatalf("items=%d", len(items))
	}
	byName := map[string]map[string]any{}
	for _, iv := range items {
		it := iv.(map[string]any)
		byName[it["name"].(string)] = it
	}
	tor := byName["prowlarr-1337x"]
	if tor == nil || tor["kind"] != "torznab" || tor["url"] != prowlarr.URL+"/1/api" || tor["priority"].(float64) != 51 {
		t.Fatalf("torrent row=%v", tor)
	}
	usenet := byName["prowlarr-nzb-geek"]
	if usenet == nil || usenet["kind"] != "newznab" || usenet["url"] != prowlarr.URL+"/4/api" {
		t.Fatalf("usenet row=%v", usenet)
	}
	extra := tor["extra"].(map[string]any)
	if extra["prowlarr_indexer_id"].(float64) != 1 {
		t.Fatalf("extra=%v", extra)
	}
	// Re-import updates instead of creating.
	resp, raw = e.do(t, "POST", "/api/v1/indexer/import/prowlarr", map[string]any{
		"url": prowlarr.URL, "api_key": "prowlarrkey123", "protocols": []string{"torrent"},
		"categories": []int{7000},
	}, e.admin())
	if resp.StatusCode != 200 {
		t.Fatalf("reimport status=%d body=%s", resp.StatusCode, raw)
	}
	m2 := decodeMap(t, raw)
	if m2["created"].(float64) != 0 || m2["updated"].(float64) != 1 || m2["skipped"].(float64) != 2 {
		t.Fatalf("reimport=%v", m2)
	}
}

func TestBlocklistCRUD(t *testing.T) {
	e := newTestEnv(t)
	ctx := context.Background()
	s := &store.Series{Name: "Levon Cade", Author: "Chuck Dixon", Monitored: true, Status: "continuing", Sources: []string{"api"}}
	if err := e.DB.CreateSeries(ctx, s); err != nil {
		t.Fatal(err)
	}
	b := &store.Book{SeriesID: &s.ID, Title: "Run", Author: "Chuck Dixon", Monitored: true, Status: "wanted"}
	if err := e.DB.CreateBook(ctx, b); err != nil {
		t.Fatal(err)
	}
	resp, raw := e.do(t, "POST", "/api/v1/blocklist", map[string]any{
		"book_id": b.ID, "hash": "ABC123", "title": "Run", "source": "manual", "reason": "bad copy",
	}, e.admin())
	if resp.StatusCode != 201 {
		t.Fatalf("create blocklist status=%d body=%s", resp.StatusCode, raw)
	}
	if loc := resp.Header.Get("Location"); !strings.HasPrefix(loc, "/api/v1/blocklist/") {
		t.Fatalf("location=%q", loc)
	}
	created := decodeMap(t, raw)
	if created["hash"] != "abc123" || created["title_norm"] != "run" || created["reason"] != "bad copy" {
		t.Fatalf("created=%v", created)
	}
	if int64(created["book_id"].(float64)) != b.ID || int64(created["series_id"].(float64)) != s.ID {
		t.Fatalf("links=%v", created)
	}
	bID := int64(created["id"].(float64))

	// Duplicate hash is a no-op and returns the existing row.
	resp, raw = e.do(t, "POST", "/api/v1/blocklist", map[string]any{"hash": "abc123", "title": "Run"}, e.admin())
	if resp.StatusCode != 201 {
		t.Fatalf("dup status=%d body=%s", resp.StatusCode, raw)
	}
	dup := decodeMap(t, raw)
	if int64(dup["id"].(float64)) != bID {
		t.Fatalf("dup id=%v want %d", dup["id"], bID)
	}

	resp, raw = e.do(t, "GET", "/api/v1/blocklist", nil, e.admin())
	if resp.StatusCode != 200 {
		t.Fatalf("list status=%d body=%s", resp.StatusCode, raw)
	}
	lm := decodeMap(t, raw)
	if lm["total"].(float64) != 1 || lm["page"].(float64) != 1 {
		t.Fatalf("list=%v", lm)
	}
	item := lm["items"].([]any)[0].(map[string]any)
	for _, k := range []string{"id", "book_id", "series_id", "title", "title_norm", "hash", "source", "indexer_id", "reason", "message", "created_at"} {
		if _, ok := item[k]; !ok {
			t.Fatalf("blocklist item missing %q: %v", k, item)
		}
	}
	// Filter by book_id.
	resp, raw = e.do(t, "GET", "/api/v1/blocklist?book_id="+itoa(b.ID), nil, e.admin())
	if resp.StatusCode != 200 || decodeMap(t, raw)["total"].(float64) != 1 {
		t.Fatalf("book filter=%s", raw)
	}
	// Delete -> 204, then 404.
	resp, _ = e.do(t, "DELETE", "/api/v1/blocklist/"+itoa(bID), nil, e.admin())
	if resp.StatusCode != 204 {
		t.Fatalf("delete status=%d", resp.StatusCode)
	}
	resp, raw = e.do(t, "GET", "/api/v1/blocklist", nil, e.admin())
	if decodeMap(t, raw)["total"].(float64) != 0 {
		t.Fatalf("after delete total=%s", raw)
	}
	resp, _ = e.do(t, "DELETE", "/api/v1/blocklist/"+itoa(bID), nil, e.admin())
	if resp.StatusCode != 404 {
		t.Fatalf("delete missing status=%d", resp.StatusCode)
	}
}
