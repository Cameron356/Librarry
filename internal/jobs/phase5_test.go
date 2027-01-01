package jobs

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Cameron356/librarry/internal/config"
	"github.com/Cameron356/librarry/internal/store"
)

type hcFixtureVol struct {
	Position    float64
	Title       string
	CanonicalID *int64
}

func hardcoverStub(t *testing.T, seriesName string, completed bool, vols []hcFixtureVol) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer hc_test_token" {
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = w.Write([]byte(`{"errors":[{"message":"unauthorized"}]}`))
			return
		}
		raw, _ := io.ReadAll(r.Body)
		var req struct {
			Query string `json:"query"`
		}
		_ = json.Unmarshal(raw, &req)
		w.Header().Set("Content-Type", "application/json")
		switch {
		case strings.Contains(req.Query, "search("):
			results := map[string]any{"hits": []any{map[string]any{"document": map[string]any{
				"id": 148039, "name": seriesName, "is_completed": completed, "books_count": len(vols),
			}}}}
			rb, _ := json.Marshal(results)
			_ = json.NewEncoder(w).Encode(map[string]any{"data": map[string]any{
				"search": map[string]any{"results": string(rb)},
			}})
		case strings.Contains(req.Query, "series("):
			if !strings.Contains(req.Query, "canonical_id") {
				w.WriteHeader(http.StatusBadRequest)
				_, _ = w.Write([]byte(`{"errors":[{"message":"series query must request canonical_id"}]}`))
				return
			}
			bs := make([]any, 0, len(vols))
			for i, v := range vols {
				book := map[string]any{"id": 1000 + i, "title": v.Title, "canonical_id": nil}
				if v.CanonicalID != nil {
					book["canonical_id"] = *v.CanonicalID
				}
				bs = append(bs, map[string]any{"position": v.Position, "book": book})
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"data": map[string]any{
				"series": []any{map[string]any{
					"name": seriesName, "books_count": len(vols), "primary_books_count": len(vols),
					"is_completed": completed, "book_series": bs,
				}},
			}})
		default:
			w.WriteHeader(http.StatusBadRequest)
			_, _ = w.Write([]byte(`{"errors":[{"message":"unknown query"}]}`))
		}
	}))
	t.Cleanup(srv.Close)
	return srv
}

