package jobs

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Cameron356/librarry/internal/seriesmap"
	"github.com/Cameron356/librarry/internal/store"
)

// goodEpubBytes returns a valid, already-enriched epub (>5KB, English, valid
// cover metadata) so fetch/verify/enrich succeeds without network lookup.
func goodEpubBytes(t *testing.T) []byte {
	t.Helper()
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	write := func(name string, data []byte) {
		h := &zip.FileHeader{Name: name, Method: zip.Store}
		w, err := zw.CreateHeader(h)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := w.Write(data); err != nil {
			t.Fatal(err)
		}
	}
	container := `<?xml version="1.0"?><container version="1.0" xmlns="urn:oasis:names:tc:opendocument:xmlns:container"><rootfiles><rootfile full-path="OEBPS/content.opf" media-type="application/oebps-package+xml"/></rootfiles></container>`
	opf := `<?xml version="1.0" encoding="UTF-8"?><package xmlns="http://www.idpf.org/2007/opf" version="2.0" unique-identifier="id"><metadata xmlns:dc="http://purl.org/dc/elements/1.1/"><dc:title>Levon Cade Run</dc:title><dc:creator>Chuck Dixon</dc:creator><dc:language>en</dc:language><meta name="cover" content="cover-img"/></metadata><manifest><item id="c1" href="c1.xhtml" media-type="application/xhtml+xml"/><item id="cover-img" href="cover.jpg" media-type="image/jpeg"/></manifest><spine><itemref idref="c1"/></spine></package>`
	write("mimetype", []byte("application/epub+zip"))
	write("META-INF/container.xml", []byte(container))
	write("OEBPS/content.opf", []byte(opf))
	write("OEBPS/c1.xhtml", []byte(strings.Repeat(" ", 2048)+"<html><body>"+strings.Repeat("Levon Cade Run text. ", 500)+"</body></html>"))
	write("OEBPS/cover.jpg", append([]byte{0xff, 0xd8, 0xff}, bytes.Repeat([]byte("J"), 1200)...))
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func grabStubHandler(epub []byte) http.HandlerFunc {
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
<td><a href="edition.php?id=1">Levon Cade Run</a></td><td>Chuck Dixon</td><td>x</td><td>2010</td><td>English</td><td>x</td><td>1 Mb</td><td>epub</td><td><a href="ads.php?md5=%s">ads</a></td>
</tr></table></html>`, stubMD5)
		default:
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte("<html>libgen</html>"))
		}
	}
}

type fakeRemote struct {
	t           *testing.T
	libraryPath string
	calls       []string
	ingestErr   error
	scanErr     error
	dbErr       error

	ingestCalls int
	scanCalls   int
	seenFiles   []string
}

func (f *fakeRemote) IngestItem(item map[string]any, localFile string, state map[string]any, log func(string)) (map[string]any, error) {
	f.ingestCalls++
	f.calls = append(f.calls, "ingest:"+getStr(item, "title"))
	f.seenFiles = append(f.seenFiles, localFile)
	if f.ingestErr != nil {
		return nil, f.ingestErr
	}
	st, err := os.Stat(localFile)
	if err != nil {
		f.t.Errorf("ingest local file missing: %v", err)
	}
	if st != nil && st.Size() <= 5000 {
		f.t.Errorf("ingest local file too small: %d", st.Size())
	}
	raw, err := os.ReadFile(localFile)
	if err != nil || !bytes.HasPrefix(raw, []byte("PK")) {
		f.t.Errorf("ingest local file is not an epub zip: err=%v", err)
	}
	if log != nil {
		log("  fake remote ingest " + getStr(item, "title"))
	}
	return map[string]any{
		"stage":        "ingested",
		"library_path": f.libraryPath,
		"library_size": float64(123456),
		"map_action":   "added",
	}, nil
}

func (f *fakeRemote) ScanAndRefresh(scanWait, refreshWait float64, log func(string)) (map[string]any, error) {
	f.scanCalls++
	f.calls = append(f.calls, "scan")
	if f.scanErr != nil {
		return nil, f.scanErr
	}
	return map[string]any{"ok": true}, nil
}

func (f *fakeRemote) DBStatus(series, num *string) (map[string]any, error) {
	key := "db:nil"
	if series != nil {
		key = "db:" + *series
	}
	f.calls = append(f.calls, key)
	if f.dbErr != nil {
		return nil, f.dbErr
	}
	if series == nil {
		return map[string]any{"ok": true, "series": []any{}, "match": nil, "mediaerrors": float64(0)}, nil
	}
	n := ""
	if num != nil {
		n = *num
	}
	_ = n
	return map[string]any{
		"ok":          true,
		"mediaerrors": float64(0),
		"series": []any{map[string]any{
			"id": float64(42), "name": *series, "volumes": []any{},
		}},
		"match": map[string]any{
			"series": map[string]any{"id": float64(42), "name": *series},
			"volume": map[string]any{
				"id": float64(77), "name": "01", "number": float64(1), "pages": float64(123),
				"files": []any{f.libraryPath},
			},
		},
	}, nil
}

func newSSHJobEnv(t *testing.T) (*jobEnv, *fakeRemote) {
	t.Helper()
	e := newJobEnv(t)
	epub := goodEpubBytes(t)
	stub := httptest.NewServer(grabStubHandler(epub))
	t.Cleanup(stub.Close)
	e.Cfg.LibgenBase = stub.URL
	e.Cfg.LibgenFallback = stub.URL
	e.Cfg.Backend = "ssh"
	e.Cfg.SSHHost = "fake-server"
	e.Cfg.Inbox = "/srv/books/inbox"
	e.Cfg.Ingest = "/srv/books/ingest"
	e.Cfg.Library = "/srv/books/library"
	e.Cfg.SeriesMap = "/srv/books/series-map.json"
	e.Cfg.WatcherCmd = "whatcher"
	e.Cfg.SweepCmd = "sweeper"
	item := map[string]any{"series": "Levon Cade", "num": "1", "title": "Levon Cade Run", "author": "Chuck Dixon"}
	fr := &fakeRemote{
		t:           t,
		libraryPath: "/srv/books/library/" + seriesmap.ExpectedLibraryRelpath(item, "epub"),
	}
	e.Deps.Remote = fr
	return e, fr
}

func TestSearchMissingSSHBackendUsesRemotePipeline(t *testing.T) {
	e, fr := newSSHJobEnv(t)
	ctx := context.Background()
	s := e.mkSeries(t, "Levon Cade", "Chuck Dixon", []string{"cade", "levon"}, nil)
	j := &store.Job{ID: 42, Name: "SearchMissing", SeriesID: &s.ID, Args: `{"grab":true,"limit":1}`}
	log := NewLogger(nil, "SearchMissing")

	res, err := handleSearchMissing(ctx, j, &e.Deps, log)
	if err != nil {
		t.Fatal(err)
	}
	m := res.(map[string]any)
	if m["queued"].(int) != 1 || m["imported"].(int) != 1 || m["errors"].(int) != 0 {
		t.Fatalf("result=%v log=\n%s", m, log.String())
	}
	if fr.ingestCalls != 1 || fr.scanCalls != 1 {
		t.Fatalf("remote calls ingest=%d scan=%d calls=%v", fr.ingestCalls, fr.scanCalls, fr.calls)
	}
	// Order: download -> ingest -> baseline DB status -> scan/refresh -> verify DB status.
	idx := func(prefix string) int {
		for i, c := range fr.calls {
			if strings.HasPrefix(c, prefix) {
				return i
			}
		}
		return -1
	}
	if idx("ingest:") < 0 || idx("db:nil") < 0 || idx("scan") < 0 || idx("db:Levon Cade") < 0 ||
		!(idx("ingest:") < idx("db:nil") && idx("db:nil") < idx("scan") && idx("scan") < idx("db:Levon Cade")) {
		t.Fatalf("unexpected remote pipeline order: %v", fr.calls)
	}
	if len(fr.seenFiles) != 1 || !strings.HasPrefix(fr.seenFiles[0], e.Cfg.Work) {
		t.Fatalf("ingest local file=%v want under work dir %s", fr.seenFiles, e.Cfg.Work)
	}

	items, _, err := e.DB.ListQueue(ctx, store.QueueFilter{Limit: 10})
	if err != nil || len(items) != 1 {
		t.Fatalf("queue items=%d err=%v", len(items), err)
	}
	q := items[0]
	if q.Status != "completed" || q.Stage != "verified" || !q.Verified {
		t.Fatalf("queue status=%s stage=%s verified=%v", q.Status, q.Stage, q.Verified)
	}
	if q.LibraryPath != fr.libraryPath {
		t.Fatalf("library_path=%q want %q", q.LibraryPath, fr.libraryPath)
	}
	if q.Pages == nil || *q.Pages != 123 {
		t.Fatalf("pages=%v want 123", q.Pages)
	}
	if q.MediaErrors == nil || *q.MediaErrors != 0 {
		t.Fatalf("mediaerrors=%v want 0", q.MediaErrors)
	}
	if q.KavitaSeriesID == nil || *q.KavitaSeriesID != 42 || q.KavitaVolumeID == nil || *q.KavitaVolumeID != 77 {
		t.Fatalf("kavita ids series=%v volume=%v", q.KavitaSeriesID, q.KavitaVolumeID)
	}
	if q.MetadataEnrichment == "" || !json.Valid([]byte(q.MetadataEnrichment)) {
		t.Fatalf("metadata_enrichment=%q", q.MetadataEnrichment)
	}
	if q.BookID == nil {
		t.Fatal("queue book_id nil")
	}
	b, err := e.DB.GetBook(ctx, *q.BookID)
	if err != nil || b.Status != "imported" {
		t.Fatalf("book=%+v err=%v", b, err)
	}
	f, err := e.DB.GetFileByPath(ctx, fr.libraryPath)
	if err != nil || !f.Verified || !f.ExistsFlag || f.BookID != *q.BookID {
		t.Fatalf("file=%+v err=%v", f, err)
	}
	if f.Format != "epub" || f.PageCount == nil || *f.PageCount != 123 || f.Md5 != stubMD5 {
		t.Fatalf("file fields=%+v", f)
	}
	if f.Relpath != seriesmap.ExpectedLibraryRelpath(map[string]any{
		"series": "Levon Cade", "num": "1", "title": "Levon Cade Run", "author": "Chuck Dixon",
	}, "epub") {
		t.Fatalf("file relpath=%q", f.Relpath)
	}
	// History: search + grabbed + imported.
	for _, et := range []string{"search", "grabbed", "imported"} {
		rows, total, herr := e.DB.ListHistory(ctx, store.HistoryFilter{EventType: et, BookID: q.BookID, Limit: 10})
		if herr != nil || total < 1 {
			t.Fatalf("history %s missing total=%d err=%v", et, total, herr)
		}
		if et == "imported" {
			var data map[string]any
			if err := json.Unmarshal([]byte(rows[0].Data), &data); err != nil {
				t.Fatalf("imported history data=%q err=%v", rows[0].Data, err)
			}
			if data["path"] != fr.libraryPath {
				t.Fatalf("imported history path=%v want %s", data["path"], fr.libraryPath)
			}
		}
	}
	logText := log.String()
	for _, want := range []string{"ingest start", "ingest ok", "verify OK", "imported "} {
		if !strings.Contains(logText, want) {
			t.Errorf("job log missing %q:\n%s", want, logText)
		}
	}
}

func TestSearchMissingSSHIngestFailureMarksQueueFailed(t *testing.T) {
	e, fr := newSSHJobEnv(t)
	fr.ingestErr = fmt.Errorf("watcher failed: rc=1 boom")
	ctx := context.Background()
	s := e.mkSeries(t, "Levon Cade", "Chuck Dixon", []string{"cade", "levon"}, nil)
	j := &store.Job{ID: 43, Name: "SearchMissing", SeriesID: &s.ID, Args: `{"grab":true,"limit":1}`}
	log := NewLogger(nil, "SearchMissing")
	res, err := handleSearchMissing(ctx, j, &e.Deps, log)
	if err != nil {
		t.Fatal(err)
	}
	m := res.(map[string]any)
	if m["imported"].(int) != 0 || m["queued"].(int) != 1 {
		t.Fatalf("result=%v log=\n%s", m, log.String())
	}
	if fr.scanCalls != 0 {
		t.Fatalf("scan called after ingest failure: %v", fr.calls)
	}
	items, _, err := e.DB.ListQueue(ctx, store.QueueFilter{Limit: 10})
	if err != nil || len(items) != 1 {
		t.Fatalf("queue items=%d err=%v", len(items), err)
	}
	q := items[0]
	if q.Status != "failed" || q.FailedStage != "ingest" || !strings.Contains(q.Reason, "watcher failed") {
		t.Fatalf("queue status=%s failed_stage=%s reason=%q", q.Status, q.FailedStage, q.Reason)
	}
	if q.Verified || q.BookID == nil {
		t.Fatalf("queue verified=%v book_id=%v", q.Verified, q.BookID)
	}
	_, total, _ := e.DB.ListHistory(ctx, store.HistoryFilter{EventType: "import_failed", BookID: q.BookID, Limit: 10})
	if total != 1 {
		t.Fatalf("import_failed history total=%d want 1", total)
	}
	if _, err := e.DB.GetFileByPath(ctx, fr.libraryPath); err == nil {
		t.Fatal("file row created after ingest failure")
	}
}

func TestSearchMissingLocalBackendStillSavesLibrary(t *testing.T) {
	e := newJobEnv(t)
	epub := goodEpubBytes(t)
	stub := httptest.NewServer(grabStubHandler(epub))
	t.Cleanup(stub.Close)
	e.Cfg.LibgenBase = stub.URL
	e.Cfg.LibgenFallback = stub.URL
	ctx := context.Background()
	s := e.mkSeries(t, "Levon Cade", "Chuck Dixon", []string{"cade", "levon"}, nil)
	j := &store.Job{ID: 44, Name: "SearchMissing", SeriesID: &s.ID, Args: `{"grab":true,"limit":1}`}
	log := NewLogger(nil, "SearchMissing")
	res, err := handleSearchMissing(ctx, j, &e.Deps, log)
	if err != nil {
		t.Fatal(err)
	}
	m := res.(map[string]any)
	if m["imported"].(int) != 1 || m["errors"].(int) != 0 {
		t.Fatalf("result=%v", m)
	}
	items, _, err := e.DB.ListQueue(ctx, store.QueueFilter{Limit: 10})
	if err != nil || len(items) != 1 {
		t.Fatalf("queue items=%d err=%v", len(items), err)
	}
	q := items[0]
	want := filepath.Join(e.Cfg.LibraryDir, "Chuck Dixon", "Levon Cade",
		"Levon Cade 01 - Levon Cade Run - Chuck Dixon.epub")
	if q.Status != "completed" || !q.Verified || q.LibraryPath != want || q.LocalPath != want {
		t.Fatalf("queue status=%s verified=%v library=%q local=%q want %q",
			q.Status, q.Verified, q.LibraryPath, q.LocalPath, want)
	}
	if st, serr := os.Stat(want); serr != nil || st.Size() <= 5000 {
		t.Fatalf("local library file missing/small: st=%v err=%v", st, serr)
	}
	f, err := e.DB.GetFileByPath(ctx, want)
	if err != nil || !f.Verified || f.Format != "epub" {
		t.Fatalf("file=%+v err=%v", f, err)
	}
	if b, berr := e.DB.GetBook(ctx, *q.BookID); berr != nil || b.Status != "imported" {
		t.Fatalf("book=%+v err=%v", b, berr)
	}
	for _, et := range []string{"grabbed", "imported"} {
		_, total, herr := e.DB.ListHistory(ctx, store.HistoryFilter{EventType: et, BookID: q.BookID, Limit: 10})
		if herr != nil || total < 1 {
			t.Fatalf("history %s total=%d err=%v", et, total, herr)
		}
	}
}

var _ = httptest.NewServer
