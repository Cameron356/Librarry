package torznab

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Cameron356/librarry/internal/store"
)

func testRow(serverURL, kind, key string) *store.Indexer {
	return &store.Indexer{
		ID: 999, Name: "prowlarr-test", Kind: kind, URL: serverURL + "/1/api",
		APIKey: key, APIPath: "/api", Categories: "[7000]",
		Extra: `{"category_extra":[7010],"limit":500}`, Priority: 25, Enabled: true,
		UpdatedAt: "2026-01-01T00:00:00.000Z",
	}
}

func TestParseCapsXMLAndJSON(t *testing.T) {
	raw, err := os.ReadFile("testdata/caps.xml")
	if err != nil {
		t.Fatal(err)
	}
	doc, err := parseCapsBytes(raw)
	if err != nil {
		t.Fatalf("parse xml caps: %v", err)
	}
	if !doc.Search || !doc.BookSearch || doc.TVSearch {
		t.Fatalf("searching flags: %+v", doc)
	}
	if doc.MaxLimit != 100 || doc.DefaultLimit != 50 {
		t.Fatalf("limits: %+v", doc)
	}
	if doc.ServerTitle != "Prowlarr" || doc.ServerVersion != "1.0" {
		t.Fatalf("server: %+v", doc)
	}
	if len(doc.Categories) != 2 || doc.Categories[0].ID != 7000 || len(doc.Categories[0].SubCategories) != 2 {
		t.Fatalf("categories: %+v", doc.Categories)
	}
	caps := doc.capabilities("torrent")
	if caps.Protocol != "torrent" || !caps.Search {
		t.Fatalf("caps: %+v", caps)
	}

	jsonBody := `{"server":{"title":"Prowlarr","version":"2"},"limits":{"max":200,"default":100},` +
		`"searching":{"search":true,"booksearch":{"available":true},"tvsearch":false},` +
		`"categories":[{"id":7000,"name":"Books","subCategories":[{"id":7020,"name":"EBook"}]}]}`
	jdoc, err := parseCapsBytes([]byte(jsonBody))
	if err != nil {
		t.Fatalf("parse json caps: %v", err)
	}
	if !jdoc.Search || !jdoc.BookSearch || jdoc.TVSearch {
		t.Fatalf("json searching: %+v", jdoc)
	}
	if jdoc.MaxLimit != 200 || len(jdoc.Categories) != 1 || len(jdoc.Categories[0].SubCategories) != 1 {
		t.Fatalf("json caps: %+v", jdoc)
	}
}

func TestConfigurableURLBaseAndAPIPath(t *testing.T) {
	row := &store.Indexer{ID: 1, Name: "x", Kind: "torznab", URL: "http://prowlarr:9696", APIPath: "/api"}
	c := New(row, nil)
	base, err := c.baseURL()
	if err != nil || base != "http://prowlarr:9696/api" {
		t.Fatalf("base=%q err=%v", base, err)
	}
	row.URL = "http://prowlarr:9696/1/api"
	base, err = c.baseURL()
	if err != nil || base != "http://prowlarr:9696/1/api" {
		t.Fatalf("base=%q err=%v", base, err)
	}
	row.URL = ""
	c2 := New(row, nil)
	if res := c2.Test(context.Background()); res.OK || res.Message != "url is empty" {
		t.Fatalf("empty url test=%+v", res)
	}
}

func TestCapsCacheAndRefresh(t *testing.T) {
	ResetCapsCache()
	capsXML, _ := os.ReadFile("testdata/caps.xml")
	var mu sync.Mutex
	calls := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		calls++
		mu.Unlock()
		_, _ = w.Write(capsXML)
	}))
	defer srv.Close()
	row := testRow(srv.URL, "torznab", "KEY")
	row.ID = 501
	c := New(row, nil)
	now := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	c.Now = func() time.Time { return now }
	c.SetCapsCacheTTL(time.Hour)
	if _, err := c.Capabilities(context.Background()); err != nil {
		t.Fatal(err)
	}
	if _, err := c.Capabilities(context.Background()); err != nil {
		t.Fatal(err)
	}
	if calls != 1 {
		t.Fatalf("caps calls=%d want 1 (cache miss)", calls)
	}
	// updated_at change invalidates key.
	row.UpdatedAt = "2026-01-02T00:00:00.000Z"
	if _, err := c.Capabilities(context.Background()); err != nil {
		t.Fatal(err)
	}
	if calls != 2 {
		t.Fatalf("caps calls=%d want 2 after updated_at change", calls)
	}
	// TTL expiry.
	now = now.Add(2 * time.Hour)
	if _, err := c.Capabilities(context.Background()); err != nil {
		t.Fatal(err)
	}
	if calls != 3 {
		t.Fatalf("caps calls=%d want 3 after ttl expiry", calls)
	}
	// Failures are not cached: point at a dead server.
	row2 := testRow("http://127.0.0.1:1", "torznab", "KEY")
	row2.ID = 502
	c2 := New(row2, nil)
	if _, err := c2.Capabilities(context.Background()); err == nil {
		t.Fatal("expected error from dead server")
	}
}

