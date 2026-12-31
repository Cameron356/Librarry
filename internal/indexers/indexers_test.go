package indexers

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Cameron356/librarry/internal/config"
	"github.com/Cameron356/librarry/internal/sources/libgen"
	"github.com/Cameron356/librarry/internal/store"
)

func TestParseBookTitle(t *testing.T) {
	cases := []struct {
		in   string
		want ParsedTitle
	}{
		{
			"Chuck Dixon - Run (Levon Cade #3) [EPUB] (2019)",
			ParsedTitle{Author: "Chuck Dixon", Title: "Run", Series: "Levon Cade", Num: "3", Format: "epub", Year: 2019},
		},
		{
			"Chuck Dixon - Run [EPUB]",
			ParsedTitle{Author: "Chuck Dixon", Title: "Run", Format: "epub"},
		},
		{
			"Levon Cade Run",
			ParsedTitle{Title: "Levon Cade Run"},
		},
		{
			"Author Name - Title (Series Book 2) (PDF) (2020)",
			ParsedTitle{Author: "Author Name", Title: "Title", Series: "Series", Num: "2", Format: "pdf", Year: 2020},
		},
		{
			"Some Book (#7) [MOBI]",
			ParsedTitle{Title: "Some Book", Num: "7", Format: "mobi"},
		},
		{
			"File Name.epub",
			ParsedTitle{Title: "File Name", Format: "epub"},
		},
		{"", ParsedTitle{}},
	}
	for _, tc := range cases {
		got := ParseBookTitle(tc.in)
		if got != tc.want {
			t.Errorf("ParseBookTitle(%q) = %+v, want %+v", tc.in, got, tc.want)
		}
	}
}

func testDB(t *testing.T, cfg *config.Settings) *store.DB {
	t.Helper()
	home := t.TempDir()
	if cfg == nil {
		cfg = &config.Settings{}
	}
	cfg.Home = home
	cfg.DatabasePath = filepath.Join(home, "librarry.db")
	if cfg.LibgenBase == "" {
		cfg.LibgenBase = "https://libgen.gl"
	}
	if cfg.LibgenFallback == "" {
		cfg.LibgenFallback = "https://libgen.bz"
	}
	config.SetActive(cfg)
	db, err := store.Open(context.Background(), cfg.DatabasePath)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	return db
}

const libgenHTML = `<html><table><tr>
<td><a href="edition.php?id=1">Levon Cade Run</a></td><td>Chuck Dixon</td><td>x</td><td>2010</td><td>English</td><td>x</td><td>1 Mb</td><td>EPUB</td><td><a href="ads.php?md5=%s">ads</a></td>
</tr></table></html>`

const libgenMD5 = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"

