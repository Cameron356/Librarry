package api

import (
	"context"
	"encoding/json"
	"encoding/xml"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Cameron356/librarry/internal/store"
)

func readarrIndexerPayload(name, baseURL, apiKey string, cats []int) map[string]any {
	return map[string]any{
		"id":                      0,
		"name":                    name,
		"implementation":          "Torznab",
		"implementationName":      "Torznab",
		"configContract":          "TorznabSettings",
		"enableRss":               true,
		"enableAutomaticSearch":   true,
		"enableInteractiveSearch": true,
		"priority":                25,
		"tags":                    []int{},
		"protocol":                "torrent",
		"fields": []map[string]any{
			{"name": "baseUrl", "value": baseURL},
			{"name": "apiPath", "value": "/api"},
			{"name": "apiKey", "value": apiKey},
			{"name": "categories", "value": cats},
			{"name": "minimumSeeders", "value": 2},
			{"name": "seedCriteria.seedRatio", "value": nil},
			{"name": "seedCriteria.seedTime", "value": 0},
			{"name": "seedCriteria.discographySeedTime", "value": 0},
			{"name": "rejectBlocklistedTorrentHashesWhileGrabbing", "value": false},
		},
	}
}

func fieldValue(ri map[string]any, name string) any {
	fields, _ := ri["fields"].([]any)
	for _, f := range fields {
		fm, ok := f.(map[string]any)
		if !ok {
			continue
		}
		if s, _ := fm["name"].(string); strings.EqualFold(s, name) {
			return fm["value"]
		}
	}
	return nil
}

