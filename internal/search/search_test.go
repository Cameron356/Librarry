package search

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Cameron356/librarry/internal/config"
	"github.com/Cameron356/librarry/internal/indexers"
	"github.com/Cameron356/librarry/internal/queue"
	"github.com/Cameron356/librarry/internal/store"
)

func baseRelease() indexers.Release {
	return indexers.Release{
		ID: "libgen:aaaa", Indexer: "libgen", IndexerID: 1, Kind: "libgen",
		GUID: "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa", MD5: "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa",
		Title: "Levon Cade Run", Author: "Chuck Dixon", Format: "epub", Language: "en",
		Protocol: "http", Year: 2019,
	}
}

func baseWant() Want {
	return Want{Title: "Levon Cade Run", Author: "Chuck Dixon", PreferredFormat: "epub"}
}

func TestScoreBonusesAndGates(t *testing.T) {
	allowed := []string{"epub", "pdf", "mobi", "azw3", "azw"}
	want := baseWant()
	rel := baseRelease()
	score, recall, precision, ok := Score(rel, want, allowed)
	if !ok {
		t.Fatal("expected ok score")
	}
	if recall != 1 || precision != 1 {
		t.Fatalf("recall/precision=%v/%v", recall, precision)
	}
	// 1 + exact word sequence .75 + preferred format .25 = 2.0
	if score != 2.0 {
		t.Fatalf("score=%v want 2.0", score)
	}
	// Allowed non-preferred format: +0.15 -> 1.9.
	relPDF := rel
	relPDF.Format = "pdf"
	relPDF.Title = "Levon Cade Run "
	score, _, _, ok = Score(relPDF, want, allowed)
	if !ok || score != 1.9 {
		t.Fatalf("pdf score=%v ok=%v", score, ok)
	}
	// Year bonus within 1, seeders >= 5.
	relYear := rel
	relYear.Year = 2020
	n := 5
	relYear.Seeders = &n
	score, _, _, ok = Score(relYear, Want{Title: want.Title, Author: want.Author, PreferredFormat: "epub", Year: 2019}, allowed)
	if !ok || score != 2.15 {
		t.Fatalf("year/seeders score=%v ok=%v", score, ok)
	}
	relYear.Year = 2021
	n = 4
	score, _, _, ok = Score(relYear, Want{Title: want.Title, Author: want.Author, PreferredFormat: "epub", Year: 2019}, allowed)
	if !ok || score != 2.0 {
		t.Fatalf("no year/seeders score=%v", score)
	}
	// Surname must appear when candidate author is non-empty.
	relBadAuthor := rel
	relBadAuthor.Author = "Someone Else"
	if _, _, _, ok := Score(relBadAuthor, want, allowed); ok {
		t.Fatal("surname mismatch with non-empty author must reject")
	}
	// Empty candidate author: -0.5 penalty but can pass.
	relEmptyAuthor := rel
	relEmptyAuthor.Author = ""
	score, _, _, ok = Score(relEmptyAuthor, want, allowed)
	if !ok || score != 1.5 {
		t.Fatalf("empty author score=%v ok=%v", score, ok)
	}
	// Prefix bonus: non-numeric non-2 next token vs numeric/2.
	w := Want{Title: "Run"}
	r2 := indexers.Release{Title: "Run Two"}
	score, _, _, ok = Score(r2, w, allowed)
	if !ok || score < 1.16 || score > 1.17 {
		t.Fatalf("prefix bonus score=%v ok=%v", score, ok)
	}
	for _, title := range []string{"Run 7", "Run 2"} {
		r := indexers.Release{Title: title}
		s, _, _, ok := Score(r, w, allowed)
		if !ok || s != 1.0 {
			t.Fatalf("%q score=%v ok=%v want 1.0", title, s, ok)
		}
	}
	// Low overlap rejects.
	if _, _, _, ok := Score(indexers.Release{Title: "Zebra", Format: "epub"}, w, allowed); ok {
		t.Fatal("unrelated title must reject (f1 < 0.1)")
	}
}

