package api

import (
	"io"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/fstest"
)

func webTestServer(t *testing.T, e *testEnv) *httptest.Server {
	t.Helper()
	ts := httptest.NewServer(e.Server.Handler())
	t.Cleanup(ts.Close)
	return ts
}

func webDo(t *testing.T, c *http.Client, method, url string) (*http.Response, string) {
	t.Helper()
	if c == nil {
		c = http.DefaultClient
	}
	req, err := http.NewRequest(method, url, nil)
	if err != nil {
		t.Fatal(err)
	}
	resp, err := c.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	raw, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	return resp, string(raw)
}

func noRedirectClient() *http.Client {
	return &http.Client{CheckRedirect: func(req *http.Request, via []*http.Request) error {
		return http.ErrUseLastResponse
	}}
}

func TestWebUIServesEmbeddedSPA(t *testing.T) {
	e := newTestEnv(t)
	ts := webTestServer(t, e)

	// Root serves index.html with no-cache.
	resp, body := webDo(t, nil, http.MethodGet, ts.URL+"/")
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET / status=%d", resp.StatusCode)
	}
	if ct := resp.Header.Get("Content-Type"); !strings.Contains(ct, "text/html") {
		t.Fatalf("GET / content-type=%q", ct)
	}
	if cc := resp.Header.Get("Cache-Control"); cc != "no-cache" {
		t.Fatalf("GET / cache-control=%q", cc)
	}
	if !strings.Contains(body, `id="app"`) {
		t.Fatalf("GET / did not serve index.html: %s", body[:min(len(body), 200)])
	}

	// Assets serve immutable with the right content type.
	entries, err := fs.ReadDir(e.Server.WebFS, "assets")
	if err != nil || len(entries) == 0 {
		t.Fatalf("no embedded assets: %v", err)
	}
	jsName := ""
	for _, ent := range entries {
		if strings.HasSuffix(ent.Name(), ".js") {
			jsName = ent.Name()
			break
		}
	}
	if jsName == "" {
		t.Fatalf("no embedded JS asset in %v", entries)
	}
	resp, body = webDo(t, nil, http.MethodGet, ts.URL+"/assets/"+jsName)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET asset status=%d", resp.StatusCode)
	}
	if ct := resp.Header.Get("Content-Type"); !strings.Contains(ct, "javascript") {
		t.Fatalf("asset content-type=%q", ct)
	}
	if cc := resp.Header.Get("Cache-Control"); !strings.Contains(cc, "immutable") || !strings.Contains(cc, "max-age=31536000") {
		t.Fatalf("asset cache-control=%q", cc)
	}
	if len(body) == 0 {
		t.Fatal("asset body empty")
	}

	// Non-API deep path falls back to index.html (no-cache).
	resp, body = webDo(t, nil, http.MethodGet, ts.URL+"/series/42/deep")
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("SPA fallback status=%d", resp.StatusCode)
	}
	if cc := resp.Header.Get("Cache-Control"); cc != "no-cache" {
		t.Fatalf("fallback cache-control=%q", cc)
	}
	if !strings.Contains(body, `id="app"`) {
		t.Fatal("SPA fallback did not return index.html")
	}

	// Missing assets are 404 JSON, not index.html.
	resp, body = webDo(t, nil, http.MethodGet, ts.URL+"/assets/missing-file.js")
	if resp.StatusCode != http.StatusNotFound {
		t.Fatalf("missing asset status=%d", resp.StatusCode)
	}
	if !strings.Contains(body, `"not_found"`) {
		t.Fatalf("missing asset body=%s", body)
	}

	// Unknown API routes keep the JSON error envelope.
	resp, body = webDo(t, nil, http.MethodGet, ts.URL+"/api/v1/definitely-not-a-route")
	if resp.StatusCode != http.StatusNotFound {
		t.Fatalf("unknown API status=%d body=%s", resp.StatusCode, body)
	}
	if ct := resp.Header.Get("Content-Type"); !strings.Contains(ct, "application/json") {
		t.Fatalf("unknown API content-type=%q", ct)
	}
	if !strings.Contains(body, `"not_found"`) {
		t.Fatalf("unknown API body=%s", body)
	}
	resp, body = webDo(t, nil, http.MethodGet, ts.URL+"/api/v2/nope")
	if resp.StatusCode != http.StatusNotFound || !strings.Contains(body, `"not_found"`) {
		t.Fatalf("/api/v2 status=%d body=%s", resp.StatusCode, body)
	}

	// Public API health is never shadowed by the SPA.
	resp, body = webDo(t, nil, http.MethodGet, ts.URL+"/api/v1/system/health")
	if resp.StatusCode != http.StatusOK || !strings.Contains(body, `"status"`) {
		t.Fatalf("health status=%d body=%s", resp.StatusCode, body)
	}

	// Non-GET on the SPA handler is JSON 405; HEAD on root works.
	resp, body = webDo(t, nil, http.MethodPost, ts.URL+"/not-an-api")
	if resp.StatusCode != http.StatusMethodNotAllowed || !strings.Contains(body, `"method_not_allowed"`) {
		t.Fatalf("POST /not-an-api status=%d body=%s", resp.StatusCode, body)
	}
	resp, _ = webDo(t, nil, http.MethodHead, ts.URL+"/")
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("HEAD / status=%d", resp.StatusCode)
	}
}

