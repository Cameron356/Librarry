package watch_test

import (
	"fmt"
	"html"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Cameron356/librarry/internal/config"
	"github.com/Cameron356/librarry/internal/queue"
	"github.com/Cameron356/librarry/internal/watch"
)

func makeSettings(t *testing.T, dir string, base string) *config.Settings {
	t.Helper()
	s := &config.Settings{
		Home: dir, Queue: filepath.Join(dir, "queue.json"), State: filepath.Join(dir, "state.json"),
		Work: filepath.Join(dir, "work"), Logs: filepath.Join(dir, "logs"), Lock: filepath.Join(dir, "run.lock"),
		Backend: "local", SeriesMap: "", LibraryDir: filepath.Join(dir, "library"),
		LibgenBase: base, LibgenFallback: base,
	}
	config.SetActive(s)
	return s
}

type row struct {
	title, author, lang, ext, md5, size string
}

func libgenServer(rows []row) *httptest.Server {
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var b strings.Builder
		b.WriteString("<html><body><table>")
		for i, rw := range rows {
			fmt.Fprintf(&b, `<tr><td><a href="edition.php?id=%d">%s</a></td><td>%s</td><td>x</td><td>2020</td><td>%s</td><td>x</td><td>%s</td><td>%s</td><td><a href="ads.php?md5=%s">dl</a></td></tr>`,
				i, html.EscapeString(rw.title), html.EscapeString(rw.author), html.EscapeString(rw.lang),
				rw.size, rw.ext, rw.md5)
		}
		b.WriteString("</table></body></html>")
		w.Write([]byte(b.String()))
	}))
}

func TestAddListRemove(t *testing.T) {
	td := t.TempDir()
	s := makeSettings(t, td, "http://127.0.0.1:1")
	e, err := watch.AddWatch(s, "Levon Cade", "Chuck Dixon", nil, 12, "")
	if err != nil {
		t.Fatal(err)
	}
	if e["last_num"] != 12 {
		t.Fatalf("last_num=%v", e["last_num"])
	}
	if !strings.Contains(strings.Join(toStrings(e["match"]), ","), "levon") {
		t.Fatalf("match=%v", e["match"])
	}
	wl := watch.LoadWatchlist(s)
	if len(wl) != 1 {
		t.Fatalf("len=%d", len(wl))
	}
	if _, err := watch.AddWatch(s, "Levon Cade", "Chuck Dixon", "levon", 13, ""); err != nil {
		t.Fatal(err)
	}
	wl = watch.LoadWatchlist(s)
	if len(wl) != 1 || wl[0]["last_num"] != 13 {
		t.Fatalf("update failed: %v", wl)
	}
	if n := watch.RemoveWatch(s, "levon cade"); n != 1 {
		t.Fatalf("removed=%d", n)
	}
	if len(watch.LoadWatchlist(s)) != 0 {
		t.Fatal("watchlist not empty")
	}
}

func toStrings(v any) []string {
	out := []string{}
	switch t := v.(type) {
	case []any:
		for _, x := range t {
			out = append(out, fmt.Sprintf("%v", x))
		}
	case []string:
		out = append(out, t...)
	}
	return out
}

func TestScanFindsNewVolumeAndSkipsOwned(t *testing.T) {
	rows := []row{
		{"Levon Cade 12 Levon's Kin - Chuck Dixon", "Dixon, Chuck", "English", "epub", strings.Repeat("a", 32), "320 kB"},
		{"Levon Cade 13 Levon's Creed - Chuck Dixon", "Chuck Dixon", "English", "epub", strings.Repeat("b", 32), "340 kB"},
		{"Levon's Creed (Levon Cade #13) - Chuck Dixon", "Chuck Dixon", "English", "epub", strings.Repeat("c", 32), "341 kB"},
		{"Some Unrelated Book about a Cade", "Chuck Dixon", "English", "epub", strings.Repeat("d", 32), "1 MB"},
	}
	srv := libgenServer(rows)
	defer srv.Close()
	td := t.TempDir()
	s := makeSettings(t, td, srv.URL)
	if _, err := watch.AddWatch(s, "Levon Cade", "Chuck Dixon", "levon", 12, ""); err != nil {
		t.Fatal(err)
	}
	if err := queue.SaveQueue(s.Queue, []queue.Item{
		{"series": "Levon Cade", "num": "12", "title": "Levon's Kin", "author": "Chuck Dixon", "query": ""},
	}); err != nil {
		t.Fatal(err)
	}
	res, err := watch.Scan(s, s.Queue, false, func(string) {}, 3)
	if err != nil {
		t.Fatal(err)
	}
	newList, _ := res["new"].([]any)
	if len(newList) != 1 {
		t.Fatalf("new=%v", res["new"])
	}
	rec := newList[0].(map[string]any)
	if !strings.Contains(fmt.Sprintf("%v", rec["row_title"]), "Creed") {
		t.Fatalf("row_title=%v", rec["row_title"])
	}
	if rec["status"] != "candidate" {
		t.Fatalf("status=%v", rec["status"])
	}
}

func TestScanCleanTitle(t *testing.T) {
	if got := watch.CleanTitle("Levon's Creed: A Vigilante Justice Thriller"); got != "Levon's Creed" {
		t.Fatalf("got %q", got)
	}
	if got := watch.CleanTitle("Levon's Home (Levon Cade Book 7)"); got != "Levon's Home" {
		t.Fatalf("got %q", got)
	}
}
