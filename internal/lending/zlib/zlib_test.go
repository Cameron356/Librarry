package zlib

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Cameron356/librarry/internal/config"
	"github.com/Cameron356/librarry/internal/crypto"
	"github.com/Cameron356/librarry/internal/lending"
	"github.com/Cameron356/librarry/internal/store"
)

type zlibFixture struct {
	srv    *httptest.Server
	logins int
	dl     int
}

func newZlibFixture(t *testing.T) *zlibFixture {
	f := &zlibFixture{}
	f.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/" && r.Method == "GET":
			w.Header().Set("Content-Type", "text/html")
			fmt.Fprint(w, `<html><form><input type="hidden" name="csrf_token" value="tok-1"></form></html>`)
		case r.URL.Path == "/login" && r.Method == "POST":
			_ = r.ParseForm()
			f.logins++
			if r.FormValue("password") != "pw-good" {
				w.WriteHeader(401)
				fmt.Fprint(w, `<html>incorrect email or password</html>`)
				return
			}
			w.Header().Set("Content-Type", "text/html")
			fmt.Fprint(w, `<html>welcome</html>`)
		case strings.HasPrefix(r.URL.Path, "/s/"):
			w.Header().Set("Content-Type", "text/html")
			fmt.Fprint(w, `<html><div class="book-card">
				<a href="/book/123/the-book">link</a>
				<h3>The Book</h3><div class="authors">Chuck Dixon</div><span>epub</span>
			</div><div class="book-card">
				<a href="/book/456/other">link</a>
				<h3>Other Book</h3><div class="authors">Chuck Dixon</div><span>epub</span>
			</div></html>`)
		case r.URL.Path == "/dl/123":
			f.dl++
			w.Header().Set("Content-Type", "application/epub+zip")
			w.Header().Set("Content-Disposition", `attachment; filename="the-book.epub"`)
			fmt.Fprint(w, "EPUB-BYTES")
		case r.URL.Path == "/dl/429":
			w.WriteHeader(429)
			fmt.Fprint(w, "rate limited")
		default:
			w.WriteHeader(404)
		}
	}))
	t.Cleanup(f.srv.Close)
	return f
}

type zlibEnv struct {
	env  *lending.Env
	db   *store.DB
	cred *lending.Cred
	row  *store.Credential
	fix  *zlibFixture
}

func newZlibEnv(t *testing.T, fix *zlibFixture, password string) *zlibEnv {
	t.Helper()
	home := t.TempDir()
	dbPath := filepath.Join(home, "librarry.db")
	cfg := &config.Settings{Home: home, DatabasePath: dbPath, LibgenBase: "https://libgen.gl", LibgenFallback: "https://libgen.bz"}
	config.SetActive(cfg)
	ctx := context.Background()
	db, err := store.Open(ctx, dbPath)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	key, _ := crypto.LoadOrCreateKey(filepath.Join(home, "secret.key"))
	box, _ := crypto.NewBox(key)
	_ = db.SetSetting(ctx, "lending.zlib_base", fmt.Sprintf("%q", fix.srv.URL))
	_ = db.SetSetting(ctx, "zlib.daily_limit", "2")
	env := &lending.Env{DB: db, Cfg: cfg, Box: box, WorkDir: filepath.Join(home, "work")}
	secrets := map[string]any{"password": password}
	blob, _ := box.EncryptJSON(secrets)
	settings := map[string]any{"email": "reader@example.com"}
	sraw, _ := json.Marshal(settings)
	row := &store.Credential{Kind: "zlib_account", Label: "Zlib", Priority: 10, Enabled: true,
		Settings: string(sraw), SecretEnc: blob, SecretFields: `["password"]`}
	if err := db.CreateCredential(ctx, row); err != nil {
		t.Fatal(err)
	}
	cred, _ := env.NewCred(row)
	return &zlibEnv{env: env, db: db, cred: cred, row: row, fix: fix}
}

func TestZlibLoginSearchDownload(t *testing.T) {
	fix := newZlibFixture(t)
	ze := newZlibEnv(t, fix, "pw-good")
	ctx := context.Background()
	p := New(ze.env, ze.cred)
	res := p.Test(ctx, ze.cred)
	if !res.OK || res.Status != "ok" || res.Message != "logged in" {
		t.Fatalf("test=%+v", res)
	}
	if res.Quota == nil || res.Quota.Limit != 2 {
		t.Fatalf("quota=%+v", res.Quota)
	}
	if fix.logins != 1 {
		t.Fatalf("logins=%d", fix.logins)
	}
	if csrf := ""; csrf != "" {
		t.Fatal(csrf)
	}
	// Second call reuses the logged-in state.
	res2 := p.Test(ctx, ze.cred)
	if !res2.OK || fix.logins != 1 {
		t.Fatalf("relogin happened: logins=%d", fix.logins)
	}
	hits, err := p.Search(ctx, lending.Query{Title: "The Book", Author: "Chuck Dixon", Limit: 5})
	if err != nil {
		t.Fatal(err)
	}
	if len(hits) != 1 || hits[0].Title != "The Book" || hits[0].TitleID != "123" || hits[0].Format != "epub" || !hits[0].Available {
		t.Fatalf("hits=%+v", hits)
	}
	// Borrow is a pseudo-loan reserving quota; no quota increment yet.
	loan, err := p.Borrow(ctx, lending.BorrowRequest{TitleID: hits[0].TitleID})
	if err != nil {
		t.Fatalf("borrow: %v", err)
	}
	if loan.ExpiresAt != nil || loan.TitleID != "123" {
		t.Fatalf("loan=%+v", loan)
	}
	if used, _ := ze.db.QuotaForCredentialDay(ctx, ze.row.ID, "zlib", ze.env.Today()); used != 0 {
		t.Fatalf("quota incremented on borrow: %d", used)
	}
	art, err := p.Download(ctx, loan, lending.DownloadOptions{WorkDir: filepath.Join(ze.env.WorkDir, "dl")})
	if err != nil {
		t.Fatalf("download: %v", err)
	}
	if art.Kind != "epub" || art.File == "" {
		t.Fatalf("artifact=%+v", art)
	}
	if used, _ := ze.db.QuotaForCredentialDay(ctx, ze.row.ID, "zlib", ze.env.Today()); used != 1 {
		t.Fatalf("quota after download=%d want 1", used)
	}
	// 429 maps to quota_exhausted BorrowError.
	if _, err := p.Download(ctx, &lending.Loan{TitleID: "429", ExternalID: "429"}, lending.DownloadOptions{WorkDir: filepath.Join(ze.env.WorkDir, "dl2")}); err == nil {
		t.Fatal("expected quota error")
	} else if be, ok := err.(*lending.BorrowError); !ok || be.Code != "quota_exhausted" {
		t.Fatalf("download error=%v", err)
	}
	if err := p.Return(ctx, loan); err != nil {
		t.Fatal(err)
	}
	if _, err := p.Renew(ctx, loan, 14); err != lending.ErrUnsupported {
		t.Fatalf("renew=%v", err)
	}
	if _, err := p.Holds(ctx); err != lending.ErrUnsupported {
		t.Fatalf("holds=%v", err)
	}
}

func TestZlibBadLogin(t *testing.T) {
	fix := newZlibFixture(t)
	ze := newZlibEnv(t, fix, "pw-wrong")
	ctx := context.Background()
	p := New(ze.env, ze.cred)
	res := p.Test(ctx, ze.cred)
	if res.OK || res.Status != "login_failed" || res.Message != "wrong email or password" {
		t.Fatalf("res=%+v", res)
	}
}