func TestReadarrShimProwlarrSync(t *testing.T) {
	e := newTestEnv(t)
	ctx := context.Background()

	// Auth required: x-api-key is Prowlarr's convention.
	resp, _ := e.do(t, "GET", "/readarr/api/v1/system/status", nil, nil)
	if resp.StatusCode != 401 {
		t.Fatalf("unauthenticated readarr status: got %d want 401", resp.StatusCode)
	}
	resp, raw := e.do(t, "GET", "/readarr/api/v1/system/status", nil, e.admin())
	if resp.StatusCode != 200 {
		t.Fatalf("readarr status: %d %s", resp.StatusCode, raw)
	}
	if st := decodeMap(t, raw); st["version"] == nil || st["version"] == "" {
		t.Fatalf("readarr status missing version: %s", raw)
	}

	// App-sync collection endpoints return JSON arrays.
	for _, p := range []string{"/rootfolder", "/qualityprofile", "/languageprofile", "/metadataprofile"} {
		for _, prefix := range []string{"/readarr/api/v1", "/api/v1"} {
			resp, raw = e.do(t, "GET", prefix+p, nil, e.admin())
			if resp.StatusCode != 200 {
				t.Fatalf("GET %s%s: %d %s", prefix, p, resp.StatusCode, raw)
			}
			var arr []map[string]any
			if err := json.Unmarshal(raw, &arr); err != nil || len(arr) == 0 {
				t.Fatalf("GET %s%s want non-empty array, got %s (err=%v)", prefix, p, raw, err)
			}
		}
	}

	// Indexer schema: both implementations with all fields Prowlarr copies.
	resp, raw = e.do(t, "GET", "/readarr/api/v1/indexer/schema", nil, e.admin())
	if resp.StatusCode != 200 {
		t.Fatalf("schema: %d %s", resp.StatusCode, raw)
	}
	var schemas []map[string]any
	if err := json.Unmarshal(raw, &schemas); err != nil {
		t.Fatalf("schema json: %v %s", err, raw)
	}
	impls := map[string]map[string]any{}
	for _, s := range schemas {
		if name, _ := s["implementation"].(string); name != "" {
			impls[name] = s
		}
	}
	required := []string{"baseUrl", "apiPath", "apiKey", "categories", "minimumSeeders",
		"seedCriteria.seedRatio", "seedCriteria.seedTime", "seedCriteria.discographySeedTime",
		"rejectBlocklistedTorrentHashesWhileGrabbing"}
	for _, impl := range []string{"Newznab", "Torznab"} {
		s, ok := impls[impl]
		if !ok {
			t.Fatalf("schema missing %s: %s", impl, raw)
		}
		for _, f := range required {
			if fieldValue(s, f) == nil {
				// value may legitimately be nil for seedCriteria.seedRatio; field must exist.
				if fieldValue(s, f) != nil {
					continue
				}
				found := false
				if fields, ok := s["fields"].([]any); ok {
					for _, x := range fields {
						if fm, ok := x.(map[string]any); ok {
							if n, _ := fm["name"].(string); n == f {
								found = true
							}
						}
					}
				}
				if !found {
					t.Fatalf("schema %s missing field %s", impl, f)
				}
			}
		}
	}

	// Stub upstream Torznab indexer (Prowlarr's per-indexer proxy shape).
	stub := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("t") == "caps" {
			_, _ = w.Write([]byte(p3CapsXML))
			return
		}
		_, _ = w.Write([]byte(p3RSS(p3Item("Chuck Dixon - Levon Cade 03 - Run [EPUB]",
			"a1b2c3d4e5f6a1b2c3d4e5f6a1b2c3d4e5f6a1b2", "a1b2c3d4e5f6a1b2c3d4e5f6a1b2c3d4e5f6a1b2"))))
	}))
	defer stub.Close()

	// Prowlarr app "Test": POST /indexer/test probes the posted baseUrl caps.
	payload := readarrIndexerPayload("Levon Indexer (Prowlarr)", stub.URL+"/1/", "prowlarr-key", []int{7000, 7020})
	resp, raw = e.do(t, "POST", "/readarr/api/v1/indexer/test", payload, e.admin())
	if resp.StatusCode != 200 {
		t.Fatalf("readarr indexer test: %d %s", resp.StatusCode, raw)
	}
	// Remaining 404 route: a bad URL fails validation with 400.
	bad := readarrIndexerPayload("Bad", "http://127.0.0.1:1/1/", "k", []int{7000})
	resp, _ = e.do(t, "POST", "/readarr/api/v1/indexer/test", bad, e.admin())
	if resp.StatusCode != 400 {
		t.Fatalf("readarr indexer test bad url: got %d want 400", resp.StatusCode)
	}

	// POST /indexer: Prowlarr pushes its per-indexer proxy into Librarry.
	resp, raw = e.do(t, "POST", "/readarr/api/v1/indexer", payload, e.admin())
	if resp.StatusCode != 201 && resp.StatusCode != 200 {
		t.Fatalf("readarr create indexer: %d %s", resp.StatusCode, raw)
	}
	created := decodeMap(t, raw)
	id := int64(created["id"].(float64))
	if id <= 0 {
		t.Fatalf("created id missing: %s", raw)
	}
	if got, _ := created["implementation"].(string); got != "Torznab" {
		t.Fatalf("implementation=%v want Torznab", created["implementation"])
	}
	if got, _ := fieldValue(created, "baseUrl").(string); got != stub.URL+"/1/" {
		t.Fatalf("baseUrl echo=%q want %q", got, stub.URL+"/1/")
	}
	if got, _ := fieldValue(created, "apiKey").(string); got != readarrMaskedKey {
		t.Fatalf("apiKey should be masked, got %q", got)
	}

	// Stored as a usable Librarry torznab row (URL = baseUrl + apiPath).
	row, err := e.DB.GetIndexer(ctx, id)
	if err != nil {
		t.Fatalf("stored indexer: %v", err)
	}
	if row.Kind != "torznab" || row.URL != stub.URL+"/1/api" || row.APIKey != "prowlarr-key" {
		t.Fatalf("stored row wrong: %+v", row)
	}
	if !row.Enabled || !row.EnableAutomaticSearch || !row.EnableInteractiveSearch {
		t.Fatalf("stored row disabled: %+v", row)
	}
	if extraMap(row)["readarr"] != true {
		t.Fatalf("stored row not marked readarr: %s", row.Extra)
	}
	if pid := rowProwlarrID(row); pid != 1 {
		t.Fatalf("prowlarr_indexer_id=%d want 1", pid)
	}

	// Synced indexer is usable: Librarry search through it returns the stub hit.
	resp, raw = e.do(t, "GET", fmt.Sprintf("/api/v1/search?q=Levon+Cade&indexers=%d", id), nil, e.admin())
	if resp.StatusCode != 200 {
		t.Fatalf("search synced indexer: %d %s", resp.StatusCode, raw)
	}
	sr := decodeMap(t, raw)
	results, _ := sr["results"].([]any)
	if len(results) == 0 {
		t.Fatalf("search through synced indexer returned no results: %s", raw)
	}

	// GET /indexer list: Readarr shape on /readarr and for Prowlarr UA; native otherwise.
	resp, raw = e.do(t, "GET", "/readarr/api/v1/indexer", nil, e.admin())
	if resp.StatusCode != 200 {
		t.Fatalf("readarr list: %d %s", resp.StatusCode, raw)
	}
	var list []map[string]any
	if err := json.Unmarshal(raw, &list); err != nil {
		t.Fatalf("readarr list not a JSON array: %v %s", err, raw)
	}
	found := false
	for _, it := range list {
		if int64(it["id"].(float64)) == id {
			found = true
			if got, _ := fieldValue(it, "baseUrl").(string); got != stub.URL+"/1/" {
				t.Fatalf("list baseUrl=%q", got)
			}
		}
	}
	if !found {
		t.Fatalf("created indexer missing from readarr list: %s", raw)
	}
	hdr := map[string]string{"x-api-key": testBootstrapKey, "User-Agent": "Prowlarr/3.2.1.5871"}
	resp, raw = e.do(t, "GET", "/api/v1/indexer", nil, hdr)
	if resp.StatusCode != 200 || !strings.HasPrefix(strings.TrimSpace(string(raw)), "[") {
		t.Fatalf("Prowlarr UA on /api/v1/indexer should return array: %d %s", resp.StatusCode, raw)
	}
	// Native shape unchanged without Prowlarr UA/marker.
	resp, raw = e.do(t, "GET", "/api/v1/indexer", nil, e.admin())
	if resp.StatusCode != 200 {
		t.Fatalf("native list: %d %s", resp.StatusCode, raw)
	}
	native := decodeMap(t, raw)
	if _, ok := native["items"].([]any); !ok {
		t.Fatalf("native /api/v1/indexer shape changed: %s", raw)
	}

	// GET /indexer/{id}
	resp, raw = e.do(t, "GET", fmt.Sprintf("/readarr/api/v1/indexer/%d", id), nil, e.admin())
	if resp.StatusCode != 200 {
		t.Fatalf("readarr get: %d %s", resp.StatusCode, raw)
	}
	// PUT /indexer/{id}: update priority + categories; masked apiKey preserves key.
	updated := readarrIndexerPayload("Levon Indexer (Prowlarr)", stub.URL+"/1/", readarrMaskedKey, []int{7000})
	updated["priority"] = 12
	resp, raw = e.do(t, "PUT", fmt.Sprintf("/readarr/api/v1/indexer/%d", id), updated, e.admin())
	if resp.StatusCode != 200 {
		t.Fatalf("readarr update: %d %s", resp.StatusCode, raw)
	}
	row, _ = e.DB.GetIndexer(ctx, id)
	if row == nil || row.Priority != 12 || row.APIKey != "prowlarr-key" || !strings.Contains(row.Categories, "7000") {
		t.Fatalf("updated row wrong: %+v", row)
	}
	// DELETE /indexer/{id}
	resp, _ = e.do(t, "DELETE", fmt.Sprintf("/readarr/api/v1/indexer/%d", id), nil, e.admin())
	if resp.StatusCode != 204 {
		t.Fatalf("readarr delete: got %d want 204", resp.StatusCode)
	}
	resp, _ = e.do(t, "GET", fmt.Sprintf("/readarr/api/v1/indexer/%d", id), nil, e.admin())
	if resp.StatusCode != 404 {
		t.Fatalf("readarr get after delete: got %d want 404", resp.StatusCode)
	}
	// Dual dispatch on POST /api/v1/indexer for Prowlarr UA too.
	resp, raw = e.do(t, "POST", "/api/v1/indexer", payload, hdr)
	if resp.StatusCode != 201 && resp.StatusCode != 200 {
		t.Fatalf("prowlarr UA create on /api/v1/indexer: %d %s", resp.StatusCode, raw)
	}
}