func TestLibgenAdapterParity(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.Contains(r.URL.RawQuery, "req=") {
			fmt.Fprintf(w, libgenHTML, libgenMD5)
			return
		}
		_, _ = w.Write([]byte("<html>libgen</html>"))
	}))
	defer srv.Close()
	cfg := &config.Settings{LibgenBase: srv.URL, LibgenFallback: srv.URL}
	db := testDB(t, cfg)
	_ = db
	row := &store.Indexer{ID: 1, Name: "libgen", Kind: "libgen", Extra: fmt.Sprintf(`{"base_url":%q}`, srv.URL), Priority: 10, Enabled: true}
	ix, err := Build(row, cfg)
	if err != nil {
		t.Fatal(err)
	}
	if ix.Kind() != "libgen" || ix.Name() != "libgen" || IDOf(ix) != 1 {
		t.Fatalf("identity: %s %s %d", ix.Kind(), ix.Name(), IDOf(ix))
	}
	caps, err := ix.Capabilities(context.Background())
	if err != nil || !caps.Search || !caps.BookSearch || caps.Protocol != "http" || len(caps.Categories) == 0 || caps.MaxLimit != 100 {
		t.Fatalf("caps=%+v err=%v", caps, err)
	}
	// Parity with libgen.SearchWithBase.
	rows, err := libgen.SearchWithBase(libgen.Opener(), srv.URL, "Levon Cade Run", 20)
	if err != nil || len(rows) != 1 {
		t.Fatalf("oracle rows=%v err=%v", rows, err)
	}
	rels, err := ix.Search(context.Background(), Query{Query: "Levon Cade Run"})
	if err != nil || len(rels) != 1 {
		t.Fatalf("adapter rels=%v err=%v", rels, err)
	}
	r := rels[0]
	if r.ID != "libgen:"+libgenMD5 || r.GUID != libgenMD5 || r.MD5 != libgenMD5 {
		t.Fatalf("ids: %+v", r)
	}
	if r.Title != "Levon Cade Run" || r.Author != "Chuck Dixon" || r.Format != "epub" || r.Language != "English" || r.Year != 2010 {
		t.Fatalf("fields: %+v", r)
	}
	if r.SizeBytes != 1<<20 || r.Protocol != "http" || r.InfoURL != srv.URL+"/ads.php?md5="+libgenMD5 {
		t.Fatalf("size/url: %+v", r)
	}
	if len(r.Categories) != 1 || r.Categories[0] != 7020 || r.Kind != "libgen" || r.IndexerID != 1 {
		t.Fatalf("cats/kind: %+v", r)
	}
	// All queries failing returns last error.
	badRow := &store.Indexer{ID: 2, Name: "libgen", Kind: "libgen", Extra: `{"base_url":"http://127.0.0.1:1"}`, Enabled: true}
	bad, _ := Build(badRow, cfg)
	if _, err := bad.Search(context.Background(), Query{Query: "x"}); err == nil {
		t.Fatal("expected error from dead libgen")
	}
	// Test details.
	res := ix.Test(context.Background())
	if !res.OK || res.Message != "HTTP 200" || res.Details["status"] != 200 || res.Details["base_url"] != srv.URL {
		t.Fatalf("test=%+v", res)
	}
	// Test fallback probing.
	fb := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(200)
	}))
	defer fb.Close()
	fbRow := &store.Indexer{ID: 3, Name: "libgen", Kind: "libgen",
		Extra: fmt.Sprintf(`{"base_url":"http://127.0.0.1:1","fallback_url":%q}`, fb.URL), Enabled: true}
	fbIx, _ := Build(fbRow, cfg)
	fres := fbIx.Test(context.Background())
	if !fres.OK || fres.Details["fallback_status"] != 200 {
		t.Fatalf("fallback test=%+v", fres)
	}
}