func TestSearchQueryParamsAndFieldMapping(t *testing.T) {
	ResetCapsCache()
	capsXML, _ := os.ReadFile("testdata/caps.xml")
	searchXML, _ := os.ReadFile("testdata/search.xml")
	var gotQuery url.Values
	var gotHeader string
	var gotPath string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		if q.Get("t") == "caps" {
			_, _ = w.Write(capsXML)
			return
		}
		gotQuery = q
		gotHeader = r.Header.Get("X-Api-Key")
		gotPath = r.URL.Path
		_, _ = w.Write(searchXML)
	}))
	defer srv.Close()
	row := testRow(srv.URL, "torznab", "SECRETKEY")
	row.ID = 601
	c := New(row, nil)
	rows, err := c.Search(context.Background(), Query{Query: "Levon Cade Run", Limit: 500, Offset: 5})
	if err != nil {
		t.Fatal(err)
	}
	if gotPath != "/1/api" {
		t.Fatalf("path=%q", gotPath)
	}
	if gotQuery.Get("t") != "search" || gotQuery.Get("q") != "Levon Cade Run" {
		t.Fatalf("query params=%v", gotQuery)
	}
	if gotQuery.Get("cat") != "7000,7010" {
		t.Fatalf("cat=%q", gotQuery.Get("cat"))
	}
	if gotQuery.Get("limit") != "100" { // clamped to caps max
		t.Fatalf("limit=%q", gotQuery.Get("limit"))
	}
	if gotQuery.Get("offset") != "5" || gotQuery.Get("extended") != "1" {
		t.Fatalf("offset/extended=%v", gotQuery)
	}
	if gotQuery.Get("apikey") != "SECRETKEY" || gotHeader != "SECRETKEY" {
		t.Fatalf("apikey query=%q header=%q", gotQuery.Get("apikey"), gotHeader)
	}
	if len(rows) != 2 {
		t.Fatalf("rows=%d (%+v)", len(rows), rows)
	}
	r := rows[0]
	if r.Indexer != "prowlarr-test" || r.IndexerID != 601 || r.Kind != "torznab" {
		t.Fatalf("identity=%+v", r)
	}
	if r.Title != "Chuck Dixon - Run (Levon Cade #3) [EPUB] (2019)" || r.Author != "Chuck Dixon" {
		t.Fatalf("title/author=%q / %q", r.Title, r.Author)
	}
	if r.Year != 2019 || r.Format != "epub" || r.Language != "en" {
		t.Fatalf("meta: %+v", r)
	}
	if r.SizeBytes != 1258291 || r.InfoURL != "http://prowlarr:9696/details/abc" {
		t.Fatalf("size/info: %+v", r)
	}
	if len(r.Categories) != 2 || r.Categories[0] != 7000 || r.Categories[1] != 7020 {
		t.Fatalf("cats=%v", r.Categories)
	}
	if r.InfoHash != "a1b2c3d4e5f6a1b2c3d4e5f6a1b2c3d4e5f6a1b2" || r.Protocol != "torrent" {
		t.Fatalf("infohash/proto=%q %q", r.InfoHash, r.Protocol)
	}
	if !strings.HasPrefix(r.MagnetURL, "magnet:?xt=urn:btih:"+r.InfoHash) {
		t.Fatalf("magnet=%q", r.MagnetURL)
	}
	if r.Seeders == nil || *r.Seeders != 12 || r.Leechers == nil || *r.Leechers != 3 || r.Grabs == nil || *r.Grabs != 44 {
		t.Fatalf("peers: %+v", r)
	}
	if r.PublishDate == nil || r.PublishDate.Year() != 2026 {
		t.Fatalf("pubdate=%v", r.PublishDate)
	}
	// Second item: nzb enclosure, 32-hex guid -> md5; link already has no apikey -> appended.
	r2 := rows[1]
	if r2.Protocol != "nzb" || r2.MD5 != "deadbeefdeadbeefdeadbeefdeadbeef" {
		t.Fatalf("nzb item: %+v", r2)
	}
	if r2.Categories == nil || len(r2.Categories) != 0 {
		t.Fatalf("empty categories should be empty slice: %v", r2.Categories)
	}
	if !strings.Contains(r2.Link, "apikey=SECRETKEY") || !strings.Contains(r2.Link, "nzb.nzb") {
		t.Fatalf("nzb link=%q", r2.Link)
	}
	if r2.SizeBytes != 2048 {
		t.Fatalf("nzb size=%d", r2.SizeBytes)
	}
}