func enableHardcover(t *testing.T, e *jobEnv, url string) {
	t.Helper()
	tokenPath := filepath.Join(e.Home, "hardcover.token")
	if err := os.WriteFile(tokenPath, []byte("hc_test_token\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	e.Cfg.HardcoverAPIURL = url
	e.Cfg.HardcoverTokenPath = tokenPath
	e.Cfg.HardcoverToken = ""
}

func TestRefreshSeriesHardcoverVolumesAndBundles(t *testing.T) {
	t.Setenv("HARDCOVER_TOKEN", "")
	t.Setenv("BOOK_ACQUIRE_HARDCOVER_TOKEN", "")
	e := newJobEnv(t)
	ctx := context.Background()
	trans := int64(1003)
	srv := hardcoverStub(t, "Levon Cade", false, []hcFixtureVol{
		{Position: 1, Title: "Trade"},
		{Position: 2, Title: "Night"},
		{Position: 2.5, Title: "Ride"},
		{Position: 3, Title: "Run"},
		{Position: 0, Title: "Complete Series"},
		{Position: 0, Title: "Volumes 1-6"},
		// Translations/editions of canonical volumes: skipped entirely.
		{Position: 8, Title: "Run (Deutsch)", CanonicalID: &trans},
		{Position: 9, Title: "Run (Français)", CanonicalID: &trans},
		{Position: 0, Title: "Levon Cade Sammelband", CanonicalID: &trans},
	})
	enableHardcover(t, e, srv.URL)
	ln := int64(2)
	s := e.mkSeries(t, "Levon Cade", "Chuck Dixon", []string{"levon", "cade"}, &ln)
	owned := &store.Book{SeriesID: &s.ID, Title: "Run", SeriesIndexRaw: "3", Author: "Chuck Dixon", Monitored: true, Status: "imported"}
	if err := e.DB.CreateBook(ctx, owned); err != nil {
		t.Fatal(err)
	}
	log := NewLogger(nil, "RefreshSeries")
	res, err := handleRefreshSeries(ctx, &store.Job{ID: 1, Name: "RefreshSeries", SeriesID: &s.ID}, &e.Deps, log)
	if err != nil {
		t.Fatal(err)
	}
	m := res.(map[string]any)
	if m["provider"] != "hardcover" || m["books_added"].(int) != 3 || m["new_volumes"].(int) != 3 || m["bundles_skipped"].(int) != 2 {
		t.Fatalf("result=%v log=%s", m, log.String())
	}
	books, _, _ := e.DB.ListBooks(ctx, store.BookFilter{SeriesID: &s.ID, Limit: 100})
	byTitle := map[string]store.Book{}
	for _, b := range books {
		byTitle[b.Title] = b
	}
	if len(books) != 4 {
		t.Fatalf("books=%d want 4 (%v)", len(books), byTitle)
	}
	if _, ok := byTitle["Complete Series"]; ok {
		t.Fatalf("bundle title should be skipped: %v", byTitle)
	}
	if _, ok := byTitle["Volumes 1-6"]; ok {
		t.Fatalf("bundle title should be skipped: %v", byTitle)
	}
	for _, title := range []string{"Run (Deutsch)", "Run (Français)", "Levon Cade Sammelband"} {
		if _, ok := byTitle[title]; ok {
			t.Fatalf("translation/edition should be skipped: %s", title)
		}
	}
	if b := byTitle["Ride"]; b.SeriesIndex == nil || *b.SeriesIndex != 2.5 || b.SeriesIndexRaw != "2.5" || b.Status != "wanted" {
		t.Fatalf("Ride volume=%+v", b)
	}
	if b := byTitle["Trade"]; b.Status != "wanted" || !b.Monitored {
		t.Fatalf("Trade volume=%+v", b)
	}
	after, _ := e.DB.GetSeries(ctx, s.ID)
	if after.HardcoverID == nil || *after.HardcoverID != 148039 {
		t.Fatalf("hardcover_id=%v", after.HardcoverID)
	}
	if after.LastNum == nil || *after.LastNum != 3 {
		t.Fatalf("last_num=%v want 3", after.LastNum)
	}
	if after.IsCompleted {
		t.Fatal("is_completed should be false")
	}
	// Idempotent second refresh: no new rows, title diff empty.
	res2, err := handleRefreshSeries(ctx, &store.Job{ID: 2, Name: "RefreshSeries", SeriesID: &s.ID}, &e.Deps, log)
	if err != nil {
		t.Fatal(err)
	}
	m2 := res2.(map[string]any)
	if m2["books_added"].(int) != 0 || m2["new_volumes"].(int) != 0 {
		t.Fatalf("second refresh=%v", m2)
	}
}

func TestRefreshSeriesHardcoverJunkFiltering(t *testing.T) {
	t.Setenv("HARDCOVER_TOKEN", "")
	t.Setenv("BOOK_ACQUIRE_HARDCOVER_TOKEN", "")
	e := newJobEnv(t)
	ctx := context.Background()
	srv := hardcoverStub(t, "Hardy Boys", false, []hcFixtureVol{
		{Position: 0, Title: "Hardy Boys"},
		{Position: 2, Title: "Hardy Boys, the wailing siren mystery"},
		{Position: 3, Title: "Hardy Boys, mystery of the whale tattoo"},
		{Position: 4, Title: "Night of the Werewolf"},
		{Position: 0, Title: "A Series of Unfortunate Events Pack"},
		{Position: 0, Title: "The Boxcar Children Mysteries 01 12"},
	})
	enableHardcover(t, e, srv.URL)
	ln := int64(3)
	s := e.mkSeries(t, "Hardy Boys", "Franklin Dixon", []string{"hardy", "boys"}, &ln)
	for _, title := range []string{"The Wailing Siren Mystery", "Mystery of the Whale Tattoo"} {
		b := &store.Book{SeriesID: &s.ID, Title: title, Author: "Franklin Dixon", Monitored: true, Status: "imported"}
		if err := e.DB.CreateBook(ctx, b); err != nil {
			t.Fatal(err)
		}
	}
	log := NewLogger(nil, "RefreshSeries")
	res, err := handleRefreshSeries(ctx, &store.Job{ID: 9, Name: "RefreshSeries", SeriesID: &s.ID}, &e.Deps, log)
	if err != nil {
		t.Fatal(err)
	}
	m := res.(map[string]any)
	if m["books_added"].(int) != 1 || m["new_volumes"].(int) != 1 {
		t.Fatalf("result=%v log=%s", m, log.String())
	}
	books, _, _ := e.DB.ListBooks(ctx, store.BookFilter{SeriesID: &s.ID, Limit: 100})
	byTitle := map[string]bool{}
	for _, b := range books {
		byTitle[b.Title] = true
	}
	if len(books) != 3 || !byTitle["Night of the Werewolf"] {
		t.Fatalf("books=%v", byTitle)
	}
	for _, junk := range []string{
		"Hardy Boys",
		"Hardy Boys, the wailing siren mystery",
		"Hardy Boys, mystery of the whale tattoo",
		"A Series of Unfortunate Events Pack",
		"The Boxcar Children Mysteries 01 12",
	} {
		if byTitle[junk] {
			t.Fatalf("junk volume was created: %s", junk)
		}
	}
}

func TestRefreshSeriesHardcoverNumberedInstallmentsOnly(t *testing.T) {
	t.Setenv("HARDCOVER_TOKEN", "")
	t.Setenv("BOOK_ACQUIRE_HARDCOVER_TOKEN", "")
	e := newJobEnv(t)
	ctx := context.Background()
	srv := hardcoverStub(t, "A Series of Unfortunate Events", false, []hcFixtureVol{
		// Box-set/omnibus artifact sharing an owned slot (book 1 is owned).
		{Position: 1, Title: "The Horrendous Heap"},
		// Real novella at a fractional position: allowed.
		{Position: 0.5, Title: "The Dismal Dinner"},
		// Unnumbered companions/specials: skipped.
		{Position: 0, Title: "Behind the Scenes with Count Olaf"},
		{Position: 0, Title: "The Beatrice Letters"},
		{Position: 0, Title: "Lemony Snicket: The Unauthorized Autobiography"},
		// Implausible position: skipped.
		{Position: 1001, Title: "The Blank Book"},
		// Real new numbered installment: created.
		{Position: 4, Title: "The Miserable Mill"},
	})
	enableHardcover(t, e, srv.URL)
	ln := int64(3)
	s := e.mkSeries(t, "A Series of Unfortunate Events", "Lemony Snicket", []string{"snicket"}, &ln)
	owned := []struct {
		title string
		pos   float64
	}{
		{"The Bad Beginning", 1},
		{"The Reptile Room", 2},
		{"The Wide Window", 3},
	}
	for i, o := range owned {
		pos := o.pos
		b := &store.Book{
			SeriesID: &s.ID, Title: o.title, SeriesIndex: &pos,
			SeriesIndexRaw: fmt.Sprintf("%g", pos),
			Author:         "Lemony Snicket", Monitored: true, Status: "imported",
		}
		if err := e.DB.CreateBook(ctx, b); err != nil {
			t.Fatal(err)
		}
		f := &store.File{
			BookID: b.ID, Path: filepath.Join(e.Home, "library", fmt.Sprintf("%d.epub", i)),
			Format: "epub", Verified: true, ExistsFlag: true,
		}
		if err := e.DB.CreateFile(ctx, f); err != nil {
			t.Fatal(err)
		}
	}
	log := NewLogger(nil, "RefreshSeries")
	res, err := handleRefreshSeries(ctx, &store.Job{ID: 10, Name: "RefreshSeries", SeriesID: &s.ID}, &e.Deps, log)
	if err != nil {
		t.Fatal(err)
	}
	m := res.(map[string]any)
	if m["books_added"].(int) != 2 || m["new_volumes"].(int) != 2 || m["non_installments_skipped"].(int) != 5 {
		t.Fatalf("result=%v log=%s", m, log.String())
	}
	books, _, _ := e.DB.ListBooks(ctx, store.BookFilter{SeriesID: &s.ID, Limit: 100})
	byTitle := map[string]store.Book{}
	for _, b := range books {
		byTitle[b.Title] = b
	}
	if len(books) != 5 {
		t.Fatalf("books=%d want 5 (%v)", len(books), byTitle)
	}
	if b, ok := byTitle["The Dismal Dinner"]; !ok || b.SeriesIndex == nil || *b.SeriesIndex != 0.5 || b.SeriesIndexRaw != "0.5" || b.Status != "wanted" {
		t.Fatalf("novella=%+v present=%v", b, ok)
	}
	if b, ok := byTitle["The Miserable Mill"]; !ok || b.SeriesIndex == nil || *b.SeriesIndex != 4 || b.SeriesIndexRaw != "4" || b.Status != "wanted" {
		t.Fatalf("new installment=%+v present=%v", b, ok)
	}
	for _, skipped := range []string{
		"The Horrendous Heap",
		"Behind the Scenes with Count Olaf",
		"The Beatrice Letters",
		"Lemony Snicket: The Unauthorized Autobiography",
		"The Blank Book",
	} {
		if _, ok := byTitle[skipped]; ok {
			t.Fatalf("non-installment was created: %s", skipped)
		}
	}
}

func TestRefreshSeriesBulkSkipsUnmonitored(t *testing.T) {
	t.Setenv("HARDCOVER_TOKEN", "")
	t.Setenv("BOOK_ACQUIRE_HARDCOVER_TOKEN", "")
	e := newJobEnv(t)
	ctx := context.Background()
	ln := int64(2)
	monitored := e.mkSeries(t, "Monitored Series", "Author One", []string{"monitored"}, &ln)
	unmonitored := e.mkSeries(t, "Alice's Adventures in Wonderland", "Lewis Carroll", []string{"alice"}, &ln)
	unmonitored.Monitored = false
	if err := e.DB.UpdateSeries(ctx, unmonitored); err != nil {
		t.Fatal(err)
	}

	log := NewLogger(nil, "RefreshSeries")
	res, err := handleRefreshSeries(ctx, &store.Job{ID: 1, Name: "RefreshSeries", Args: `{}`}, &e.Deps, log)
	if err != nil {
		t.Fatal(err)
	}
	m := res.(map[string]any)
	if m["series_refreshed"].(int) != 1 {
		t.Fatalf("bulk refresh touched %v series, want 1: %v", m["series_refreshed"], m)
	}
	afterMon, _ := e.DB.GetSeries(ctx, monitored.ID)
	afterUnmon, _ := e.DB.GetSeries(ctx, unmonitored.ID)
	if afterMon.LastRefreshedAt == nil {
		t.Fatalf("monitored series was not refreshed: %+v", afterMon)
	}
	if afterUnmon.LastRefreshedAt != nil {
		t.Fatalf("unmonitored series was refreshed by bulk job: %+v", afterUnmon)
	}

	// Explicit single-series refresh still refreshes an unmonitored series.
	res2, err := handleRefreshSeries(ctx, &store.Job{ID: 2, Name: "RefreshSeries", SeriesID: &unmonitored.ID, Args: `{}`}, &e.Deps, log)
	if err != nil {
		t.Fatal(err)
	}
	m2 := res2.(map[string]any)
	if m2["series_refreshed"].(int) != 1 {
		t.Fatalf("single refresh result=%v", m2)
	}
	afterUnmon, _ = e.DB.GetSeries(ctx, unmonitored.ID)
	if afterUnmon.LastRefreshedAt == nil {
		t.Fatalf("explicit single-series refresh should refresh unmonitored series: %+v", afterUnmon)
	}
}

func TestNewReleasesRespectsIsCompleted(t *testing.T) {
	t.Setenv("HARDCOVER_TOKEN", "")
	t.Setenv("BOOK_ACQUIRE_HARDCOVER_TOKEN", "")
	e := newJobEnv(t)
	ctx := context.Background()
	srv := hardcoverStub(t, "Levon Cade", true, []hcFixtureVol{
		{Position: 3, Title: "Run"},
		{Position: 11, Title: "Scourge"},
	})
	enableHardcover(t, e, srv.URL)
	ln := int64(12)
	s := e.mkSeries(t, "Levon Cade", "Chuck Dixon", []string{"levon", "cade"}, &ln)
	log := NewLogger(nil, "NewReleases")
	res, err := handleNewReleases(ctx, &store.Job{ID: 3, Name: "NewReleases", SeriesID: &s.ID, Args: `{}`}, &e.Deps, log)
	if err != nil {
		t.Fatal(err)
	}
	m := res.(map[string]any)
	if m["new_volumes"].(int) != 0 || m["is_completed"].(int) != 1 {
		t.Fatalf("result=%v log=%s", m, log.String())
	}
	if m["searched_series"].(int) != 0 || m["grabbed"].(int) != 0 {
		t.Fatalf("completed series should not be searched/grabbed: %v", m)
	}
	items, total, _ := e.DB.ListQueue(ctx, store.QueueFilter{Limit: 10})
	if total != 0 || len(items) != 0 {
		t.Fatalf("queue should be empty for completed series: %+v", items)
	}
	after, _ := e.DB.GetSeries(ctx, s.ID)
	if !after.IsCompleted || after.Status != "ended" {
		t.Fatalf("series after completed refresh=%+v", after)
	}
}

func sceneLibgenStub(epub []byte, title string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		p := r.URL.Path
		switch {
		case strings.Contains(p, "ads.php"):
			fmt.Fprintf(w, `<html><a href="get.php?md5=%s">download</a></html>`, stubMD5)
		case strings.Contains(p, "get.php"):
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write(epub)
		case strings.Contains(r.URL.RawQuery, "req=") || strings.Contains(p, "index.php"):
			fmt.Fprintf(w, `<html><table><tr>
<td><a href="edition.php?id=1">%s</a></td><td>Chuck Dixon</td><td>x</td><td>2010</td><td>English</td><td>x</td><td>1 Mb</td><td>epub</td><td><a href="ads.php?md5=%s">ads</a></td>
</tr></table></html>`, title, stubMD5)
		default:
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte("<html>libgen</html>"))
		}
	}
}