func TestDecideOrderOfAllReasons(t *testing.T) {
	rel := indexers.Release{
		Title: "Levon Cade Run Omnibus", Author: "Chuck Dixon",
		Format: "pdf", Language: "fr", MD5: "HASH1",
	}
	owned := []map[string]bool{queue.Tokens(rel.Title)}
	ctx := DecisionContext{
		OwnedSets:       owned,
		BlocklistHashes: map[string]bool{"hash1": true},
		BlocklistTitle:  func(string) bool { return true },
		AllowedFormats:  []string{"epub"},
		RecallGate:      0.75,
		MinScore:        0.1,
		Automatic:       true,
		PhoneGated:      true,
	}
	dec := Decide(rel, 0.05, 0.1, 0.1, ctx)
	want := []string{
		"blocklisted", "blocklisted_title", "owned", "junk", "bundle",
		"wrong_format", "non_english", "low_score", "phone_gated", "no_download_link",
	}
	if strings.Join(dec.RejectReasons, ",") != strings.Join(want, ",") {
		t.Fatalf("reasons=%v want %v", dec.RejectReasons, want)
	}
	if dec.CanGrab || !dec.Blocklisted || !dec.Owned {
		t.Fatalf("decision flags: %+v", dec)
	}
	// Interactive drops low_score.
	ctx.Automatic = false
	dec2 := Decide(rel, 0.05, 0.1, 0.1, ctx)
	for _, r := range dec2.RejectReasons {
		if r == "low_score" {
			t.Fatalf("interactive must not include low_score: %v", dec2.RejectReasons)
		}
	}
}