func TestSearchLinksAndLenientParsing(t *testing.T) {
	const rss = `<?xml version="1.0" encoding="ISO-8859-1"?>
<rss version="2.0" xmlns:torznab="http://torznab.com/schemas/2015/feed"><channel>
<item>
  <title>Caf` + "\xe9" + ` Run</title>
  <guid>11111111111111111111111111111111</guid>
  <link>http://idx/download/1.torrent</link>
  <torznab:attr name="magneturl" value="magnet:?xt=urn:btih:feedfacefeedfacefeedfacefeedfacefeedface"/>
  <torznab:attr name="category" value="7000"/>
</item>
<item>
  <title>Infohash Only</title>
  <guid>urn:btih:abcdefabcdefabcdefabcdefabcdefabcdefabcd</guid>
  <link>http://idx/download/2.torrent</link>
</item>
<item>
  <title></title>
  <guid>skipme</guid>
</item>
<item>
  <title>Duplicate Guid</title>
  <guid>11111111111111111111111111111111</guid>
</item>
<item>
  <title>Third Book</title>
  <guid>33333333333333333333333333333333</guid>
  <link>http://idx/download/3</link>
  <enclosure url="http://idx/download/3.nzb" type="application/x-nzb" length="100"/>
</item>
</channel></rss>`
	rows, err := ParseSearch([]byte(rss), parseParams{IndexerID: 1, IndexerName: "idx", Kind: "torznab", APIKey: "k1"})
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	if len(rows) != 3 {
		t.Fatalf("rows=%d (%+v)", len(rows), rows)
	}
	// ISO-8859-1 decoded and magnet attr kept verbatim.
	if rows[0].Title != "Café Run" {
		t.Fatalf("title=%q", rows[0].Title)
	}
	if rows[0].MagnetURL != "magnet:?xt=urn:btih:feedfacefeedfacefeedfacefeedfacefeedface" {
		t.Fatalf("magnet=%q", rows[0].MagnetURL)
	}
	// Infohash-only guid -> magnet built.
	if rows[1].InfoHash != "abcdefabcdefabcdefabcdefabcdefabcdefabcd" {
		t.Fatalf("infohash=%q", rows[1].InfoHash)
	}
	wantMag := "magnet:?xt=urn:btih:abcdefabcdefabcdefabcdefabcdefabcdefabcd&dn=Infohash+Only"
	if rows[1].MagnetURL != wantMag {
		t.Fatalf("magnet=%q want %q", rows[1].MagnetURL, wantMag)
	}
	// NZB link without apikey: Link gets apikey appended; protocol nzb.
	if rows[2].Protocol != "nzb" {
		t.Fatalf("proto=%q", rows[2].Protocol)
	}
	if rows[2].Link != "http://idx/download/3?apikey=k1" {
		t.Fatalf("link=%q", rows[2].Link)
	}
	if rows[2].MagnetURL != "" {
		t.Fatalf("nzb magnet=%q", rows[2].MagnetURL)
	}
}