func TestNewReleasesAutoGrabEndToEndWithWebhook(t *testing.T) {
	t.Setenv("HARDCOVER_TOKEN", "")
	t.Setenv("BOOK_ACQUIRE_HARDCOVER_TOKEN", "")
	e := newJobEnv(t)
	ctx := context.Background()

	epub := goodEpubBytes(t)
	libgenSrv := httptest.NewServer(sceneLibgenStub(epub, "Levon Cade Run"))
	t.Cleanup(libgenSrv.Close)
	e.Cfg.LibgenBase = libgenSrv.URL
	e.Cfg.LibgenFallback = libgenSrv.URL
	row, err := e.DB.IndexerByName(ctx, "libgen")
	if err != nil {
		t.Fatal(err)
	}
	extra, _ := json.Marshal(map[string]string{"base_url": libgenSrv.URL, "fallback_url": libgenSrv.URL})
	row.Extra = string(extra)
	if err := e.DB.UpdateIndexer(ctx, row); err != nil {
		t.Fatal(err)
	}

	// Webhook receiver.
	var mu sync.Mutex
	received := []string{}
	var payloads []map[string]any
	wh := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		var p map[string]any
		_ = json.Unmarshal(raw, &p)
		mu.Lock()
		received = append(received, r.Header.Get("X-Librarry-Event"))
		payloads = append(payloads, p)
		mu.Unlock()
		w.WriteHeader(http.StatusOK)
	}))
	t.Cleanup(wh.Close)
	if err := e.DB.SetSetting(ctx, "notifications.webhook_url", `"`+wh.URL+`"`); err != nil {
		t.Fatal(err)
	}

	srv := hardcoverStub(t, "Levon Cade", false, []hcFixtureVol{
		{Position: 3, Title: "Levon Cade Run"},
		{Position: 0, Title: "Complete Series"},
	})
	enableHardcover(t, e, srv.URL)
	ln := int64(2)
	s := e.mkSeries(t, "Levon Cade", "Chuck Dixon", []string{"levon", "cade"}, &ln)
	log := NewLogger(nil, "NewReleases")
	res, err := handleNewReleases(ctx, &store.Job{ID: 4, Name: "NewReleases", SeriesID: &s.ID, Args: `{}`}, &e.Deps, log)
	if err != nil {
		t.Fatalf("newreleases: %v\nlog:\n%s", err, log.String())
	}
	m := res.(map[string]any)
	if m["provider"] != "hardcover" || m["new_volumes"].(int) != 1 || m["books_added"].(int) != 1 {
		t.Fatalf("result=%v log=%s", m, log.String())
	}
	if m["grabbed"].(int) != 1 || m["imported"].(int) != 1 || m["queued"].(int) != 1 {
		t.Fatalf("auto-grab result=%v log=%s", m, log.String())
	}
	// The book was created as wanted by Hardcover refresh and imported by the grab.
	books, _, _ := e.DB.ListBooks(ctx, store.BookFilter{SeriesID: &s.ID, Limit: 10})
	if len(books) != 1 || books[0].Title != "Levon Cade Run" || books[0].Status != "imported" {
		t.Fatalf("books=%+v", books)
	}
	files, _ := e.DB.ListFilesByBook(ctx, books[0].ID)
	if len(files) != 1 || !files[0].Verified {
		t.Fatalf("files=%+v", files)
	}
	items, total, _ := e.DB.ListQueue(ctx, store.QueueFilter{Limit: 10})
	if total != 1 || items[0].Status != "completed" || !items[0].Verified {
		t.Fatalf("queue=%+v", items)
	}
	// Webhook received grab + import JSON events and they were logged.
	mu.Lock()
	events := strings.Join(received, ",")
	gotPayloads := append([]map[string]any{}, payloads...)
	mu.Unlock()
	if !strings.Contains(events, "grab") || !strings.Contains(events, "import") {
		t.Fatalf("webhook events=%q payloads=%v log=%s", events, gotPayloads, log.String())
	}
	evRows, evTotal, err := e.DB.ListNotificationEvents(ctx, store.NotificationEventFilter{Limit: 20})
	if err != nil || evTotal < 2 {
		t.Fatalf("notification events total=%d err=%v rows=%+v", evTotal, err, evRows)
	}
	sent := 0
	for _, ev := range evRows {
		if ev.Status == "sent" && (ev.Event == "grab" || ev.Event == "import") {
			sent++
		}
	}
	if sent < 2 {
		t.Fatalf("expected sent grab+import log rows, got %+v", evRows)
	}
}

func TestSchedulerIncludesNewReleases(t *testing.T) {
	e := newJobEnv(t)
	ctx := context.Background()
	_ = config.SetActive(e.Cfg)
	m := NewManager(e.Deps)
	t0 := time.Date(2026, 12, 31, 12, 0, 0, 0, time.UTC)
	sched := NewScheduler(m)
	sched.StartedAt = t0
	now := t0.Add(3*time.Hour + time.Second)
	sched.Now = func() time.Time { return now }
	got := sched.Tick(ctx)
	found := false
	for _, n := range got {
		if n == "NewReleases" {
			found = true
		}
	}
	if !found {
		t.Fatalf("NewReleases not enqueued at t0+3h: %v", got)
	}
	rows, err := Schedules(ctx, e.DB, t0, now)
	if err != nil {
		t.Fatal(err)
	}
	byName := map[string]JobSchedule{}
	for _, r := range rows {
		byName[r.Name] = r
	}
	nr, ok := byName["NewReleases"]
	if !ok || nr.IntervalSeconds != 21600 {
		t.Fatalf("NewReleases schedule=%+v ok=%v", nr, ok)
	}
}
