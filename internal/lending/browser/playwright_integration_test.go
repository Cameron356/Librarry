package browser

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	pw "github.com/mxschmitt/playwright-go"
)

// browserReady returns nil when the Playwright driver + chromium can launch.
// If they are not installed the integration tests skip so `go test ./...`
// passes on hosts without browsers.
func browserReady(t *testing.T) {
	t.Helper()
	if os.Getenv("LIBRARRY_SKIP_BROWSER_TESTS") == "1" {
		t.Skip("LIBRARRY_SKIP_BROWSER_TESTS=1")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
	defer cancel()
	if _, err := Check(ctx, CheckOptions{TimeoutSeconds: 30}); err != nil {
		if errors.Is(err, ErrBrowserUnavailable) {
			t.Skipf("playwright chromium not installed: %v", err)
		}
		t.Skipf("browser launch unavailable: %v", err)
	}
}

func TestIntegrationBrowserCheck(t *testing.T) {
	browserReady(t)
	ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
	defer cancel()
	ver, err := Check(ctx, CheckOptions{TimeoutSeconds: 30})
	if err != nil {
		t.Fatalf("Check: %v", err)
	}
	if strings.TrimSpace(ver) == "" {
		t.Fatal("empty browser version")
	}
}

func TestIntegrationXHRHookAndDiagnostics(t *testing.T) {
	browserReady(t)
	const wantHref = "https://fulfill.contentreserve.com/Test_978_1.acsm?Token=t&Signature=s"
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/card/c1/loan/t1/fulfill/ebook-epub-adobe" {
			w.Header().Set("Content-Type", "application/json")
			w.Write([]byte(`{"fulfill":{"href":"` + wantHref + `"}}`))
			return
		}
		w.Header().Set("Content-Type", "text/html")
		w.Write([]byte(`<!doctype html><html><body>
			<button id="epub" onclick="doIt()">EPUB</button>
			<script>
			function doIt() {
				var x = new XMLHttpRequest();
				x.open('POST', '/card/c1/loan/t1/fulfill/ebook-epub-adobe');
				x.send('{}');
			}
			</script></body></html>`))
	}))
	defer srv.Close()

	prof := filepath.Join(t.TempDir(), "libby-1")
	d := &Driver{Enabled: true, Headless: true, TimeoutSeconds: 20, ProfileDir: t.TempDir()}
	d.Now = func() time.Time { return time.Date(2027, 3, 4, 5, 6, 7, 0, time.UTC) }
	sess, err := d.launch(prof)
	if err != nil {
		t.Fatalf("launch: %v", err)
	}
	defer sess.close()
	deadline := time.Now().Add(15 * time.Second)
	if _, err := sess.page.Goto(srv.URL, pw.PageGotoOptions{}); err != nil {
		t.Fatalf("goto: %v", err)
	}
	if _, err := d.clickLabels(context.Background(), sess.page, []string{"EPUB"}, deadline); err != nil {
		t.Fatalf("click EPUB: %v", err)
	}
	var href string
	for time.Now().Before(deadline) {
		raw, rerr := d.readDL(sess.page)
		if rerr == nil {
			if h, ok := FulfillHrefFromDL(raw); ok {
				href = h
				break
			}
		}
		time.Sleep(100 * time.Millisecond)
	}
	if href != wantHref {
		raw, _ := d.readDL(sess.page)
		t.Fatalf("hook href=%q want %q dl=%s", href, wantHref, raw)
	}
	// Diagnostics screenshot is written 0600 under <base>/diagnostics.
	werr := d.maybeScreenshot(errors.New("boom"), sess.page, prof, "1")
	want := filepath.Join(filepath.Dir(prof), "diagnostics", "libby-1-20270304-050607.png")
	if !strings.Contains(werr.Error(), want) {
		t.Fatalf("wrapped err=%v want diagnostics %s", werr, want)
	}
	st, err := os.Stat(want)
	if err != nil {
		t.Fatalf("screenshot missing: %v", err)
	}
	if st.Size() == 0 {
		t.Fatal("empty screenshot")
	}
	if st.Mode().Perm()&0o077 != 0 {
		t.Fatalf("screenshot perms too open: %o", st.Mode().Perm())
	}
}

func TestIntegrationFetchHrefAndHostChecks(t *testing.T) {
	browserReady(t)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/ok.acsm":
			w.Write([]byte(`<?xml version="1.0"?><fulfillmentToken></fulfillmentToken>`))
		case "/html":
			w.Write([]byte(`<!doctype html><html><body>login</body></html>`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	d := &Driver{Enabled: true, TimeoutSeconds: 10}
	data, err := d.fetchHref(context.Background(), srv.URL+"/ok.acsm")
	if err != nil || !strings.Contains(string(data), "fulfillmentToken") {
		t.Fatalf("fetch ok: %q err=%v", data, err)
	}
	if _, err := d.fetchHref(context.Background(), srv.URL+"/html"); err == nil || !strings.Contains(err.Error(), "HTML") {
		t.Fatalf("html response should fail: %v", err)
	}
	if _, err := d.fetchHref(context.Background(), srv.URL+"/missing"); err == nil {
		t.Fatal("404 should fail")
	}
}