func TestSearchErrorsAndSecretScrubbing(t *testing.T) {
	ResetCapsCache()
	cases := []struct {
		name    string
		status  int
		body    string
		wantSub string
	}{
		{"http500", 500, "internal error apikey=SECRETKEY boom", "HTTP 500"},
		{"html", 200, "<html><body>bad key SECRETKEY</body></html>", "unexpected HTML response"},
		{"malformed", 200, "<rss><channel><item></rss>", "invalid search XML"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Query().Get("t") == "caps" {
					w.WriteHeader(500)
					_, _ = w.Write([]byte("caps down SECRETKEY"))
					return
				}
				w.WriteHeader(tc.status)
				_, _ = w.Write([]byte(tc.body))
			}))
			defer srv.Close()
			row := testRow(srv.URL, "torznab", "SECRETKEY")
			row.ID = 701
			c := New(row, nil)
			_, err := c.Search(context.Background(), Query{Query: "x"})
			if err == nil {
				t.Fatal("expected error")
			}
			msg := err.Error()
			if !strings.Contains(msg, tc.wantSub) {
				t.Fatalf("err=%q want substring %q", msg, tc.wantSub)
			}
			if strings.Contains(msg, "SECRETKEY") {
				t.Fatalf("key leaked in error: %q", msg)
			}
		})
	}
}

func TestGetURL(t *testing.T) {
	row := testRow("http://prowlarr:9696", "torznab", "k")
	row.ID = 800
	c := New(row, nil)
	u, err := c.GetURL("abc/123")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(u, "/1/api?") || !strings.Contains(u, "t=get") || !strings.Contains(u, "apikey=k") {
		t.Fatalf("get url=%q", u)
	}
	if !strings.Contains(u, "id=abc%2F123") {
		t.Fatalf("id not escaped: %q", u)
	}
}

func TestBooksearchFallback(t *testing.T) {
	ResetCapsCache()
	capsXML, _ := os.ReadFile("testdata/caps.xml")
	var order []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		tval := r.URL.Query().Get("t")
		if tval == "caps" {
			_, _ = w.Write(capsXML)
			return
		}
		order = append(order, tval+"?"+r.URL.Query().Get("title")+"|"+r.URL.Query().Get("author"))
		if tval == "booksearch" {
			w.WriteHeader(400)
			_, _ = w.Write([]byte("bad booksearch"))
			return
		}
		fmt.Fprint(w, `<rss version="2.0"><channel><item><title>Fallback Title</title><guid>abc</guid><link>http://x/1</link></item></channel></rss>`)
	}))
	defer srv.Close()
	row := testRow(srv.URL, "torznab", "k")
	row.ID = 801
	row.Extra = `{"use_booksearch":true}`
	c := New(row, nil)
	rows, err := c.Search(context.Background(), Query{Query: "Fallback Title", Title: "Fallback Title", Author: "A. Author"})
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 1 || rows[0].Title != "Fallback Title" {
		t.Fatalf("rows=%+v", rows)
	}
	if len(order) != 2 || !strings.HasPrefix(order[0], "booksearch?Fallback Title|A. Author") || order[1] != "search?|" {
		t.Fatalf("call order=%v", order)
	}
}

func TestTestDetailsShapes(t *testing.T) {
	ResetCapsCache()
	capsXML, _ := os.ReadFile("testdata/caps.xml")
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write(capsXML)
	}))
	defer srv.Close()
	row := testRow(srv.URL, "torznab", "SECRETKEY")
	row.ID = 802
	res := New(row, nil).Test(context.Background())
	if !res.OK || res.Message != "caps ok" {
		t.Fatalf("test res=%+v", res)
	}
	if res.Details["protocol"] != "torrent" || res.Details["category_count"] != 2 {
		t.Fatalf("details=%+v", res.Details)
	}
	if _, ok := res.Details["searching"]; !ok {
		t.Fatalf("missing searching: %+v", res.Details)
	}
	if _, ok := res.Details["url_host"]; !ok {
		t.Fatalf("missing url_host: %+v", res.Details)
	}
	// HTTP error message.
	bad := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(503)
		_, _ = io.WriteString(w, "down")
	}))
	defer bad.Close()
	row2 := testRow(bad.URL, "newznab", "SECRETKEY")
	row2.ID = 803
	r2 := New(row2, nil).Test(context.Background())
	if r2.OK || r2.Message != "HTTP 503" {
		t.Fatalf("bad test res=%+v", r2)
	}
	// Invalid caps XML.
	invalid := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, "<caps><broken")
	}))
	defer invalid.Close()
	row3 := testRow(invalid.URL, "torznab", "SECRETKEY")
	row3.ID = 804
	r3 := New(row3, nil).Test(context.Background())
	if r3.OK || !strings.HasPrefix(r3.Message, "invalid caps XML") {
		t.Fatalf("invalid caps test res=%+v", r3)
	}
}