func TestWebUIBasePathTrailingSlashRedirectAndMount(t *testing.T) {
	e := newTestEnv(t)
	e.Cfg.API.BasePath = "/librarry"
	ts := webTestServer(t, e)
	c := noRedirectClient()

	for _, tc := range []struct{ req, loc string }{
		{"/librarry", "/librarry/"},
		{"/librarry?x=1", "/librarry/?x=1"},
		{"/", "/librarry/"},
	} {
		resp, _ := webDo(t, c, http.MethodGet, ts.URL+tc.req)
		if resp.StatusCode != http.StatusMovedPermanently {
			t.Fatalf("GET %s status=%d want 301", tc.req, resp.StatusCode)
		}
		if loc := resp.Header.Get("Location"); loc != tc.loc {
			t.Fatalf("GET %s location=%q want %q", tc.req, loc, tc.loc)
		}
	}

	resp, body := webDo(t, nil, http.MethodGet, ts.URL+"/librarry/")
	if resp.StatusCode != http.StatusOK || !strings.Contains(body, `id="app"`) {
		t.Fatalf("GET /librarry/ status=%d body=%s", resp.StatusCode, body[:min(len(body), 200)])
	}
	if cc := resp.Header.Get("Cache-Control"); cc != "no-cache" {
		t.Fatalf("base index cache-control=%q", cc)
	}

	entries, _ := fs.ReadDir(e.Server.WebFS, "assets")
	jsName := ""
	for _, ent := range entries {
		if strings.HasSuffix(ent.Name(), ".js") {
			jsName = ent.Name()
			break
		}
	}
	if jsName == "" {
		t.Fatal("no embedded JS asset")
	}
	resp, _ = webDo(t, nil, http.MethodGet, ts.URL+"/librarry/assets/"+jsName)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("base asset status=%d", resp.StatusCode)
	}
	if cc := resp.Header.Get("Cache-Control"); !strings.Contains(cc, "immutable") {
		t.Fatalf("base asset cache-control=%q", cc)
	}

	resp, body = webDo(t, nil, http.MethodGet, ts.URL+"/librarry/api/v1/system/health")
	if resp.StatusCode != http.StatusOK || !strings.Contains(body, `"status"`) {
		t.Fatalf("base health status=%d body=%s", resp.StatusCode, body)
	}
	resp, body = webDo(t, nil, http.MethodGet, ts.URL+"/librarry/api/v1/nope")
	if resp.StatusCode != http.StatusNotFound || !strings.Contains(body, `"not_found"`) {
		t.Fatalf("base unknown API status=%d body=%s", resp.StatusCode, body)
	}
	resp, body = webDo(t, nil, http.MethodGet, ts.URL+"/librarry/series/1")
	if resp.StatusCode != http.StatusOK || !strings.Contains(body, `id="app"`) {
		t.Fatalf("base fallback status=%d", resp.StatusCode)
	}
}

func TestWebUIDegradesToAPIOnlyWhenAssetsMissing(t *testing.T) {
	for name, fsys := range map[string]fs.FS{
		"empty":       fstest.MapFS{},
		"no-index":    fstest.MapFS{"assets/index-x.js": &fstest.MapFile{Data: []byte("x")}},
		"nil-fs":      nil,
	} {
		t.Run(name, func(t *testing.T) {
			e := newTestEnv(t)
			e.Server.WebFS = fsys
			ts := webTestServer(t, e)

			resp, body := webDo(t, nil, http.MethodGet, ts.URL+"/")
			if resp.StatusCode != http.StatusOK || !strings.Contains(body, `"service":"librarry"`) {
				t.Fatalf("degraded GET / status=%d body=%s", resp.StatusCode, body)
			}
			if ct := resp.Header.Get("Content-Type"); !strings.Contains(ct, "application/json") {
				t.Fatalf("degraded GET / content-type=%q", ct)
			}
			resp, body = webDo(t, nil, http.MethodGet, ts.URL+"/series/1")
			if resp.StatusCode != http.StatusNotFound || !strings.Contains(body, `"not_found"`) {
				t.Fatalf("degraded GET /series/1 status=%d body=%s", resp.StatusCode, body)
			}
			resp, body = webDo(t, nil, http.MethodGet, ts.URL+"/api/v1/system/health")
			if resp.StatusCode != http.StatusOK || !strings.Contains(body, `"status"`) {
				t.Fatalf("degraded API status=%d body=%s", resp.StatusCode, body)
			}
		})
	}
}
