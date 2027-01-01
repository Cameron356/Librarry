package dbimport

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Cameron356/librarry/internal/config"
	"github.com/Cameron356/librarry/internal/store"
)

func copyFile(t *testing.T, src, dst string) {
	t.Helper()
	b, err := os.ReadFile(src)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(dst, b, 0o644); err != nil {
		t.Fatal(err)
	}
}

func createKavitaFixture(t *testing.T, path string) {
	t.Helper()
	ctx := context.Background()
	d, err := store.OpenRaw(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	stmts := []string{
		`CREATE TABLE Series (Id INTEGER PRIMARY KEY, Name TEXT, FolderPath TEXT, LibraryId INTEGER, Pages INTEGER, CoverImageFileId INTEGER)`,
		`CREATE TABLE Volume (Id INTEGER PRIMARY KEY, SeriesId INTEGER, Name TEXT, Number INTEGER, Pages INTEGER)`,
		`CREATE TABLE Chapter (Id INTEGER PRIMARY KEY, VolumeId INTEGER)`,
		`CREATE TABLE MangaFile (Id INTEGER PRIMARY KEY, ChapterId INTEGER, FilePath TEXT, Format INTEGER, Pages INTEGER)`,
		`INSERT INTO Series VALUES (55,'Levon Cade','/books/Chuck Dixon',1,500,NULL)`,
		`INSERT INTO Series VALUES (56,'Kavita Only Series','/books/Someone',1,100,NULL)`,
		`INSERT INTO Volume VALUES (100,55,'3',0,200)`,
		`INSERT INTO Volume VALUES (101,55,'101',0,90)`,
		`INSERT INTO Volume VALUES (102,56,'7',0,50)`,
		`INSERT INTO Chapter VALUES (1,100)`,
		`INSERT INTO Chapter VALUES (2,101)`,
		`INSERT INTO Chapter VALUES (3,102)`,
		`INSERT INTO MangaFile VALUES (900,1,'/books/Chuck Dixon/Levon Cade/Levon Cade 03 - Run - Chuck Dixon.epub',3,200)`,
		`INSERT INTO MangaFile VALUES (901,2,'/books/Chuck Dixon/Levon Cade/Levon Cade 101 - Last Stand - Chuck Dixon.epub',3,90)`,
		`INSERT INTO MangaFile VALUES (902,3,'/books/Someone/Kavita Only Series/Kavita Only Series 07 - Something - Someone.epub',3,50)`,
	}
	for _, s := range stmts {
		if _, err := d.ExecContext(ctx, s); err != nil {
			t.Fatalf("kavita fixture %q: %v", s, err)
		}
	}
}

func fixtureOptions(t *testing.T) (Options, string, string) {
	t.Helper()
	home := t.TempDir()
	td := filepath.Join("testdata")
	copyFile(t, filepath.Join(td, "watchlist.json"), filepath.Join(home, "watchlist.json"))
	copyFile(t, filepath.Join(td, "seriesmap.json"), filepath.Join(home, "seriesmap.json"))
	copyFile(t, filepath.Join(td, "queue.json"), filepath.Join(home, "queue.json"))
	copyFile(t, filepath.Join(td, "state.json"), filepath.Join(home, "state.json"))
	kv := filepath.Join(home, "kavita.db")
	createKavitaFixture(t, kv)
	cfg := &config.Settings{
		Home:         home,
		Queue:        filepath.Join(home, "queue.json"),
		State:        filepath.Join(home, "state.json"),
		Backend:      "local",
		LibraryDir:   "/srv/books/library",
		LibraryID:    "1",
		DatabasePath: filepath.Join(home, "librarry.db"),
	}
	opts := Options{
		Home:          home,
		Config:        cfg,
		SeriesMapPath: filepath.Join(home, "seriesmap.json"),
		KavitaDB:      kv,
		LibraryRoot:   "/srv/books/library",
	}
	return opts, home, kv
}

func openTestDB(t *testing.T, home string) *store.DB {
	t.Helper()
	d, err := store.Open(context.Background(), filepath.Join(home, "librarry.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { d.Close() })
	return d
}

func TestGoldenImport(t *testing.T) {
	ctx := context.Background()
	opts, home, _ := fixtureOptions(t)
	d := openTestDB(t, home)
	rep, err := Run(ctx, d, opts)
	if err != nil {
		t.Fatal(err)
	}
	if rep.SchemaVersion != 5 {
		t.Errorf("schema version = %d", rep.SchemaVersion)
	}
	if rep.Watchlist != (Bucket{Read: 2, SeriesCreated: 2}) {
		t.Errorf("watchlist = %+v", rep.Watchlist)
	}
	if rep.SeriesMap != (Bucket{Read: 5, SeriesCreated: 3, SeriesUpdated: 1, BooksCreated: 5, FilesCreated: 5}) {
		t.Errorf("series-map = %+v", rep.SeriesMap)
	}
	if rep.Queue != (Bucket{Read: 1, BooksUpdated: 1, QueueCreated: 1}) {
		t.Errorf("queue = %+v", rep.Queue)
	}
	if rep.State != (Bucket{Read: 2, QueueCreated: 1, QueueUpdated: 1, FilesCreated: 1, HistorySeeded: 1}) {
		t.Errorf("state = %+v", rep.State)
	}
	if rep.Kavita != (Bucket{Read: 2, SeriesLinked: 1, SeriesCreated: 1, FilesMatched: 2, UnmatchedVolumes: 1}) {
		t.Errorf("kavita = %+v", rep.Kavita)
	}
	wantTotals := Totals{Series: 6, Authors: 6, Books: 6, Files: 6, Queue: 2, History: 1}
	if rep.Totals != wantTotals {
		t.Errorf("totals = %+v, want %+v", rep.Totals, wantTotals)
	}
	for _, n := range rep.Notes {
		if strings.Contains(n, "mismatch") {
			t.Errorf("unexpected mismatch note: %s", n)
		}
	}
	if !strings.Contains(rep.Text(), "db-import:") {
		t.Errorf("text report missing header")
	}
	if !json.Valid([]byte(rep.JSON())) {
		t.Errorf("json report invalid")
	}

	q := func(query string, args ...any) string {
		var s string
		row := d.QueryRowContext(ctx, query, args...)
		if err := row.Scan(&s); err != nil {
			t.Fatalf("query %q: %v", query, err)
		}
		return s
	}
	// series rules
	if got := q(`SELECT monitored || '|' || last_num || '|' || library_relpath || '|' || sources || '|' || kavita_series_id || '|' || kavita_volume_count FROM series WHERE name='Levon Cade'`); got != `1|12|Chuck Dixon/Levon Cade|["kavita","queue","series-map","watchlist"]|55|2` {
		t.Errorf("Levon Cade series = %s", got)
	}
	if got := q(`SELECT monitored || '|' || last_num FROM series WHERE name='Jack Reacher'`); got != `1|30` {
		t.Errorf("Jack Reacher series = %s", got)
	}
	if got := q(`SELECT monitored || '|' || COALESCE(last_num,'NULL') || '|' || sources || '|' || kavita_series_id FROM series WHERE name='Kavita Only Series'`); got != `0|7|["kavita"]|56` {
		t.Errorf("Kavita Only series = %s", got)
	}
	// book status / index rules
	if got := q(`SELECT b.status || '|' || b.series_index_raw || '|' || b.series_index FROM books b JOIN series s ON s.id=b.series_id WHERE s.name='Levon Cade' AND b.title='Run'`); got != `imported|03|3.0` {
		t.Errorf("Run book = %s", got)
	}
	if got := q(`SELECT b.status || '|' || s.name FROM books b JOIN series s ON s.id=b.series_id WHERE b.title='Killing Floor'`); got != `failed|Jack Reacher` {
		t.Errorf("Killing Floor book = %s", got)
	}
	if got := q(`SELECT series_index_raw || '|' || COALESCE(series_index,'NULL') FROM books WHERE title='Weird Title'`); got != `|NULL` {
		t.Errorf("Weird Title index = %s", got)
	}
	// queue rules
	wantUpdated := time.Date(2026, 12, 31, 10, 0, 0, 0, time.Local).UTC().Format(store.TimeFormat)
	if got := q(`SELECT status || '|' || stage || '|' || verified || '|' || updated_at || '|' || file || '|' || source || '|' || query FROM queue WHERE item_key='Levon Cade|Run'`); got != "completed|verified|1|"+wantUpdated+"|/work/levon/run.epub|libgen-direct|custom query" {
		t.Errorf("Levon queue = %s", got)
	}
	if got := q(`SELECT status || '|' || failed_stage || '|' || reason FROM queue WHERE item_key='Jack Reacher|Killing Floor'`); got != `failed|fetch|no candidate` {
		t.Errorf("Jack queue = %s", got)
	}
	if got := q(`SELECT json_array_length(queries) || '|' || json_extract(pick,'$.md5') || '|' || json_extract(metadata_enrichment,'$.provider') FROM queue WHERE item_key='Levon Cade|Run'`); got != `2|abc123|openlibrary` {
		t.Errorf("queue json fields = %s", got)
	}
	// files
	if got := q(`SELECT format || '|' || exists_flag || '|' || verified || '|' || source || '|' || kavita_mediafile_id || '|' || kavita_pages FROM files WHERE path='/srv/books/library/Chuck Dixon/Levon Cade/Levon Cade 03 - Run - Chuck Dixon.epub'`); got != `epub|1|1|seriesmap|900|200` {
		t.Errorf("Run synthetic file = %s", got)
	}
	// series-map books are owned/imported even without a state.json row.
	if got := q(`SELECT status FROM books WHERE title='Last Stand'`); got != `imported` {
		t.Errorf("Last Stand book status = %s", got)
	}
	if got := q(`SELECT status FROM books WHERE title=?`, "The Mystery at Devil's Paw"); got != `imported` {
		t.Errorf("Mystery book status = %s", got)
	}
	if got := q(`SELECT COUNT(*) FROM books b WHERE b.status='imported' AND NOT EXISTS (SELECT 1 FROM files f WHERE f.book_id=b.id AND f.verified=1)`); got != `0` {
		t.Errorf("imported books without verified file = %s", got)
	}
	if got := q(`SELECT format || '|' || exists_flag || '|' || verified || '|' || source || '|' || size || '|' || page_count || '|' || md5 FROM files WHERE path='/work/levon/run.epub'`); got != `epub|1|1|queue|1234|200|abc123` {
		t.Errorf("Run verified file = %s", got)
	}
	if got := q(`SELECT json_extract(data,'$.origin') || '|' || json_extract(data,'$.seed') || '|' || json_extract(data,'$.path') || '|' || json_extract(data,'$.md5') FROM history WHERE event_type='imported'`); got != `db-import|import|/work/levon/run.epub|abc123` {
		t.Errorf("history seed = %s", got)
	}
	// fake pick not leaked to history? nothing else
}

func TestIdempotentReimport(t *testing.T) {
	ctx := context.Background()
	opts, home, _ := fixtureOptions(t)
	d := openTestDB(t, home)
	rep1, err := Run(ctx, d, opts)
	if err != nil {
		t.Fatal(err)
	}
	counts1, err := d.TableCounts(ctx)
	if err != nil {
		t.Fatal(err)
	}
	rep2, err := Run(ctx, d, opts)
	if err != nil {
		t.Fatal(err)
	}
	for name, bk := range map[string]Bucket{
		"watchlist": rep2.Watchlist, "series-map": rep2.SeriesMap,
		"queue": rep2.Queue, "state": rep2.State, "kavita": rep2.Kavita,
	} {
		if bk.SeriesCreated != 0 || bk.SeriesUpdated != 0 || bk.BooksCreated != 0 || bk.BooksUpdated != 0 ||
			bk.FilesCreated != 0 || bk.FilesUpdated != 0 || bk.QueueCreated != 0 || bk.QueueUpdated != 0 ||
			bk.HistorySeeded != 0 || bk.SeriesLinked != 0 || bk.FilesMatched != 0 {
			t.Errorf("%s second run reported changes: %+v", name, bk)
		}
	}
	if rep2.Watchlist.Read != 2 || rep2.SeriesMap.Read != 5 || rep2.Queue.Read != 1 || rep2.State.Read != 2 || rep2.Kavita.Read != 2 {
		t.Errorf("second run read counts: %+v", rep2)
	}
	if rep2.Kavita.UnmatchedVolumes != rep1.Kavita.UnmatchedVolumes {
		t.Errorf("unmatched volumes changed: %d -> %d", rep1.Kavita.UnmatchedVolumes, rep2.Kavita.UnmatchedVolumes)
	}
	if rep1.Totals != rep2.Totals {
		t.Errorf("totals changed: %+v -> %+v", rep1.Totals, rep2.Totals)
	}
	counts2, _ := d.TableCounts(ctx)
	if fmt.Sprint(counts1) != fmt.Sprint(counts2) {
		t.Errorf("row counts changed on re-import")
	}
}

func TestOlderStateDoesNotRegress(t *testing.T) {
	ctx := context.Background()
	opts, home, _ := fixtureOptions(t)
	d := openTestDB(t, home)
	if _, err := Run(ctx, d, opts); err != nil {
		t.Fatal(err)
	}
	// write an older state file
	older := `{
 "Levon Cade|Run": {"status":"pending","stage":"","updated":"2020-01-01 00:00:00"},
 "Jack Reacher|Killing Floor": {"status":"pending","stage":"","updated":"2020-01-01 00:00:00"}
}`
	statePath := filepath.Join(home, "state.json")
	if err := os.WriteFile(statePath, []byte(older), 0o644); err != nil {
		t.Fatal(err)
	}
	rep, err := Run(ctx, d, opts)
	if err != nil {
		t.Fatal(err)
	}
	if rep.State.QueueUpdated != 0 {
		t.Errorf("older state updated queue rows: %+v", rep.State)
	}
	var status string
	_ = d.QueryRowContext(ctx, `SELECT status FROM queue WHERE item_key='Levon Cade|Run'`).Scan(&status)
	if status != "completed" {
		t.Errorf("queue regressed to %q", status)
	}
	_ = d.QueryRowContext(ctx, `SELECT status FROM books WHERE title='Run'`).Scan(&status)
	if status != "imported" {
		t.Errorf("book status regressed to %q", status)
	}
	// newer state applies to queue, but book imported stays sticky because a verified file exists
	newer := `{
 "Levon Cade|Run": {"status":"failed","stage":"","reason":"boom","updated":"2027-01-01 00:00:00"}
}`
	if err := os.WriteFile(statePath, []byte(newer), 0o644); err != nil {
		t.Fatal(err)
	}
	rep, err = Run(ctx, d, opts)
	if err != nil {
		t.Fatal(err)
	}
	if rep.State.QueueUpdated != 1 {
		t.Errorf("newer state did not update queue: %+v", rep.State)
	}
	var qStatus string
	_ = d.QueryRowContext(ctx, `SELECT status || '|' || reason FROM queue WHERE item_key='Levon Cade|Run'`).Scan(&qStatus)
	if qStatus != "failed|boom" {
		t.Errorf("newer state queue = %q", qStatus)
	}
	var bStatus string
	_ = d.QueryRowContext(ctx, `SELECT status FROM books WHERE title='Run'`).Scan(&bStatus)
	if bStatus != "imported" {
		t.Errorf("book imported stickiness broke: %q", bStatus)
	}
	var hist int
	_ = d.QueryRowContext(ctx, `SELECT COUNT(*) FROM history WHERE event_type='imported'`).Scan(&hist)
	if hist != 1 {
		t.Errorf("history duplicated: %d", hist)
	}
}

func TestDryRunRollsBack(t *testing.T) {
	ctx := context.Background()
	opts, home, _ := fixtureOptions(t)
	d := openTestDB(t, home)
	opts.DryRun = true
	rep, err := Run(ctx, d, opts)
	if err != nil {
		t.Fatal(err)
	}
	if !rep.DryRun {
		t.Error("DryRun flag not set in report")
	}
	if rep.Totals != (Totals{Series: 6, Authors: 6, Books: 6, Files: 6, Queue: 2, History: 1}) {
		t.Errorf("dry-run totals = %+v", rep.Totals)
	}
	if !strings.Contains(rep.Text(), "dry-run: rolled back") {
		t.Error("dry-run text missing rollback line")
	}
	counts, _ := d.TableCounts(ctx)
	for _, table := range []string{"series", "authors", "books", "files", "queue", "history"} {
		if counts[table] != 0 {
			t.Errorf("dry-run wrote %s rows: %d", table, counts[table])
		}
	}
	// real run after dry-run produces the same totals
	opts.DryRun = false
	rep2, err := Run(ctx, d, opts)
	if err != nil {
		t.Fatal(err)
	}
	if rep2.Totals != rep.Totals {
		t.Errorf("real run after dry-run totals = %+v", rep2.Totals)
	}
}

func TestMissingOptionalFilesAndExplicitNotFound(t *testing.T) {
	ctx := context.Background()
	empty := t.TempDir()
	d, err := store.Open(ctx, filepath.Join(empty, "librarry.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	cfg := &config.Settings{Home: empty, Backend: "local", LibraryDir: filepath.Join(empty, "library"), LibraryID: "1"}
	rep, err := Run(ctx, d, Options{Home: empty, Config: cfg})
	if err != nil {
		t.Fatalf("missing optional files should not fail: %v", err)
	}
	if rep.Watchlist.Read != 0 || rep.Queue.Read != 0 || rep.Totals.Series != 0 {
		t.Errorf("expected empty import, got %+v", rep)
	}
	joined := strings.Join(rep.Notes, "\n")
	for _, want := range []string{"queue.json", "state.json", "watchlist.json", "series-map", "kavita import skipped"} {
		if !strings.Contains(joined, want) {
			t.Errorf("notes missing %q: %s", want, joined)
		}
	}
	_, err = Run(ctx, d, Options{Home: empty, Config: cfg, QueuePath: filepath.Join(empty, "nope.json")})
	var fnf *FileNotFoundError
	if !errors.As(err, &fnf) {
		t.Fatalf("expected FileNotFoundError, got %v", err)
	}
	_, err = Run(ctx, d, Options{Home: empty, Config: cfg, SeriesMapPath: filepath.Join(empty, "missing-map.json")})
	if !errors.As(err, &fnf) {
		t.Fatalf("expected FileNotFoundError for series-map, got %v", err)
	}
}

func TestStateCandidatesCappedAt50(t *testing.T) {
	ctx := context.Background()
	home := t.TempDir()
	cands := make([]map[string]any, 0, 60)
	for i := 0; i < 60; i++ {
		cands = append(cands, map[string]any{"md5": fmt.Sprintf("h%02d", i), "title": "Book", "ext": "epub"})
	}
	state := map[string]any{
		"A|B": map[string]any{
			"status":     "pending",
			"candidates": cands,
			"updated":    "2026-12-31 10:00:00",
		},
	}
	b, _ := json.Marshal(state)
	if err := os.WriteFile(filepath.Join(home, "state.json"), b, 0o644); err != nil {
		t.Fatal(err)
	}
	cfg := &config.Settings{Home: home, Backend: "local", LibraryDir: filepath.Join(home, "library"), LibraryID: "1"}
	d, err := store.Open(ctx, filepath.Join(home, "librarry.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	rep, err := Run(ctx, d, Options{Home: home, Config: cfg, StatePath: filepath.Join(home, "state.json"), SkipKavita: true})
	if err != nil {
		t.Fatal(err)
	}
	if rep.State.QueueCreated != 1 {
		t.Errorf("state queue created = %d", rep.State.QueueCreated)
	}
	var raw string
	if err := d.QueryRowContext(ctx, `SELECT candidates FROM queue WHERE item_key='A|B'`).Scan(&raw); err != nil {
		t.Fatal(err)
	}
	var list []any
	if err := json.Unmarshal([]byte(raw), &list); err != nil {
		t.Fatal(err)
	}
	if len(list) != 50 {
		t.Errorf("candidates len = %d, want 50", len(list))
	}
}

func TestParseSeriesMap(t *testing.T) {
	entries := []SeriesMapEntry{
		{Title: "Run", Dst: "Chuck Dixon/Levon Cade", Filename: "Levon Cade 03 - Run - Chuck Dixon", AuthorLast: "dixon", TitleTokens: []string{"run"}},
		{Title: "Long One", Dst: "Chuck Dixon/Levon Cade", Filename: "Levon Cade 101 - Long One - Chuck Dixon", AuthorLast: "dixon", TitleTokens: []string{"long", "one"}},
		{Title: "PDF Book", Dst: "A/B", Filename: "B 02 - PDF Book - A.pdf", AuthorLast: "a", TitleTokens: []string{"pdf"}},
		{Title: "Fallback", Dst: "A/B", Filename: "weird-name", AuthorLast: "WRONG", TitleTokens: []string{"nope"}},
	}
	out := parseSeriesMap(entries, "/srv/books/library")
	if len(out) != 4 {
		t.Fatalf("parsed %d entries", len(out))
	}
	if out[0].SeriesName != "Levon Cade" || out[0].Author != "Chuck Dixon" || out[0].NumRaw != "03" ||
		out[0].SeriesIndex == nil || *out[0].SeriesIndex != 3 ||
		out[0].Relpath != "Chuck Dixon/Levon Cade/Levon Cade 03 - Run - Chuck Dixon.epub" ||
		out[0].Path != "/srv/books/library/Chuck Dixon/Levon Cade/Levon Cade 03 - Run - Chuck Dixon.epub" ||
		out[0].Format != "epub" || out[0].Mismatch {
		t.Errorf("entry0 = %+v", out[0])
	}
	if out[1].NumRaw != "101" || out[1].SeriesIndex == nil || *out[1].SeriesIndex != 101 {
		t.Errorf("3-digit num entry = %+v", out[1])
	}
	if out[2].Format != "pdf" || !strings.HasSuffix(out[2].Path, "B 02 - PDF Book - A.pdf") {
		t.Errorf("pdf entry = %+v", out[2])
	}
	if out[3].SeriesIndex != nil || out[3].NumRaw != "" || out[3].BookTitle != "Fallback" || !out[3].Mismatch {
		t.Errorf("fallback entry = %+v", out[3])
	}
}

func TestSeriesMapBookIsImportedAndNotWantedMissing(t *testing.T) {
	ctx := context.Background()
	home := t.TempDir()
	sm := `[
 {"title":"Run","author_last":"dixon","title_tokens":["run"],"dst":"Chuck Dixon/Levon Cade","filename":"Levon Cade 03 - Run - Chuck Dixon"}
]`
	if err := os.WriteFile(filepath.Join(home, "seriesmap.json"), []byte(sm), 0o644); err != nil {
		t.Fatal(err)
	}
	cfg := &config.Settings{Home: home, Backend: "local", LibraryDir: "/srv/books/library", LibraryID: "1"}
	d, err := store.Open(ctx, filepath.Join(home, "librarry.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	rep, err := Run(ctx, d, Options{Home: home, Config: cfg, SeriesMapPath: filepath.Join(home, "seriesmap.json"), SkipKavita: true})
	if err != nil {
		t.Fatal(err)
	}
	if rep.SeriesMap.BooksCreated != 1 || rep.SeriesMap.FilesCreated != 1 {
		t.Fatalf("series-map report = %+v", rep.SeriesMap)
	}
	var status string
	var verified int
	if err := d.QueryRowContext(ctx,
		`SELECT b.status, f.verified FROM books b JOIN files f ON f.book_id=b.id WHERE b.title='Run'`).Scan(&status, &verified); err != nil {
		t.Fatal(err)
	}
	if status != "imported" || verified != 1 {
		t.Fatalf("book status=%q file verified=%d, want imported/1", status, verified)
	}
	// The /wanted/missing predicate excludes the imported book.
	var missing int
	if err := d.QueryRowContext(ctx, `SELECT COUNT(*) FROM books b WHERE b.monitored = 1 AND b.status <> 'unmonitored'
		AND b.status <> 'imported'
		AND NOT EXISTS (SELECT 1 FROM files f WHERE f.book_id = b.id AND f.verified = 1)`).Scan(&missing); err != nil {
		t.Fatal(err)
	}
	if missing != 0 {
		t.Fatalf("wanted/missing includes imported book: %d", missing)
	}
}

// silence unused import when tests are built with different tags
var _ = errors.New
var _ = time.Now