func writeADB(t *testing.T, script string) string {
	t.Helper()
	dir := t.TempDir()
	p := filepath.Join(dir, "adb")
	if err := os.WriteFile(p, []byte("#!/bin/sh\n"+script+"\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestZlibGateMatrix(t *testing.T) {
	db := testDB(t, &config.Settings{ZlibEnabled: false})
	ctx := context.Background()
	okADB := writeADB(t, `echo device`)
	offADB := writeADB(t, `echo offline`)
	errADB := writeADB(t, `exit 1`)
	mk := func(adb string, cfg *config.Settings, extra string) Indexer {
		row := &store.Indexer{ID: 77, Name: "zl", Kind: "zlib_phone", Enabled: true}
		if extra != "" {
			row.Extra = extra
		} else if adb != "" {
			row.Extra = fmt.Sprintf(`{"adb":%q}`, adb)
		} else {
			row.Extra = "{}"
		}
		ix, err := BuildWithDB(row, cfg, db)
		if err != nil {
			t.Fatal(err)
		}
		return ix
	}
	// Disabled config, no force.
	ix := mk(okADB, &config.Settings{ZlibEnabled: false}, "")
	res := ix.Test(ctx)
	if res.OK || !strings.Contains(res.Message, "disabled") || res.Details["zlib_enabled"] != false {
		t.Fatalf("disabled res=%+v", res)
	}
	caps, _ := ix.Capabilities(ctx)
	if caps.Search {
		t.Fatal("zlib Capabilities.Search must be false in phase 3")
	}
	// Force enabled with working adb.
	fcfg := &config.Settings{ZlibEnabled: false}
	fix := mk("", fcfg, fmt.Sprintf(`{"adb":%q,"force_enabled":true,"serial":"ABC123"}`, okADB))
	fres := fix.Test(ctx)
	if !fres.OK || fres.Message != "device online" {
		t.Fatalf("working adb res=%+v", fres)
	}
	if fres.Details["adb_state"] != "device" || fres.Details["serial"] != "ABC123" {
		t.Fatalf("details=%+v", fres.Details)
	}
	if _, ok := fres.Details["quota_exhausted_until"]; !ok {
		t.Fatalf("missing quota detail: %+v", fres.Details)
	}
	// Config enabled path.
	cres := mk(okADB, &config.Settings{ZlibEnabled: true}, "").Test(ctx)
	if !cres.OK || cres.Details["zlib_enabled"] != true {
		t.Fatalf("config enabled res=%+v", cres)
	}
	// Missing adb.
	mres := mk("/nonexistent/adb", &config.Settings{ZlibEnabled: true}, "").Test(ctx)
	if mres.OK || mres.Message != "adb not installed" || mres.Details["adb_state"] != "not_installed" {
		t.Fatalf("missing adb res=%+v", mres)
	}
	// Offline / error adb.
	for _, p := range []string{offADB, errADB} {
		ores := mk(p, &config.Settings{ZlibEnabled: true}, "").Test(ctx)
		if ores.OK || ores.Message != "device offline" {
			t.Fatalf("offline adb %s res=%+v", p, ores)
		}
	}
	// Quota future -> gated.
	until := time.Now().UTC().Add(2 * time.Hour).Format(store.TimeFormat)
	if err := db.SetSetting(ctx, "zlib_phone.quota_exhausted_until", `"`+until+`"`); err != nil {
		t.Fatal(err)
	}
	qres := mk(okADB, &config.Settings{ZlibEnabled: true}, "").Test(ctx)
	if qres.OK || !strings.HasPrefix(qres.Message, "quota exhausted until") {
		t.Fatalf("quota res=%+v", qres)
	}
	// Quota past -> ok.
	past := time.Now().UTC().Add(-2 * time.Hour).Format(store.TimeFormat)
	_ = db.SetSetting(ctx, "zlib_phone.quota_exhausted_until", `"`+past+`"`)
	pres := mk(okADB, &config.Settings{ZlibEnabled: true}, "").Test(ctx)
	if !pres.OK {
		t.Fatalf("past quota res=%+v", pres)
	}
	// MarkZlibQuotaExceeded persists setting + test row.
	row := &store.Indexer{ID: 88, Name: "zl", Kind: "zlib_phone", Enabled: true}
	if err := db.CreateIndexer(ctx, row); err != nil {
		t.Fatal(err)
	}
	MarkZlibQuotaExceeded(ctx, db, row.ID)
	got, _ := db.GetIndexer(ctx, row.ID)
	if got.LastTestOK == nil || *got.LastTestOK || got.LastTestMessage != "daily quota reached" {
		t.Fatalf("after mark quota: %+v", got)
	}
	val, _ := db.GetSetting(ctx, "zlib_phone.quota_exhausted_until")
	if val == "" || val == `""` {
		t.Fatalf("quota setting=%q", val)
	}
}

func TestEnabledOrderAndFiltering(t *testing.T) {
	db := testDB(t, &config.Settings{})
	ctx := context.Background()
	add := func(name, kind string, prio int, enabled, auto, inter bool) *store.Indexer {
		x := &store.Indexer{Name: name, Kind: kind, URL: "http://127.0.0.1:1/1/api", Priority: prio,
			Enabled: enabled, EnableAutomaticSearch: auto, EnableInteractiveSearch: inter}
		if err := db.CreateIndexer(ctx, x); err != nil {
			t.Fatal(err)
		}
		return x
	}
	add("tor-low", "torznab", 5, true, true, true)
	add("disabled", "torznab", 1, false, true, true)
	add("newz-first", "newznab", 2, true, true, false)
	add("zlib", "zlib_phone", 3, true, true, true)

	all, err := Enabled(ctx, db, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	names := []string{}
	for _, ix := range all {
		names = append(names, ix.Name())
	}
	// libgen seeded priority 10 first, then priority order; disabled skipped.
	want := []string{"libgen", "newz-first", "zlib", "tor-low"}
	if strings.Join(names, ",") != strings.Join(want, ",") {
		t.Fatalf("order=%v want %v", names, want)
	}
	auto, _ := Enabled(ctx, db, nil, func(r *store.Indexer) bool { return r.EnableAutomaticSearch })
	if len(auto) != 4 {
		t.Fatalf("auto len=%d", len(auto))
	}
	inter, _ := Enabled(ctx, db, nil, func(r *store.Indexer) bool { return r.EnableInteractiveSearch })
	names = names[:0]
	for _, ix := range inter {
		names = append(names, ix.Name())
	}
	if strings.Join(names, ",") != "libgen,zlib,tor-low" {
		t.Fatalf("interactive order=%v", names)
	}
	// Unknown kind Build errors.
	if _, err := Build(&store.Indexer{Name: "x", Kind: "bogus"}, nil); err == nil {
		t.Fatal("expected unknown kind error")
	}
}

func TestScrubSecret(t *testing.T) {
	msg := "GET http://x?apikey=ABC123&t=search failed for ABC123"
	out := ScrubSecret(msg, "ABC123")
	if strings.Contains(out, "ABC123") || !strings.Contains(out, "apikey=••••") {
		t.Fatalf("scrubbed=%q", out)
	}
}