func rowProwlarrID(row *store.Indexer) int64 {
	ex := extraMap(row)
	v, ok := ex["prowlarr_indexer_id"]
	if !ok {
		return 0
	}
	switch n := v.(type) {
	case float64:
		return int64(n)
	case json.Number:
		i, _ := n.Int64()
		return i
	}
	return 0
}

// ---- Torznab provider tests ----

type txCaps struct {
	XMLName  xml.Name `xml:"caps"`
	Server   struct {
		Title   string `xml:"title,attr"`
		Version string `xml:"version,attr"`
	} `xml:"server"`
	Limits struct {
		Max     int `xml:"max,attr"`
		Default int `xml:"default,attr"`
	} `xml:"limits"`
	Searching struct {
		Search struct {
			Available string `xml:"available,attr"`
			Supported string `xml:"supported,attr"`
		} `xml:"search"`
		BookSearch struct {
			Available string `xml:"available,attr"`
			Supported string `xml:"supported,attr"`
		} `xml:"booksearch"`
	} `xml:"searching"`
	Categories struct {
		Category []struct {
			ID   int `xml:"id,attr"`
			Name string `xml:"name,attr"`
		} `xml:"category"`
	} `xml:"categories"`
}

type txAttr struct {
	Name  string `xml:"name,attr"`
	Value string `xml:"value,attr"`
}