func TestDecideIndividualFilters(t *testing.T) {
	okCtx := DecisionContext{
		BlocklistHashes: map[string]bool{},
		AllowedFormats:  []string{"epub", "pdf", "mobi", "azw3", "azw"},
		RecallGate:      0.75, MinScore: 0.1, Automatic: true,
	}
	if dec := Decide(baseRelease(), 1.5, 0.9, 0.8, okCtx); !dec.CanGrab || len(dec.RejectReasons) != 0 {
		t.Fatalf("clean release rejected: %+v", dec)
	}
	// Hash blocklist is case-insensitive (rel.MD5 upper, map lower).
	ctx := okCtx
	ctx.BlocklistHashes = map[string]bool{"aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa": true}
	rel := baseRelease()
	rel.MD5 = strings.ToUpper(rel.MD5)
	if dec := Decide(rel, 1.5, 0.9, 0.8, ctx); !dec.Blocklisted || !contains(dec.RejectReasons, "blocklisted") {
		t.Fatalf("hash blocklist: %+v", dec)
	}
	// Title blocklist.
	ctx = okCtx
	ctx.BlocklistTitle = func(n string) bool { return n == store.TitleNorm("Levon Cade Run") }
	if dec := Decide(baseRelease(), 1.5, 0.9, 0.8, ctx); !dec.Blocklisted || !contains(dec.RejectReasons, "blocklisted_title") {
		t.Fatalf("title blocklist: %+v", dec)
	}
	// Owned: subset and superset both match.
	for _, ownedTitle := range []string{"Levon Cade", "Levon Cade Run Deluxe Edition"} {
		ctx = okCtx
		ctx.OwnedSets = []map[string]bool{queue.Tokens(ownedTitle)}
		if dec := Decide(baseRelease(), 1.5, 0.9, 0.8, ctx); !dec.Owned || !contains(dec.RejectReasons, "owned") {
			t.Fatalf("owned %q not detected: %+v", ownedTitle, dec)
		}
	}
	// Non-owned.
	ctx = okCtx
	ctx.OwnedSets = []map[string]bool{queue.Tokens("Zebra Thing")}
	if dec := Decide(baseRelease(), 1.5, 0.9, 0.8, ctx); dec.Owned {
		t.Fatalf("false owned: %+v", dec)
	}
	// Junk only (study guide).
	relJunk := baseRelease()
	relJunk.Title = "Levon Cade Run Study Guide"
	if dec := Decide(relJunk, 1.5, 0.9, 0.8, okCtx); !contains(dec.RejectReasons, "junk") {
		t.Fatalf("junk not detected: %+v", dec)
	}
	// Bundle.
	relBundle := baseRelease()
	relBundle.Title = "Levon Cade Run Box Set"
	if dec := Decide(relBundle, 1.5, 0.9, 0.8, okCtx); !contains(dec.RejectReasons, "bundle") {
		t.Fatalf("bundle not detected: %+v", dec.RejectReasons)
	}
	// Wrong format.
	relFmt := baseRelease()
	relFmt.Format = "txt"
	if dec := Decide(relFmt, 1.5, 0.9, 0.8, okCtx); !contains(dec.RejectReasons, "wrong_format") {
		t.Fatalf("wrong_format: %+v", dec.RejectReasons)
	}
	// Non-English (lang empty is allowed).
	relLang := baseRelease()
	relLang.Language = "French"
	if dec := Decide(relLang, 1.5, 0.9, 0.8, okCtx); !contains(dec.RejectReasons, "non_english") {
		t.Fatalf("non_english: %+v", dec.RejectReasons)
	}
	relLang.Language = ""
	if dec := Decide(relLang, 1.5, 0.9, 0.8, okCtx); contains(dec.RejectReasons, "non_english") {
		t.Fatalf("empty lang rejected: %+v", dec.RejectReasons)
	}
	// Low score automatic only.
	ctxLow := okCtx
	if dec := Decide(baseRelease(), 0.05, 0.9, 0.8, ctxLow); !contains(dec.RejectReasons, "low_score") {
		t.Fatalf("low_score not detected: %+v", dec.RejectReasons)
	}
	ctxLow.Automatic = false
	if dec := Decide(baseRelease(), 0.05, 0.1, 0.8, ctxLow); contains(dec.RejectReasons, "low_score") {
		t.Fatalf("low_score in interactive: %+v", dec.RejectReasons)
	}
	// phone_gated.
	ctxPhone := okCtx
	ctxPhone.PhoneGated = true
	if dec := Decide(baseRelease(), 1.5, 0.9, 0.8, ctxPhone); !contains(dec.RejectReasons, "phone_gated") {
		t.Fatalf("phone_gated: %+v", dec.RejectReasons)
	}
	// no_download_link: need no magnet, infohash, guid.
	relNoLink := baseRelease()
	relNoLink.GUID = ""
	relNoLink.MD5 = ""
	relNoLink.InfoHash = ""
	relNoLink.MagnetURL = ""
	ctxNoHash := okCtx
	ctxNoHash.BlocklistHashes = map[string]bool{}
	if dec := Decide(relNoLink, 1.5, 0.9, 0.8, ctxNoHash); !contains(dec.RejectReasons, "no_download_link") {
		t.Fatalf("no_download_link: %+v", dec.RejectReasons)
	}
}

func contains(list []string, s string) bool {
	for _, x := range list {
		if x == s {
			return true
		}
	}
	return false
}

func TestCollapseVolumesJaccard(t *testing.T) {
	mk := func(title, guid string, score float64) Hit {
		return Hit{Release: indexers.Release{Title: title, GUID: guid}, Score: score}
	}
	hits := []Hit{
		mk("Levon Cade Run", "a", 2.0),
		mk("Levon Cade Chase", "b", 1.9), // Jaccard 2/4 = 0.5 -> collapses
		mk("Standoff", "c", 1.8),         // distinct
	}
	out := collapseVolumes(hits)
	if len(out) != 2 {
		t.Fatalf("collapsed=%d (%+v)", len(out), out)
	}
	if out[0].Release.GUID != "a" || out[1].Release.GUID != "c" {
		t.Fatalf("kept=%v", out)
	}
}

