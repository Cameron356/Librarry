package ia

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

type iaFixture struct {
	srv         *httptest.Server
	xauthnFail  bool
	badLogin    bool
	csrfUsed    bool
	borrowCalls int
	returnCalls int
	lastForm    map[string]string
}

func newIAFixture(t *testing.T) *iaFixture {
	t.Helper()
	f := &iaFixture{}
	f.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		path := r.URL.Path
		switch {
		case path == "/services/xauthn/":
			_ = r.ParseForm()
			f.lastForm = map[string]string{"email": r.FormValue("email"), "password": r.FormValue("password")}
			if f.xauthnFail {
				w.WriteHeader(500)
				fmt.Fprint(w, `{"success":false,"message":"server error"}`)
				return
			}
			if f.badLogin || r.FormValue("password") != "pw-good" {
				fmt.Fprint(w, `{"success":false,"message":"bad_login"}`)
				return
			}
			fmt.Fprint(w, `{"success":true,"values":{"screenname":"reader","cookies":{"logged-in-user":"reader","logged-in-sig":"sig"}}}`)
		case path == "/services/csrf-token":
			fmt.Fprint(w, `{"value":{"token":"csrf123"}}`)
		case path == "/services/account/login/":
			if r.Header.Get("X-Csrf-Token") != "csrf123" {
				w.WriteHeader(403)
				fmt.Fprint(w, `{"success":false}`)
				return
			}
			f.csrfUsed = true
			http.SetCookie(w, &http.Cookie{Name: "logged-in-user", Value: "reader", Path: "/"})
			fmt.Fprint(w, `{"success":true}`)
		case path == "/search.json":
			fmt.Fprint(w, `{"docs":[
			  {"title":"The Book","author_name":["Chuck Dixon"],"first_publish_year":2011,"ebook_access":"borrowable","ia":["scan-print","scan-in"],"isbn":["9780000000002"]},
			  {"title":"Unborrowable","author_name":["Chuck Dixon"],"ebook_access":"printdisabled","ia":["scan-print2"]}
			]}`)
		case path == "/metadata/scan-in":
			fmt.Fprint(w, `{"metadata":{"title":"The Book","creator":"Chuck Dixon","collection":["inlibrary","printdisabled"]}}`)
		case path == "/metadata/scan-print":
			fmt.Fprint(w, `{"metadata":{"title":"The Book","creator":"Chuck Dixon","collection":["printdisabled"]}}`)
		case path == "/metadata/scan-print2":
			fmt.Fprint(w, `{"metadata":{"title":"Unborrowable","creator":"Chuck Dixon","collection":["printdisabled"]}}`)
		case path == "/services/loans/loan/" && r.Method == http.MethodPost && r.FormValue("action") == "return_loan":
			f.returnCalls++
			fmt.Fprint(w, `{"success":true}`)
		case path == "/services/loans/loan/" && r.Method == http.MethodPost:
			f.borrowCalls++
			if r.URL.Query().Get("identifier") == "unavailable" {
				fmt.Fprint(w, `{"success":false,"error":"This book is not available to borrow at this time"}`)
				return
			}
			fmt.Fprint(w, `{"success":true}`)
		case path == "/services/loans/loan/" && r.Method == http.MethodGet:
			fmt.Fprint(w, `{"encryption":{"user_key":{"text_hint":"The passphrase is the account email"}},"rights":{"end":"2027-01-14T00:00:00Z"},"id":"scan-in"}`)
		case path == "/download/scan-in/scan-in_lcp.epub":
			w.Header().Set("Content-Type", "application/epub+zip")
			fmt.Fprint(w, "LCP-EPUB-BYTES")
		default:
			w.WriteHeader(404)
			fmt.Fprint(w, `{"error":"not found"}`)
		}
	}))
	t.Cleanup(f.srv.Close)
	return f
}

type iaEnv struct {
	env  *lending.Env
	db   *store.DB
	cred *lending.Cred
	row  *store.Credential
	lcp  *lending.FakeLCP
	fix  *iaFixture
}

func newIAEnv(t *testing.T, fix *iaFixture, email, password string) *iaEnv {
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
	_ = db.SetSetting(ctx, "lending.ia_base", fmt.Sprintf("%q", fix.srv.URL))
	_ = db.SetSetting(ctx, "lending.openlibrary_base", fmt.Sprintf("%q", fix.srv.URL))
	lcp := &lending.FakeLCP{}
	env := &lending.Env{DB: db, Cfg: cfg, Box: box, WorkDir: filepath.Join(home, "work"), LCP: lcp}
	secrets := map[string]any{"password": password}
	blob, _ := box.EncryptJSON(secrets)
	settings := map[string]any{"username": email}
	sraw, _ := json.Marshal(settings)
	row := &store.Credential{Kind: "ia_account", Label: "IA — Cameron", Priority: 10, Enabled: true,
		Settings: string(sraw), SecretEnc: blob, SecretFields: `["password"]`,
		SecretMask: lending.MaskValue("ia_account", settings, secrets)}
	if err := db.CreateCredential(ctx, row); err != nil {
		t.Fatal(err)
	}
	cred, err := env.NewCred(row)
	if err != nil {
		t.Fatal(err)
	}
	return &iaEnv{env: env, db: db, cred: cred, row: row, lcp: lcp, fix: fix}
}