type txRSS struct {
	XMLName xml.Name `xml:"rss"`
	Channel struct {
		Title string `xml:"title"`
		Items []struct {
			Title    string   `xml:"title"`
			GUID     string   `xml:"guid"`
			Link     string   `xml:"link"`
			Attrs    []txAttr `xml:",any"`
			Encloser struct {
				URL  string `xml:"url,attr"`
				Type string `xml:"type,attr"`
			} `xml:"enclosure"`
		} `xml:"item"`
	} `xml:"channel"`
}

func TestTorznabProviderCapsAndSearch(t *testing.T) {
	e := newTestEnv(t)
	ctx := context.Background()

	// Disable the seeded libgen indexer so only the stub is queried.
	if row, err := e.DB.IndexerByName(ctx, "libgen"); err == nil && row != nil {
		row.Enabled = false
		if err := e.DB.UpdateIndexer(ctx, row); err != nil {
			t.Fatal(err)
		}
	}
	stub := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("t") == "caps" {
			_, _ = w.Write([]byte(p3CapsXML))
			return
		}
		_, _ = w.Write([]byte(p3RSS(p3Item("Chuck Dixon - Levon Cade 03 - Run [EPUB]",
			"a1b2c3d4e5f6a1b2c3d4e5f6a1b2c3d4e5f6a1b2", "a1b2c3d4e5f6a1b2c3d4e5f6a1b2c3d4e5f6a1b2"))))
	}))
	defer stub.Close()
	row := &store.Indexer{
		Name: "stub-idx", Kind: "torznab", URL: stub.URL + "/api", APIPath: "/api",
		APIKey: "stubkey", Categories: "[7000,7020]", Priority: 10,
		Enabled: true, EnableAutomaticSearch: true, EnableInteractiveSearch: true, Extra: "{}",
	}
	if err := e.DB.CreateIndexer(ctx, row); err != nil {
		t.Fatal(err)
	}

	// Caps requires an API key.
	resp, _ := e.do(t, "GET", "/torznab/api?t=caps", nil, nil)
	if resp.StatusCode != 401 {
		t.Fatalf("torznab caps without key: got %d want 401", resp.StatusCode)
	}
	resp, _ = e.do(t, "GET", "/torznab/api?t=caps&apikey=wrong", nil, nil)
	if resp.StatusCode != 401 {
		t.Fatalf("torznab caps bad key: got %d want 401", resp.StatusCode)
	}
	resp, raw := e.do(t, "GET", "/torznab/api?t=caps&apikey="+testBootstrapKey, nil, nil)
	if resp.StatusCode != 200 {
		t.Fatalf("torznab caps: %d %s", resp.StatusCode, raw)
	}
	var caps txCaps
	if err := xml.Unmarshal(raw, &caps); err != nil {
		t.Fatalf("caps xml: %v\n%s", err, raw)
	}
	if caps.Server.Title != "Librarry" || caps.Server.Version == "" {
		t.Fatalf("caps server: %+v", caps.Server)
	}
	if caps.Searching.Search.Supported != "yes" || caps.Searching.BookSearch.Supported != "yes" {
		t.Fatalf("caps searching: %+v", caps.Searching)
	}
	if caps.Limits.Max <= 0 || caps.Limits.Default <= 0 {
		t.Fatalf("caps limits: %+v", caps.Limits)
	}
	hasBookCat := false
	for _, c := range caps.Categories.Category {
		if c.ID == 7000 {
			hasBookCat = true
		}
	}
	if !hasBookCat {
		t.Fatalf("caps missing Books category: %s", raw)
	}
	// Header auth also works.
	hdr := map[string]string{"X-Api-Key": testBootstrapKey}
	resp, _ = e.do(t, "GET", "/torznab/api?t=caps", nil, hdr)
	if resp.StatusCode != 200 {
		t.Fatalf("torznab caps header auth: got %d", resp.StatusCode)
	}

	// t=search returns RSS with the upstream hit mapped to a Torznab item.
	resp, raw = e.do(t, "GET", "/torznab/api?t=search&q=Levon+Cade&apikey="+testBootstrapKey, nil, nil)
	if resp.StatusCode != 200 {
		t.Fatalf("torznab search: %d %s", resp.StatusCode, raw)
	}
	var rss txRSS
	if err := xml.Unmarshal(raw, &rss); err != nil {
		t.Fatalf("search rss xml: %v\n%s", err, raw)
	}
	if len(rss.Channel.Items) == 0 {
		t.Fatalf("torznab search returned no items: %s", raw)
	}
	it := rss.Channel.Items[0]
	if !strings.Contains(it.Title, "Levon Cade") {
		t.Fatalf("item title: %q", it.Title)
	}
	if it.GUID == "" || it.Link == "" {
		t.Fatalf("item missing guid/link: %+v", it)
	}
	attrs := map[string]string{}
	for _, a := range it.Attrs {
		if a.Name != "" {
			attrs[a.Name] = a.Value
		}
	}
	if attrs["format"] != "epub" && attrs["format"] != "EPUB" {
		t.Fatalf("item missing format attr: %+v raw=%s", attrs, raw)
	}
	if attrs["author"] == "" || attrs["category"] == "" {
		t.Fatalf("item missing author/category attr: %+v", attrs)
	}

	// t=booksearch with title + author.
	resp, raw = e.do(t, "GET", "/torznab/api?t=booksearch&title=Levon+Cade&author=Chuck+Dixon&apikey="+testBootstrapKey, nil, nil)
	if resp.StatusCode != 200 {
		t.Fatalf("torznab booksearch: %d %s", resp.StatusCode, raw)
	}
	var rss2 txRSS
	if err := xml.Unmarshal(raw, &rss2); err != nil {
		t.Fatalf("booksearch rss xml: %v\n%s", err, raw)
	}
	if len(rss2.Channel.Items) == 0 {
		t.Fatalf("torznab booksearch returned no items: %s", raw)
	}

	// Missing/unsupported t errors.
	resp, _ = e.do(t, "GET", "/torznab/api?apikey="+testBootstrapKey, nil, nil)
	if resp.StatusCode != 400 {
		t.Fatalf("missing t: got %d want 400", resp.StatusCode)
	}
	resp, _ = e.do(t, "GET", "/torznab/api?t=movie&q=x&apikey="+testBootstrapKey, nil, nil)
	if resp.StatusCode != 400 {
		t.Fatalf("unsupported t: got %d want 400", resp.StatusCode)
	}
}