func engineTestDB(t *testing.T) (*store.DB, *config.Settings) {
	t.Helper()
	home := t.TempDir()
	cfg := &config.Settings{Home: home, DatabasePath: filepath.Join(home, "librarry.db"),
		LibgenBase: "http://127.0.0.1:1", LibgenFallback: "http://127.0.0.1:1"}
	config.SetActive(cfg)
	db, err := store.Open(context.Background(), cfg.DatabasePath)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	// Disable seeded libgen row for isolation.
	rows, _ := db.ListIndexers(context.Background())
	for _, r := range rows {
		if r.Kind == "libgen" {
			r.Enabled = false
			_ = db.UpdateIndexer(context.Background(), &r)
		}
	}
	return db, cfg
}

const testCapsXML = `<caps><server title="T" version="1"/><limits max="100" default="50"/>` +
	`<searching><search available="yes" supported="yes"/></searching>` +
	`<categories><category id="7000" name="Books"/></categories></caps>`

func torznabMockServer(t *testing.T, rss string) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("t") == "caps" {
			_, _ = w.Write([]byte(testCapsXML))
			return
		}
		_, _ = w.Write([]byte(rss))
	}))
	t.Cleanup(srv.Close)
	return srv
}

func rssFor(items ...string) string {
	return `<?xml version="1.0"?><rss version="2.0" xmlns:torznab="http://torznab.com/schemas/2015/feed"><channel>` +
		strings.Join(items, "") + `</channel></rss>`
}

func rssItem(title, guid, infohash, md5 string) string {
	return fmt.Sprintf(`<item><title>%s</title><guid>%s</guid><link>http://x/%s</link>`+
		`<torznab:attr name="infohash" value="%s"/><torznab:attr name="size" value="1000"/>`+
		`<torznab:attr name="format" value="epub"/>`+
		`<torznab:attr name="year" value="2019"/><torznab:attr name="author" value="Chuck Dixon"/></item>`,
		title, guid, guid, infohash)
}

func addTorznabIndexer(t *testing.T, db *store.DB, name, kind, url string, priority int) *store.Indexer {
	t.Helper()
	x := &store.Indexer{Name: name, Kind: kind, URL: url, APIKey: "KEY", APIPath: "/api",
		Categories: "[7000]", Priority: priority, Enabled: true,
		EnableAutomaticSearch: true, EnableInteractiveSearch: true, Extra: "{}"}
	if err := db.CreateIndexer(context.Background(), x); err != nil {
		t.Fatal(err)
	}
	return x
}