func TestIALoginAndTestResult(t *testing.T) {
	fix := newIAFixture(t)
	ie := newIAEnv(t, fix, "Reader@Example.com", "pw-good")
	ctx := context.Background()
	p := New(ie.env, ie.cred)
	res := p.Test(ctx, ie.cred)
	if !res.OK || res.Status != "ok" {
		t.Fatalf("test result=%+v", res)
	}
	if res.Details["screenname"] != "reader" {
		t.Fatalf("details=%v", res.Details)
	}
	if res.Quota == nil || res.Quota.Limit != 0 {
		t.Fatalf("quota=%+v", res.Quota)
	}
	if fix.lastForm["email"] != "Reader@Example.com" {
		t.Fatalf("login form=%v", fix.lastForm)
	}
	if fix.borrowCalls != 0 {
		t.Fatal("test must never borrow")
	}
	// Wrong password → login_failed "wrong email or password".
	bad := newIAEnv(t, fix, "reader@example.com", "pw-wrong")
	pbad := New(bad.env, bad.cred)
	res2 := pbad.Test(ctx, bad.cred)
	if res2.OK || res2.Status != "login_failed" || res2.Message != "wrong email or password" {
		t.Fatalf("bad login result=%+v", res2)
	}
}

func TestIACSRFFallback(t *testing.T) {
	fix := newIAFixture(t)
	fix.xauthnFail = true
	ie := newIAEnv(t, fix, "reader@example.com", "pw-good")
	ctx := context.Background()
	p := New(ie.env, ie.cred)
	if err := p.Login(ctx); err != nil {
		t.Fatalf("csrf fallback login: %v", err)
	}
	if !fix.csrfUsed {
		t.Fatal("csrf login path not used")
	}
}

func TestIASearchFiltersPrintDisabled(t *testing.T) {
	fix := newIAFixture(t)
	ie := newIAEnv(t, fix, "reader@example.com", "pw-good")
	ctx := context.Background()
	p := New(ie.env, ie.cred)
	hits, err := p.Search(ctx, lending.Query{Title: "The Book", Author: "Chuck Dixon", Limit: 10})
	if err != nil {
		t.Fatal(err)
	}
	if len(hits) != 1 {
		t.Fatalf("hits=%+v", hits)
	}
	h := hits[0]
	if h.TitleID != "scan-in" || h.Format != "lcp_epub" || !h.Available || h.Title != "The Book" || h.Author != "Chuck Dixon" {
		t.Fatalf("holding=%+v", h)
	}
	if len(h.Formats) != 2 || h.Formats[0] != "lcp_epub" {
		t.Fatalf("formats=%v", h.Formats)
	}
}

func TestIABorrowDownloadDecryptReturn(t *testing.T) {
	fix := newIAFixture(t)
	ie := newIAEnv(t, fix, "Reader@Example.com", "pw-good")
	ctx := context.Background()
	p := New(ie.env, ie.cred)
	loan, err := p.Borrow(ctx, lending.BorrowRequest{TitleID: "scan-in", Format: "lcp_epub"})
	if err != nil {
		t.Fatalf("borrow: %v", err)
	}
	if loan.ExternalID != "scan-in" || loan.ExpiresAt == nil || loan.ExpiresAt.Month() != 1 || loan.ExpiresAt.Day() != 14 {
		t.Fatalf("loan=%+v", loan)
	}
	art, err := p.Download(ctx, loan, lending.DownloadOptions{WorkDir: filepath.Join(ie.env.WorkDir, "loan-1")})
	if err != nil {
		t.Fatalf("download: %v", err)
	}
	if art.Kind != "epub" || art.Filename == "" {
		t.Fatalf("artifact=%+v", art)
	}
	// Fake LCP unlocker was invoked with the lowercased email passphrase and licence bytes.
	if ie.lcp.PassLen != len("reader@example.com") {
		t.Fatalf("passphrase length=%d", ie.lcp.PassLen)
	}
	if ie.lcp.Hint != "reader@example.com" {
		t.Fatalf("passphrase hint=%q", ie.lcp.Hint)
	}
	if !strings.Contains(string(ie.lcp.License), "encryption") {
		t.Fatalf("license bytes passed=%q", ie.lcp.License)
	}
	if ie.lcp.Epub == "" || !strings.HasSuffix(ie.lcp.Epub, "scan-in_lcp.epub") {
		t.Fatalf("epub path=%q", ie.lcp.Epub)
	}
	// Unavailable borrow maps to BorrowError not_available.
	if _, err := p.Borrow(ctx, lending.BorrowRequest{TitleID: "unavailable"}); err == nil {
		t.Fatal("expected borrow refusal")
	} else if be, ok := err.(*lending.BorrowError); !ok || be.Code != "not_available" {
		t.Fatalf("borrow error=%v", err)
	}
	if err := p.Return(ctx, loan); err != nil {
		t.Fatalf("return: %v", err)
	}
	if fix.returnCalls != 1 {
		t.Fatalf("return calls=%d", fix.returnCalls)
	}
	if _, err := p.Renew(ctx, loan, 14); err != lending.ErrUnsupported {
		t.Fatalf("renew err=%v", err)
	}
	if _, err := p.Holds(ctx); err != lending.ErrUnsupported {
		t.Fatalf("holds err=%v", err)
	}
}

func TestIAQuotaReadsUsage(t *testing.T) {
	fix := newIAFixture(t)
	ie := newIAEnv(t, fix, "reader@example.com", "pw-good")
	ctx := context.Background()
	p := New(ie.env, ie.cred)
	if _, err := ie.db.AddQuotaUsage(ctx, ie.row.ID, "ia", ie.env.Today(), 1, 0); err != nil {
		t.Fatal(err)
	}
	q, err := p.Quota(ctx)
	if err != nil || q.Used != 1 || q.Limit != 0 {
		t.Fatalf("quota=%+v err=%v", q, err)
	}
}