func TestEngineCrossIndexerDedupeAndLimit(t *testing.T) {
	db, cfg := engineTestDB(t)
	// Two indexers return the same release (same infohash) under different guids.
	rssA := rssFor(rssItem("Levon Cade Run", "guid-a", "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa", ""))
	rssB := rssFor(rssItem("Levon Cade Run", "guid-b", "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa", ""))
	srvA := torznabMockServer(t, rssA)
	srvB := torznabMockServer(t, rssB)
	addTorznabIndexer(t, db, "slow", "torznab", srvB.URL+"/2/api", 30)
	addTorznabIndexer(t, db, "fast", "torznab", srvA.URL+"/1/api", 5)

	eng := NewEngine(db, cfg)
	res, err := eng.Search(context.Background(), Request{
		Query: "Levon Cade Run", Author: "Chuck Dixon", Mode: ModeInteractive, Limit: 10,
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Releases) != 1 {
		t.Fatalf("dedupe failed: %+v", res.Releases)
	}
	h := res.Releases[0]
	if h.Release.Indexer != "fast" {
		t.Fatalf("priority winner=%s want fast", h.Release.Indexer)
	}
	if len(h.AlsoOn) != 1 || h.AlsoOn[0] != "slow" {
		t.Fatalf("also_on=%v", h.AlsoOn)
	}
	if len(res.SourcesUsed) != 2 {
		t.Fatalf("sources_used=%v", res.SourcesUsed)
	}

	// Limit trim with distinct releases.
	rssTwo := rssFor(
		rssItem("Levon Cade Run", "g1", "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb", ""),
		rssItem("Levon Cade Standoff", "g2", "cccccccccccccccccccccccccccccccccccccccc", ""),
	)
	srvC := torznabMockServer(t, rssTwo)
	// Replace fast indexer URL.
	fast, _ := db.IndexerByName(context.Background(), "fast")
	fast.URL = srvC.URL + "/1/api"
	_ = db.UpdateIndexer(context.Background(), fast)
	// Remove slow.
	slow, _ := db.IndexerByName(context.Background(), "slow")
	_ = db.DeleteIndexer(context.Background(), slow.ID)
	// Reset caps cache for fast/failure? new URL same id+updated_at changed by UpdateIndexer.
	// Force distinct volume titles to survive collapse only in interactive.
	res2, err := eng.Search(context.Background(), Request{
		Query: "Levon Cade", Author: "Chuck Dixon", Mode: ModeInteractive, Limit: 1,
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(res2.Releases) != 1 {
		t.Fatalf("limit trim len=%d", len(res2.Releases))
	}
}

func TestEngineBlocklistAndAutomaticFilters(t *testing.T) {
	db, cfg := engineTestDB(t)
	rss := rssFor(
		rssItem("Levon Cade Run", "good-guid", "1111111111111111111111111111111111111111", "11111111111111111111111111111111"),
		rssItem("Levon Cade Blocked", "22222222222222222222222222222222", "2222222222222222222222222222222222222222", "22222222222222222222222222222222"),
		rssItem("Levon Cade Run Omnibus", "junk-guid", "3333333333333333333333333333333333333333", "33333333333333333333333333333333"),
	)
	srv := torznabMockServer(t, rss)
	addTorznabIndexer(t, db, "idx", "torznab", srv.URL+"/1/api", 10)
	ctx := context.Background()
	if err := db.BlocklistAdd(ctx, nil, nil, "Levon Cade Blocked", "22222222222222222222222222222222", "idx", "manual", ""); err != nil {
		t.Fatal(err)
	}
	eng := NewEngine(db, cfg)
	// Interactive returns all decisions; blocklisted marked canGrab=false.
	inter, err := eng.Search(ctx, Request{Query: "Levon Cade", Author: "Chuck Dixon", Mode: ModeInteractive, Limit: 25})
	if err != nil {
		t.Fatal(err)
	}
	if len(inter.Releases) != 3 {
		t.Fatalf("interactive results=%d (%+v)", len(inter.Releases), inter.Releases)
	}
	blockedFound := false
	for _, h := range inter.Releases {
		if h.Release.Title == "Levon Cade Blocked" {
			blockedFound = true
			if !h.Decision.Blocklisted || h.Decision.CanGrab || !contains(h.Decision.RejectReasons, "blocklisted") {
				t.Fatalf("blocked decision=%+v", h.Decision)
			}
		}
		if h.Release.Title == "Levon Cade Run Omnibus" && h.Decision.CanGrab {
			t.Fatalf("junk release should not be canGrab: %+v", h.Decision)
		}
	}
	if !blockedFound {
		t.Fatal("blocked release missing from interactive results")
	}
	// Automatic keeps only grab-eligible (good release).
	auto, err := eng.Search(ctx, Request{Query: "Levon Cade", Author: "Chuck Dixon", Mode: ModeAutomatic})
	if err != nil {
		t.Fatal(err)
	}
	if len(auto.Releases) != 1 || auto.Releases[0].Release.Title != "Levon Cade Run" {
		t.Fatalf("automatic results=%+v", auto.Releases)
	}
	if auto.Blocklisted < 1 {
		t.Fatalf("blocklisted counter=%d", auto.Blocklisted)
	}
}
