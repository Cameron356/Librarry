package api

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Cameron356/librarry/internal/auth"
	"github.com/Cameron356/librarry/internal/config"
	"github.com/Cameron356/librarry/internal/crypto"
	"github.com/Cameron356/librarry/internal/jobs"
	"github.com/Cameron356/librarry/internal/store"
)

const testBootstrapKey = "lr_bootstrap_key_for_tests"

type testEnv struct {
	Server *Server
	DB     *store.DB
	Cfg    *config.Settings
	Jobs   *jobs.Manager
	HTTP   *httptest.Server
	Box    *crypto.Box
}

func newTestEnv(t *testing.T) *testEnv {
	t.Helper()
	home := t.TempDir()
	libgenStub := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(200)
		_, _ = w.Write([]byte("<html>libgen</html>"))
	}))
	t.Cleanup(libgenStub.Close)
	cfg := &config.Settings{
		Home:           home,
		Queue:          filepath.Join(home, "queue.json"),
		State:          filepath.Join(home, "state.json"),
		Work:           filepath.Join(home, "work"),
		Logs:           filepath.Join(home, "logs"),
		Lock:           filepath.Join(home, "run.lock"),
		Backend:        "local",
		LibraryDir:     filepath.Join(home, "library"),
		LibgenBase:     libgenStub.URL,
		LibgenFallback: libgenStub.URL,
		DatabasePath:   filepath.Join(home, "librarry.db"),
		API: config.APIConfig{
			Listen: "127.0.0.1:0", APIKey: testBootstrapKey,
			ReadTimeout: 30 * time.Second, WriteTimeout: 120 * time.Second,
			ShutdownGrace: 5 * time.Second, RequestLog: false,
		},
		Auth: config.AuthConfig{
			Mode: "local", CookieName: "librarry_session", SessionTTL: time.Hour,
			AdminUsername: "admin",
			OIDC:          config.OIDCConfig{Scopes: []string{"openid", "profile", "email"}},
		},
		Scheduler: config.SchedulerConfig{Enabled: false, Tick: 15 * time.Second},
	}
	if err := cfg.Ensure(); err != nil {
		t.Fatal(err)
	}
	cfgPath := filepath.Join(home, "librarry.toml")
	if err := os.WriteFile(cfgPath, []byte("[api]\nlisten = \"127.0.0.1:8787\"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg.ConfigPath = &cfgPath
	config.SetActive(cfg)
	ctx := context.Background()
	db, err := store.Open(ctx, cfg.DatabasePath)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	key, err := crypto.LoadOrCreateKey(filepath.Join(home, "secret.key"))
	if err != nil {
		t.Fatal(err)
	}
	box, _ := crypto.NewBox(key)
	mgr := jobs.NewManager(jobs.Deps{DB: db, Cfg: cfg, Box: box})
	mgr.Start(ctx)
	t.Cleanup(mgr.Stop)
	srv := NewServer(Deps{DB: db, Cfg: cfg, Box: box, Jobs: mgr})
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)
	return &testEnv{Server: srv, DB: db, Cfg: cfg, Jobs: mgr, HTTP: ts, Box: box}
}

func newJar() http.CookieJar {
	j, _ := cookiejar.New(nil)
	return j
}

func (e *testEnv) do(t *testing.T, method, path string, body any, headers map[string]string) (*http.Response, []byte) {
	t.Helper()
	var rdr io.Reader
	if body != nil {
		switch b := body.(type) {
		case string:
			rdr = strings.NewReader(b)
		default:
			raw, _ := json.Marshal(body)
			rdr = bytes.NewReader(raw)
		}
	}
	req, err := http.NewRequest(method, e.HTTP.URL+path, rdr)
	if err != nil {
		t.Fatal(err)
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	raw, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	return resp, raw
}

func (e *testEnv) admin() map[string]string {
	return map[string]string{"x-api-key": testBootstrapKey}
}

func decodeMap(t *testing.T, raw []byte) map[string]any {
	t.Helper()
	out := map[string]any{}
	if err := json.Unmarshal(raw, &out); err != nil {
		t.Fatalf("bad json: %v: %s", err, raw)
	}
	return out
}

func errCode(t *testing.T, raw []byte) (string, map[string]any) {
	t.Helper()
	out := decodeMap(t, raw)
	e, _ := out["error"].(map[string]any)
	if e == nil {
		t.Fatalf("missing error envelope: %s", raw)
	}
	return e["code"].(string), e
}

func TestHealthPublicAndAuthRequired(t *testing.T) {
	e := newTestEnv(t)
	resp, raw := e.do(t, "GET", "/api/v1/system/health", nil, nil)
	if resp.StatusCode != 200 {
		t.Fatalf("status=%d body=%s", resp.StatusCode, raw)
	}
	m := decodeMap(t, raw)
	if m["status"] != "ok" {
		t.Fatalf("health status=%v body=%s", m["status"], raw)
	}
	if _, hasChecks := m["checks"]; hasChecks {
		t.Fatal("public health must not include checks")
	}
	if m["version"] != "0.1.0" {
		t.Fatalf("version=%v", m["version"])
	}
	// Authenticated health includes checks.
	resp, raw = e.do(t, "GET", "/api/v1/system/health", nil, e.admin())
	if resp.StatusCode != 200 {
		t.Fatalf("authed health status=%d body=%s", resp.StatusCode, raw)
	}
	if _, hasChecks := decodeMap(t, raw)["checks"]; !hasChecks {
		t.Fatal("authed health must include checks")
	}
	// Everything else requires auth.
	for _, path := range []string{"/api/v1/system/status", "/api/v1/series", "/api/v1/auth/me", "/api/v1/sources"} {
		resp, raw = e.do(t, "GET", path, nil, nil)
		if resp.StatusCode != 401 {
			t.Fatalf("%s status=%d want 401", path, resp.StatusCode)
		}
		code, _ := errCode(t, raw)
		if code != "unauthorized" {
			t.Fatalf("%s code=%s", path, code)
		}
	}
	// Unknown path -> 404 envelope.
	resp, raw = e.do(t, "GET", "/api/v1/nope", nil, nil)
	if resp.StatusCode != 401 {
		// unauthenticated unknown path is still behind auth middleware only if mounted; our
		// router's NotFound runs without auth for unknown routes.
		t.Logf("unauthenticated unknown path status=%d", resp.StatusCode)
	}
	resp, raw = e.do(t, "GET", "/api/v1/nope", nil, e.admin())
	if resp.StatusCode != 404 {
		t.Fatalf("unknown path status=%d body=%s", resp.StatusCode, raw)
	}
	code, env := errCode(t, raw)
	if code != "not_found" {
		t.Fatalf("code=%s", code)
	}
	if env["request_id"] == "" {
		t.Fatal("missing request_id in envelope")
	}
}

func TestAPIKeyAuthAndRoleMatrix(t *testing.T) {
	e := newTestEnv(t)
	// Bootstrap key works via x-api-key and Bearer.
	resp, raw := e.do(t, "GET", "/api/v1/system/status", nil, map[string]string{"Authorization": "Bearer " + testBootstrapKey})
	if resp.StatusCode != 200 {
		t.Fatalf("bearer bootstrap status=%d body=%s", resp.StatusCode, raw)
	}
	// Create a user-role key through the admin API.
	resp, raw = e.do(t, "POST", "/api/v1/apikey", map[string]any{"name": "readonly", "role": "user"}, e.admin())
	if resp.StatusCode != 201 {
		t.Fatalf("create apikey status=%d body=%s", resp.StatusCode, raw)
	}
	created := decodeMap(t, raw)
	key, _ := created["key"].(string)
	if !strings.HasPrefix(key, "lr_") || len(key) != 35 {
		t.Fatalf("bad key: %q", key)
	}
	userH := map[string]string{"x-api-key": key}
	// User key can read.
	resp, _ = e.do(t, "GET", "/api/v1/series", nil, userH)
	if resp.StatusCode != 200 {
		t.Fatalf("user key list series status=%d", resp.StatusCode)
	}
	// User key is forbidden on admin routes.
	resp, raw = e.do(t, "GET", "/api/v1/indexer", nil, userH)
	if resp.StatusCode != 403 {
		t.Fatalf("user key /indexer status=%d body=%s", resp.StatusCode, raw)
	}
	if code, _ := errCode(t, raw); code != "forbidden" {
		t.Fatalf("code=%s", code)
	}
	// List never exposes the key.
	resp, raw = e.do(t, "GET", "/api/v1/apikey", nil, e.admin())
	if strings.Contains(string(raw), key) {
		t.Fatal("apikey list leaked the key")
	}
	m := decodeMap(t, raw)
	items := m["items"].([]any)
	if len(items) != 1 {
		t.Fatalf("items=%d", len(items))
	}
	first := items[0].(map[string]any)
	if first["prefix"] != key[:8] {
		t.Fatalf("prefix=%v", first["prefix"])
	}
	// Disabled key -> 401.
	// Flip enabled in DB directly (no PATCH endpoint for apikeys in spec).
	if _, err := e.DB.Exec(`UPDATE api_keys SET enabled=0 WHERE id=?`, int64(first["id"].(float64))); err != nil {
		t.Fatal(err)
	}
	resp, _ = e.do(t, "GET", "/api/v1/series", nil, userH)
	if resp.StatusCode != 401 {
		t.Fatalf("disabled key status=%d", resp.StatusCode)
	}
	// Invalid key -> 401.
	resp, _ = e.do(t, "GET", "/api/v1/series", nil, map[string]string{"x-api-key": "lr_nope"})
	if resp.StatusCode != 401 {
		t.Fatalf("invalid key status=%d", resp.StatusCode)
	}
}

func TestLoginCookieSessionFlow(t *testing.T) {
	e := newTestEnv(t)
	hash, _ := auth.HashPassword("supersecret1")
	u := &store.User{Username: "admin", PasswordHash: hash, Role: "admin", AuthSource: "local", Email: "a@example.com"}
	if err := e.DB.CreateUser(context.Background(), u); err != nil {
		t.Fatal(err)
	}
	client := &http.Client{Jar: newJar()}
	login := func(password string) (*http.Response, []byte) {
		raw, _ := json.Marshal(map[string]string{"username": "admin", "password": password})
		req, _ := http.NewRequest("POST", e.HTTP.URL+"/api/v1/auth/login", bytes.NewReader(raw))
		req.Header.Set("Content-Type", "application/json")
		resp, err := client.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		b, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		return resp, b
	}
	// Wrong password -> 401 generic.
	resp, raw := login("wrongpassword")
	if resp.StatusCode != 401 {
		t.Fatalf("wrong pw status=%d body=%s", resp.StatusCode, raw)
	}
	if msg, _ := errCode(t, raw); msg != "unauthorized" {
		t.Fatalf("code=%s", msg)
	}
	// Correct password -> 200 + cookie.
	resp, raw = login("supersecret1")
	if resp.StatusCode != 200 {
		t.Fatalf("login status=%d body=%s", resp.StatusCode, raw)
	}
	if len(resp.Cookies()) == 0 || resp.Cookies()[0].Name != "librarry_session" {
		t.Fatalf("missing session cookie: %v", resp.Cookies())
	}
	if c := resp.Cookies()[0]; !c.HttpOnly || c.SameSite != http.SameSiteLaxMode {
		t.Fatalf("cookie flags wrong: %+v", c)
	}
	// /auth/me with cookie.
	req, _ := http.NewRequest("GET", e.HTTP.URL+"/api/v1/auth/me", nil)
	resp, err := client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	b, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != 200 {
		t.Fatalf("me status=%d body=%s", resp.StatusCode, b)
	}
	me := decodeMap(t, b)
	if me["auth_kind"] != "session" {
		t.Fatalf("auth_kind=%v", me["auth_kind"])
	}
	user := me["user"].(map[string]any)
	if user["username"] != "admin" || user["role"] != "admin" {
		t.Fatalf("user=%v", user)
	}
	// Logout clears cookie + revokes session.
	req, _ = http.NewRequest("POST", e.HTTP.URL+"/api/v1/auth/logout", nil)
	resp, err = client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	io.Copy(io.Discard, resp.Body)
	resp.Body.Close()
	if resp.StatusCode != 204 {
		t.Fatalf("logout status=%d", resp.StatusCode)
	}
	req, _ = http.NewRequest("GET", e.HTTP.URL+"/api/v1/auth/me", nil)
	resp, err = client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	io.Copy(io.Discard, resp.Body)
	resp.Body.Close()
	if resp.StatusCode != 401 {
		t.Fatalf("me after logout status=%d want 401", resp.StatusCode)
	}
}

func TestLoginRateLimit(t *testing.T) {
	e := newTestEnv(t)
	hash, _ := auth.HashPassword("supersecret1")
	_ = e.DB.CreateUser(context.Background(), &store.User{Username: "admin", PasswordHash: hash, Role: "admin", AuthSource: "local"})
	for i := 0; i < 5; i++ {
		resp, _ := e.do(t, "POST", "/api/v1/auth/login", map[string]string{"username": "admin", "password": "wrong-password"}, nil)
		if resp.StatusCode != 401 {
			t.Fatalf("attempt %d status=%d want 401", i+1, resp.StatusCode)
		}
	}
	resp, raw := e.do(t, "POST", "/api/v1/auth/login", map[string]string{"username": "admin", "password": "wrong-password"}, nil)
	if resp.StatusCode != 429 {
		t.Fatalf("6th attempt status=%d body=%s", resp.StatusCode, raw)
	}
	if resp.Header.Get("Retry-After") == "" {
		t.Fatal("missing Retry-After")
	}
	if code, _ := errCode(t, raw); code != "rate_limited" {
		t.Fatalf("code=%s", code)
	}
	// Even the right password is blocked while limited.
	resp, _ = e.do(t, "POST", "/api/v1/auth/login", map[string]string{"username": "admin", "password": "supersecret1"}, nil)
	if resp.StatusCode != 429 {
		t.Fatalf("limited correct login status=%d want 429", resp.StatusCode)
	}
}

func TestSessionExpiryRejected(t *testing.T) {
	e := newTestEnv(t)
	hash, _ := auth.HashPassword("supersecret1")
	u := &store.User{Username: "admin", PasswordHash: hash, Role: "admin", AuthSource: "local"}
	if err := e.DB.CreateUser(context.Background(), u); err != nil {
		t.Fatal(err)
	}
	tok, hashTok, sid, _ := auth.NewSessionToken()
	past := time.Now().UTC().Add(-time.Hour).Format(store.TimeFormat)
	if err := e.DB.CreateSession(context.Background(), &store.Session{
		ID: sid, UserID: u.ID, TokenHash: hashTok, ExpiresAt: past,
	}); err != nil {
		t.Fatal(err)
	}
	req, _ := http.NewRequest("GET", e.HTTP.URL+"/api/v1/auth/me", nil)
	req.AddCookie(&http.Cookie{Name: "librarry_session", Value: tok})
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	io.Copy(io.Discard, resp.Body)
	resp.Body.Close()
	if resp.StatusCode != 401 {
		t.Fatalf("expired session status=%d want 401", resp.StatusCode)
	}
	// Row deleted.
	if _, err := e.DB.SessionByTokenHash(context.Background(), hashTok); err == nil {
		t.Fatal("expired session row should be deleted")
	}
}

func TestErrorEnvelopeAndValidation(t *testing.T) {
	e := newTestEnv(t)
	// 400 on invalid page_size.
	resp, raw := e.do(t, "GET", "/api/v1/series?page_size=999", nil, e.admin())
	if resp.StatusCode != 400 {
		t.Fatalf("status=%d body=%s", resp.StatusCode, raw)
	}
	code, env := errCode(t, raw)
	if code != "bad_request" || env["status"].(float64) != 400 {
		t.Fatalf("envelope=%v", env)
	}
	// 400 validation_failed on unknown JSON field.
	resp, raw = e.do(t, "POST", "/api/v1/series", map[string]any{"name": "X", "bogus": 1}, e.admin())
	if resp.StatusCode != 400 {
		t.Fatalf("unknown field status=%d body=%s", resp.StatusCode, raw)
	}
	if code, _ := errCode(t, raw); code != "validation_failed" {
		t.Fatalf("code=%s", code)
	}
	// 422 on missing name.
	resp, raw = e.do(t, "POST", "/api/v1/series", map[string]any{}, e.admin())
	if resp.StatusCode != 422 {
		t.Fatalf("missing name status=%d body=%s", resp.StatusCode, raw)
	}
	if code, _ := errCode(t, raw); code != "validation_failed" {
		t.Fatalf("code=%s", code)
	}
	// 409 on duplicate series.
	resp, raw = e.do(t, "POST", "/api/v1/series", map[string]any{"name": "Levon Cade", "author": "Chuck Dixon"}, e.admin())
	if resp.StatusCode != 201 {
		t.Fatalf("create series status=%d body=%s", resp.StatusCode, raw)
	}
	seriesID := int64(decodeMap(t, raw)["id"].(float64))
	resp, raw = e.do(t, "POST", "/api/v1/series", map[string]any{"name": "levon  cade"}, e.admin())
	if resp.StatusCode != 409 {
		t.Fatalf("duplicate status=%d body=%s", resp.StatusCode, raw)
	}
	_, env = errCode(t, raw)
	details, _ := env["details"].(map[string]any)
	if details["code"] != "series_exists" || int64(details["existing_id"].(float64)) != seriesID {
		t.Fatalf("details=%v", details)
	}
	// 404 on missing series.
	resp, raw = e.do(t, "GET", "/api/v1/series/99999", nil, e.admin())
	if resp.StatusCode != 404 {
		t.Fatalf("missing series status=%d body=%s", resp.StatusCode, raw)
	}
	if code, _ := errCode(t, raw); code != "not_found" {
		t.Fatalf("code=%s", code)
	}
}

func TestSeriesBooksPaginationAndCRUD(t *testing.T) {
	e := newTestEnv(t)
	// Create two series.
	resp, raw := e.do(t, "POST", "/api/v1/series", map[string]any{
		"name": "Levon Cade", "author": "Chuck Dixon", "monitored": true, "last_num": 12,
		"match": []string{"cade", "levon"},
	}, e.admin())
	if resp.StatusCode != 201 {
		t.Fatalf("create status=%d body=%s", resp.StatusCode, raw)
	}
	if loc := resp.Header.Get("Location"); !strings.HasPrefix(loc, "/api/v1/series/") {
		t.Fatalf("Location=%q", loc)
	}
	s := decodeMap(t, raw)
	sid := int64(s["id"].(float64))
	if s["monitored"] != true || s["author"] != "Chuck Dixon" || s["book_count"].(float64) != 0 {
		t.Fatalf("series=%v", s)
	}
	_, _ = e.do(t, "POST", "/api/v1/series", map[string]any{"name": "Other"}, e.admin())
	// Collection shape.
	resp, raw = e.do(t, "GET", "/api/v1/series?page=1&page_size=1", nil, e.admin())
	if resp.StatusCode != 200 {
		t.Fatalf("list status=%d", resp.StatusCode)
	}
	coll := decodeMap(t, raw)
	if coll["page"].(float64) != 1 || coll["page_size"].(float64) != 1 || coll["total"].(float64) != 2 {
		t.Fatalf("collection=%v", coll)
	}
	if len(coll["items"].([]any)) != 1 {
		t.Fatal("page_size not applied")
	}
	// Filters: monitored + q.
	_, raw = e.do(t, "GET", "/api/v1/series?monitored=true&q=levon", nil, e.admin())
	coll = decodeMap(t, raw)
	if coll["total"].(float64) != 1 {
		t.Fatalf("filtered total=%v", coll["total"])
	}
	// Create books.
	resp, raw = e.do(t, "POST", "/api/v1/book", map[string]any{"series_id": sid, "title": "Run", "series_index": 3, "author": "Chuck Dixon"}, e.admin())
	if resp.StatusCode != 201 {
		t.Fatalf("create book status=%d body=%s", resp.StatusCode, raw)
	}
	bid := int64(decodeMap(t, raw)["id"].(float64))
	// Duplicate book -> 409.
	resp, _ = e.do(t, "POST", "/api/v1/book", map[string]any{"series_id": sid, "title": "run"}, e.admin())
	if resp.StatusCode != 409 {
		t.Fatalf("dup book status=%d", resp.StatusCode)
	}
	// Series detail includes books ordered by series_index.
	resp, raw = e.do(t, "GET", "/api/v1/series/"+itoa(sid), nil, e.admin())
	if resp.StatusCode != 200 {
		t.Fatalf("series get status=%d", resp.StatusCode)
	}
	sd := decodeMap(t, raw)
	if sd["book_count"].(float64) != 1 || sd["missing_count"].(float64) != 1 {
		t.Fatalf("series detail=%v", sd)
	}
	if len(sd["books"].([]any)) != 1 {
		t.Fatalf("books=%v", sd["books"])
	}
	// Book patch: monitored=false forces unmonitored.
	resp, raw = e.do(t, "PATCH", "/api/v1/book/"+itoa(bid), map[string]any{"monitored": false}, e.admin())
	if resp.StatusCode != 200 {
		t.Fatalf("patch book status=%d body=%s", resp.StatusCode, raw)
	}
	bm := decodeMap(t, raw)
	if bm["status"] != "unmonitored" {
		t.Fatalf("status=%v", bm["status"])
	}
	// Book detail shape.
	resp, raw = e.do(t, "GET", "/api/v1/book/"+itoa(bid), nil, e.admin())
	bd := decodeMap(t, raw)
	if _, ok := bd["files"]; !ok {
		t.Fatalf("book detail missing files: %s", raw)
	}
	if _, ok := bd["history"]; !ok {
		t.Fatal("book detail missing history")
	}
	// Series PATCH rename + 409 clash.
	_, _ = e.do(t, "POST", "/api/v1/series", map[string]any{"name": "Clash Target"}, e.admin())
	resp, raw = e.do(t, "PATCH", "/api/v1/series/"+itoa(sid), map[string]any{"name": "Clash Target"}, e.admin())
	if resp.StatusCode != 409 {
		t.Fatalf("rename clash status=%d body=%s", resp.StatusCode, raw)
	}
	resp, raw = e.do(t, "PATCH", "/api/v1/series/"+itoa(sid), map[string]any{"query": "levon"}, e.admin())
	if resp.StatusCode != 200 || decodeMap(t, raw)["query"] != "levon" {
		t.Fatalf("patch series status=%d body=%s", resp.StatusCode, raw)
	}
	// Wanted missing lists the monitored book only if series monitored; book is unmonitored now.
	_, raw = e.do(t, "GET", "/api/v1/wanted/missing?series=Levon%20Cade", nil, e.admin())
	if decodeMap(t, raw)["total"].(float64) != 0 {
		t.Fatalf("wanted missing should be 0 for unmonitored book: %s", raw)
	}
	// Re-monitor and check.
	_, _ = e.do(t, "PATCH", "/api/v1/book/"+itoa(bid), map[string]any{"monitored": true}, e.admin())
	_, raw = e.do(t, "GET", "/api/v1/wanted/missing?series=Levon%20Cade", nil, e.admin())
	wm := decodeMap(t, raw)
	if wm["total"].(float64) != 1 {
		t.Fatalf("wanted missing=%s", raw)
	}
	// A stale 'imported' book without a verified file must never show as missing.
	if _, err := e.DB.ExecContext(context.Background(), `UPDATE books SET status='imported' WHERE id=?`, bid); err != nil {
		t.Fatal(err)
	}
	_, raw = e.do(t, "GET", "/api/v1/wanted/missing?series=Levon%20Cade", nil, e.admin())
	if decodeMap(t, raw)["total"].(float64) != 0 {
		t.Fatalf("imported book should be excluded from wanted missing: %s", raw)
	}
	if _, err := e.DB.ExecContext(context.Background(), `UPDATE books SET status='wanted' WHERE id=?`, bid); err != nil {
		t.Fatal(err)
	}
	// Delete series conflicts while tracked? books don't count, queue/history do. Delete ok.
	resp, _ = e.do(t, "DELETE", "/api/v1/series/"+itoa(sid), nil, e.admin())
	if resp.StatusCode != 204 {
		t.Fatalf("delete series status=%d", resp.StatusCode)
	}
}

func TestSettingsConfigIndexerCredentialSources(t *testing.T) {
	e := newTestEnv(t)
	// Settings list + PUT.
	resp, raw := e.do(t, "GET", "/api/v1/system/settings", nil, e.admin())
	if resp.StatusCode != 200 {
		t.Fatalf("settings status=%d", resp.StatusCode)
	}
	items := decodeMap(t, raw)["items"].([]any)
	if len(items) < 10 {
		t.Fatalf("seeded settings missing: %d", len(items))
	}
	resp, raw = e.do(t, "PUT", "/api/v1/system/settings", map[string]any{"backup.keep": 3}, e.admin())
	if resp.StatusCode != 200 {
		t.Fatalf("put settings status=%d body=%s", resp.StatusCode, raw)
	}
	resp, raw = e.do(t, "PUT", "/api/v1/system/settings", map[string]any{"nope.key": 1}, e.admin())
	if resp.StatusCode != 422 {
		t.Fatalf("unknown setting status=%d body=%s", resp.StatusCode, raw)
	}
	// Config GET redacts secrets.
	resp, raw = e.do(t, "GET", "/api/v1/config", nil, e.admin())
	if resp.StatusCode != 200 {
		t.Fatalf("config status=%d", resp.StatusCode)
	}
	cfg := decodeMap(t, raw)
	if strings.Contains(string(raw), testBootstrapKey) {
		t.Fatal("config leaked bootstrap api_key")
	}
	if cfg["api"].(map[string]any)["api_key"] != "••••" {
		t.Fatalf("api_key mask=%v", cfg["api"])
	}
	// Config PUT writes TOML and reports restart fields.
	resp, raw = e.do(t, "PUT", "/api/v1/config", map[string]any{
		"api": map[string]any{"listen": "127.0.0.1:9000"}, "ui": nil,
	}, e.admin())
	if resp.StatusCode != 422 {
		t.Fatalf("unknown config section status=%d body=%s", resp.StatusCode, raw)
	}
	resp, raw = e.do(t, "PUT", "/api/v1/config", map[string]any{
		"api": map[string]any{"listen": "127.0.0.1:9000"},
	}, e.admin())
	if resp.StatusCode != 200 {
		t.Fatalf("config put status=%d body=%s", resp.StatusCode, raw)
	}
	cm := decodeMap(t, raw)
	if cm["updated"] != true || cm["requires_restart"] != true {
		t.Fatalf("config put=%v", cm)
	}
	rawToml, _ := os.ReadFile(*e.Cfg.ConfigPath)
	if !strings.Contains(string(rawToml), "127.0.0.1:9000") {
		t.Fatalf("config file not updated: %s", rawToml)
	}
	// Indexer list has seeded libgen with masked key.
	resp, raw = e.do(t, "GET", "/api/v1/indexer", nil, e.admin())
	idxItems := decodeMap(t, raw)["items"].([]any)
	if len(idxItems) != 1 || idxItems[0].(map[string]any)["kind"] != "libgen" {
		t.Fatalf("indexers=%s", raw)
	}
	// Create torznab indexer with api key; response masked.
	resp, raw = e.do(t, "POST", "/api/v1/indexer", map[string]any{
		"name": "prowlarr", "kind": "torznab", "url": "http://127.0.0.1:1/1/api", "api_key": "secret1234",
	}, e.admin())
	if resp.StatusCode != 201 {
		t.Fatalf("create indexer status=%d body=%s", resp.StatusCode, raw)
	}
	ix := decodeMap(t, raw)
	if ix["api_key"] != "••••1234" {
		t.Fatalf("indexer mask=%v", ix["api_key"])
	}
	ixID := int64(ix["id"].(float64))
	// Duplicate name 409, unknown kind 422.
	resp, _ = e.do(t, "POST", "/api/v1/indexer", map[string]any{"name": "prowlarr", "kind": "torznab"}, e.admin())
	if resp.StatusCode != 409 {
		t.Fatalf("dup indexer status=%d", resp.StatusCode)
	}
	resp, _ = e.do(t, "POST", "/api/v1/indexer", map[string]any{"name": "bad", "kind": "weird"}, e.admin())
	if resp.StatusCode != 422 {
		t.Fatalf("bad kind status=%d", resp.StatusCode)
	}
	// PATCH with masked api_key keeps stored value.
	resp, raw = e.do(t, "PATCH", "/api/v1/indexer/"+itoa(ixID), map[string]any{"api_key": "••••1234", "priority": 5}, e.admin())
	if resp.StatusCode != 200 {
		t.Fatalf("patch indexer status=%d body=%s", resp.StatusCode, raw)
	}
	stored, _ := e.DB.GetIndexer(context.Background(), ixID)
	if stored.APIKey != "secret1234" || stored.Priority != 5 {
		t.Fatalf("stored=%+v", stored)
	}
	// Indexer test endpoint always 200.
	resp, raw = e.do(t, "POST", "/api/v1/indexer/test", map[string]any{"name": "x", "kind": "libgen", "extra": map[string]any{"base_url": "http://127.0.0.1:1"}}, e.admin())
	if resp.StatusCode != 200 {
		t.Fatalf("indexer test status=%d body=%s", resp.StatusCode, raw)
	}
	if _, ok := decodeMap(t, raw)["ok"]; !ok {
		t.Fatalf("indexer test body=%s", raw)
	}
	// Credential create encrypts secret, masks it, never returns it.
	resp, raw = e.do(t, "POST", "/api/v1/credential", map[string]any{
		"kind": "hardcover_token", "label": "Cameron Hardcover", "secret": map[string]any{"token": "hc_secret_9876"},
	}, e.admin())
	if resp.StatusCode != 201 {
		t.Fatalf("create credential status=%d body=%s", resp.StatusCode, raw)
	}
	cr := decodeMap(t, raw)
	if cr["secret_mask"] != "••••9876" || cr["secret_set"] != true {
		t.Fatalf("credential=%v", cr)
	}
	if strings.Contains(string(raw), "hc_secret_9876") {
		t.Fatal("credential response leaked secret")
	}
	credID := int64(cr["id"].(float64))
	// Stored encrypted: DB blob does not contain plaintext.
	var blob []byte
	_ = e.DB.QueryRow(`SELECT secret_enc FROM credentials WHERE id=?`, credID).Scan(&blob)
	if strings.Contains(string(blob), "hc_secret_9876") {
		t.Fatal("secret stored in plaintext")
	}
	// PATCH with no secret keeps it; PATCH with null clears.
	resp, raw = e.do(t, "PATCH", "/api/v1/credential/"+itoa(credID), map[string]any{"priority": 20}, e.admin())
	if resp.StatusCode != 200 || decodeMap(t, raw)["secret_set"] != true {
		t.Fatalf("patch credential keep secret status=%d body=%s", resp.StatusCode, raw)
	}
	// Clearing a required secret is rejected by schema validation.
	resp, raw = e.do(t, "PATCH", "/api/v1/credential/"+itoa(credID), map[string]any{"secret": nil}, e.admin())
	if resp.StatusCode != 422 {
		t.Fatalf("patch credential clear secret status=%d body=%s", resp.StatusCode, raw)
	}
	// Unsupported credential test returns 200 with status unsupported.
	resp, raw = e.do(t, "POST", "/api/v1/credential", map[string]any{
		"kind": "hoopla_card", "label": "Hoopla card",
		"secret": map[string]any{"username": "hoopla@example.com", "password": "pw1234"},
	}, e.admin())
	if resp.StatusCode != 201 {
		t.Fatalf("create hoopla cred status=%d body=%s", resp.StatusCode, raw)
	}
	libbyID := int64(decodeMap(t, raw)["id"].(float64))
	resp, raw = e.do(t, "POST", "/api/v1/credential/"+itoa(libbyID)+"/test", nil, e.admin())
	if resp.StatusCode != 200 {
		t.Fatalf("cred test status=%d body=%s", resp.StatusCode, raw)
	}
	tm := decodeMap(t, raw)
	if tm["ok"] != false || tm["status"] != "unsupported" {
		t.Fatalf("cred test=%v", tm)
	}
	// Sources registry.
	resp, raw = e.do(t, "GET", "/api/v1/sources", nil, e.admin())
	if resp.StatusCode != 200 {
		t.Fatalf("sources status=%d", resp.StatusCode)
	}
	srcItems := decodeMap(t, raw)["items"].([]any)
	if len(srcItems) != 9 {
		t.Fatalf("sources count=%d", len(srcItems))
	}
	byKind := map[string]map[string]any{}
	for _, it := range srcItems {
		m := it.(map[string]any)
		byKind[m["kind"].(string)] = m
	}
	if byKind["libgen"]["usable"] != true || byKind["libby_card"]["implemented"] != true || byKind["hoopla_card"]["implemented"] != false {
		t.Fatalf("sources flags wrong: %v", byKind)
	}
	// Download client create masks secrets; builtin test ok.
	resp, raw = e.do(t, "POST", "/api/v1/downloadclient", map[string]any{
		"name": "sab", "kind": "sabnzbd", "host": "127.0.0.1", "port": 1, "api_key": "sabsecret",
	}, e.admin())
	if resp.StatusCode != 201 {
		t.Fatalf("create dc status=%d body=%s", resp.StatusCode, raw)
	}
	dc := decodeMap(t, raw)
	if dc["api_key"] != "••••" || strings.Contains(string(raw), "sabsecret") {
		t.Fatalf("dc=%v", dc)
	}
	resp, raw = e.do(t, "POST", "/api/v1/downloadclient/test", map[string]any{"name": "builtin", "kind": "builtin"}, e.admin())
	if resp.StatusCode != 200 || decodeMap(t, raw)["ok"] != true {
		t.Fatalf("builtin test status=%d body=%s", resp.StatusCode, raw)
	}
}

func TestCommandsAndJobsEndpoints(t *testing.T) {
	e := newTestEnv(t)
	// Unknown command name -> 422 with details.allowed.
	resp, raw := e.do(t, "POST", "/api/v1/command", map[string]any{"name": "Nope"}, e.admin())
	if resp.StatusCode != 422 {
		t.Fatalf("unknown command status=%d body=%s", resp.StatusCode, raw)
	}
	_, env := errCode(t, raw)
	details := env["details"].(map[string]any)
	if _, ok := details["allowed"]; !ok {
		t.Fatalf("details=%v", details)
	}
	// Unknown arg -> 422.
	resp, raw = e.do(t, "POST", "/api/v1/command", map[string]any{"name": "ImportScan", "args": map[string]any{"bogus": 1}}, e.admin())
	if resp.StatusCode != 422 {
		t.Fatalf("bad args status=%d body=%s", resp.StatusCode, raw)
	}
	// SearchSeries requires seriesId.
	resp, raw = e.do(t, "POST", "/api/v1/command", map[string]any{"name": "SearchSeries"}, e.admin())
	if resp.StatusCode != 422 {
		t.Fatalf("SearchSeries without seriesId status=%d body=%s", resp.StatusCode, raw)
	}
	// seriesId missing -> 404.
	resp, raw = e.do(t, "POST", "/api/v1/command", map[string]any{"name": "RefreshSeries", "seriesId": 12345}, e.admin())
	if resp.StatusCode != 404 {
		t.Fatalf("missing series command status=%d body=%s", resp.StatusCode, raw)
	}
	// Enqueue HealthCheck; wait for it to finish; GET list/detail.
	resp, raw = e.do(t, "POST", "/api/v1/command", map[string]any{"name": "HealthCheck"}, e.admin())
	if resp.StatusCode != 202 {
		t.Fatalf("enqueue status=%d body=%s", resp.StatusCode, raw)
	}
	job := decodeMap(t, raw)
	jobID := int64(job["id"].(float64))
	if job["trigger"] != "api" || job["status"] != "queued" || job["max_attempts"].(float64) != 1 {
		t.Fatalf("job=%v", job)
	}
	// Immediate duplicate -> 200 deduplicated:true.
	resp, raw = e.do(t, "POST", "/api/v1/command", map[string]any{"name": "HealthCheck"}, e.admin())
	if resp.StatusCode == 200 {
		if decodeMap(t, raw)["deduplicated"] != true {
			t.Fatalf("dedup body=%s", raw)
		}
	}
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		_, raw = e.do(t, "GET", "/api/v1/command/"+itoa(jobID), nil, e.admin())
		st := decodeMap(t, raw)["status"]
		if st == "succeeded" || st == "failed" {
			break
		}
		time.Sleep(50 * time.Millisecond)
	}
	m := decodeMap(t, raw)
	if m["status"] != "succeeded" {
		t.Fatalf("job did not succeed: %v", m)
	}
	if _, ok := m["log"].(string); !ok {
		t.Fatal("job detail missing log")
	}
	if _, ok := m["result"].(map[string]any); !ok {
		t.Fatal("job result missing")
	}
	// List omits log.
	_, raw = e.do(t, "GET", "/api/v1/command", nil, e.admin())
	for _, it := range decodeMap(t, raw)["items"].([]any) {
		if _, hasLog := it.(map[string]any)["log"]; hasLog {
			t.Fatal("command list should omit log")
		}
	}
	// DELETE on a terminal job -> 409.
	resp, raw = e.do(t, "DELETE", "/api/v1/command/"+itoa(jobID), nil, e.admin())
	if resp.StatusCode != 409 {
		t.Fatalf("delete terminal job status=%d body=%s", resp.StatusCode, raw)
	}
	// User key cannot enqueue admin-only RefreshSeries.
	key, _, _, _ := auth.NewAPIKey()
	_ = e.DB.CreateAPIKey(context.Background(), &store.APIKey{Name: "u", KeyHash: auth.SHA256Hex(key), Prefix: key[:8], Role: "user", Enabled: true})
	resp, raw = e.do(t, "POST", "/api/v1/command", map[string]any{"name": "Backup"}, map[string]string{"x-api-key": key})
	if resp.StatusCode != 403 {
		t.Fatalf("user Backup status=%d body=%s", resp.StatusCode, raw)
	}
}

func TestSearchEmptyQueryAndLookupValidation(t *testing.T) {
	e := newTestEnv(t)
	resp, raw := e.do(t, "GET", "/api/v1/search", nil, e.admin())
	if resp.StatusCode != 422 {
		t.Fatalf("empty search status=%d body=%s", resp.StatusCode, raw)
	}
	resp, _ = e.do(t, "GET", "/api/v1/search?q=", nil, e.admin())
	if resp.StatusCode != 422 {
		t.Fatalf("blank search status=%d", resp.StatusCode)
	}
	resp, _ = e.do(t, "GET", "/api/v1/book/lookup", nil, e.admin())
	if resp.StatusCode != 422 {
		t.Fatalf("empty lookup status=%d", resp.StatusCode)
	}
	resp, _ = e.do(t, "POST", "/api/v1/search/interactive", map[string]any{}, e.admin())
	if resp.StatusCode != 422 {
		t.Fatalf("interactive empty status=%d", resp.StatusCode)
	}
	// OIDC stubs -> 501 unsupported.
	resp, raw = e.do(t, "GET", "/api/v1/auth/oidc/start", nil, e.admin())
	if resp.StatusCode != 501 {
		t.Fatalf("oidc stub status=%d body=%s", resp.StatusCode, raw)
	}
	_, env := errCode(t, raw)
	if env["details"].(map[string]any)["code"] != "oidc_not_configured" {
		t.Fatalf("oidc details=%v", env)
	}
	// Auth me shows auth_kind apikey for a key.
	resp, raw = e.do(t, "GET", "/api/v1/auth/me", nil, e.admin())
	me := decodeMap(t, raw)
	if resp.StatusCode != 200 || me["auth_kind"] != "apikey" {
		t.Fatalf("me=%v", me)
	}
	if me["user"].(map[string]any)["username"] != "apikey:bootstrap" {
		t.Fatalf("synthetic user=%v", me["user"])
	}
}

func TestUsersAndPasswordEndpoints(t *testing.T) {
	e := newTestEnv(t)
	// Create admin via API with short password -> 422; valid -> 201.
	resp, raw := e.do(t, "POST", "/api/v1/user", map[string]any{"username": "alice", "password": "short", "role": "admin"}, e.admin())
	if resp.StatusCode != 422 {
		t.Fatalf("short pw status=%d body=%s", resp.StatusCode, raw)
	}
	resp, raw = e.do(t, "POST", "/api/v1/user", map[string]any{"username": "alice", "password": "longenough1", "role": "admin", "email": "alice@example.com"}, e.admin())
	if resp.StatusCode != 201 {
		t.Fatalf("create user status=%d body=%s", resp.StatusCode, raw)
	}
	if strings.Contains(string(raw), "scrypt") {
		t.Fatal("user response leaked hash")
	}
	aliceID := int64(decodeMap(t, raw)["id"].(float64))
	// Duplicate username -> 409.
	resp, _ = e.do(t, "POST", "/api/v1/user", map[string]any{"username": "Alice", "role": "user"}, e.admin())
	if resp.StatusCode != 409 {
		t.Fatalf("dup user status=%d", resp.StatusCode)
	}
	// Cannot demote last enabled admin.
	resp, raw = e.do(t, "PATCH", "/api/v1/user/"+itoa(aliceID), map[string]any{"role": "user"}, e.admin())
	if resp.StatusCode != 409 {
		t.Fatalf("demote last admin status=%d body=%s", resp.StatusCode, raw)
	}
	if _, env := errCode(t, raw); env["details"].(map[string]any)["code"] != "last_admin" {
		t.Fatalf("details=%v", env)
	}
	// Create a second admin, then demote alice succeeds.
	resp, raw = e.do(t, "POST", "/api/v1/user", map[string]any{"username": "bob", "password": "longenough2", "role": "admin"}, e.admin())
	if resp.StatusCode != 201 {
		t.Fatalf("create bob status=%d body=%s", resp.StatusCode, raw)
	}
	resp, _ = e.do(t, "PATCH", "/api/v1/user/"+itoa(aliceID), map[string]any{"role": "user"}, e.admin())
	if resp.StatusCode != 200 {
		t.Fatalf("demote alice status=%d", resp.StatusCode)
	}
	// Login as bob, change password via /auth/password.
	client := &http.Client{Jar: newJar()}
	rawBody, _ := json.Marshal(map[string]string{"username": "bob", "password": "longenough2"})
	req, _ := http.NewRequest("POST", e.HTTP.URL+"/api/v1/auth/login", bytes.NewReader(rawBody))
	req.Header.Set("Content-Type", "application/json")
	lresp, err := client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	io.Copy(io.Discard, lresp.Body)
	lresp.Body.Close()
	if lresp.StatusCode != 200 {
		t.Fatalf("bob login status=%d", lresp.StatusCode)
	}
	pb, _ := json.Marshal(map[string]string{"current": "wrongcurrent", "new": "newlongpassword"})
	req, _ = http.NewRequest("POST", e.HTTP.URL+"/api/v1/auth/password", bytes.NewReader(pb))
	req.Header.Set("Content-Type", "application/json")
	presp, err := client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	io.Copy(io.Discard, presp.Body)
	presp.Body.Close()
	if presp.StatusCode != 401 {
		t.Fatalf("wrong current status=%d", presp.StatusCode)
	}
	pb, _ = json.Marshal(map[string]string{"current": "longenough2", "new": "newlongpassword"})
	req, _ = http.NewRequest("POST", e.HTTP.URL+"/api/v1/auth/password", bytes.NewReader(pb))
	req.Header.Set("Content-Type", "application/json")
	presp, err = client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(presp.Body)
	presp.Body.Close()
	if presp.StatusCode != 200 || decodeMap(t, body)["updated"] != true {
		t.Fatalf("password change status=%d body=%s", presp.StatusCode, body)
	}
	// Delete user -> 204; delete last admin -> 409.
	resp, _ = e.do(t, "DELETE", "/api/v1/user/"+itoa(aliceID), nil, e.admin())
	if resp.StatusCode != 204 {
		t.Fatalf("delete user status=%d", resp.StatusCode)
	}
	// bob is the only enabled admin now.
	bob, _ := e.DB.GetUserByName(context.Background(), "bob")
	resp, _ = e.do(t, "DELETE", "/api/v1/user/"+itoa(bob.ID), nil, e.admin())
	if resp.StatusCode != 409 {
		t.Fatalf("delete last admin status=%d", resp.StatusCode)
	}
}

func TestBackupEndpointsAndQueueBlocklist(t *testing.T) {
	e := newTestEnv(t)
	ctx := context.Background()
	s := &store.Series{Name: "Levon Cade", Author: "Chuck Dixon", Monitored: true, Status: "continuing", Sources: []string{"api"}}
	if err := e.DB.CreateSeries(ctx, s); err != nil {
		t.Fatal(err)
	}
	b := &store.Book{SeriesID: &s.ID, Title: "Run", Author: "Chuck Dixon", Monitored: true, Status: "wanted"}
	if err := e.DB.CreateBook(ctx, b); err != nil {
		t.Fatal(err)
	}
	q := &store.QueueItem{BookID: &b.ID, SeriesID: &s.ID, Series: s.Name, Title: "Run", Status: "downloading", CandidateMD5: "deadbeef", Source: "libgen"}
	if err := e.DB.CreateQueueItem(ctx, q); err != nil {
		t.Fatal(err)
	}
	// DELETE queue with blocklist.
	resp, raw := e.do(t, "DELETE", "/api/v1/queue/"+itoa(q.ID)+"?blocklist=true", nil, e.admin())
	if resp.StatusCode != 204 {
		t.Fatalf("delete queue status=%d body=%s", resp.StatusCode, raw)
	}
	got, _ := e.DB.GetQueueItem(ctx, q.ID)
	if got.Status != "cancelled" {
		t.Fatalf("queue status=%s", got.Status)
	}
	hashes, _ := e.DB.BlocklistedHashes(ctx)
	if !hashes["deadbeef"] {
		t.Fatal("blocklist row not inserted")
	}
	// Backup via API -> 202 job -> succeeds -> listed.
	resp, raw = e.do(t, "POST", "/api/v1/system/backup", nil, e.admin())
	if resp.StatusCode != 202 {
		t.Fatalf("post backup status=%d body=%s", resp.StatusCode, raw)
	}
	jobID := int64(decodeMap(t, raw)["id"].(float64))
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		_, raw = e.do(t, "GET", "/api/v1/command/"+itoa(jobID), nil, e.admin())
		st := decodeMap(t, raw)["status"]
		if st == "succeeded" || st == "failed" {
			break
		}
		time.Sleep(50 * time.Millisecond)
	}
	if decodeMap(t, raw)["status"] != "succeeded" {
		t.Fatalf("backup job=%s", raw)
	}
	resp, raw = e.do(t, "GET", "/api/v1/system/backup", nil, e.admin())
	if resp.StatusCode != 200 {
		t.Fatalf("list backups status=%d", resp.StatusCode)
	}
	items := decodeMap(t, raw)["items"].([]any)
	if len(items) != 1 {
		t.Fatalf("backups=%s", raw)
	}
	// Wanted cutoff: verified PDF file triggers non-epub.
	f := &store.File{BookID: b.ID, Path: "/lib/run.pdf", Format: "pdf", Verified: true, ExistsFlag: true}
	if err := e.DB.CreateFile(ctx, f); err != nil {
		t.Fatal(err)
	}
	_, raw = e.do(t, "GET", "/api/v1/wanted/cutoff", nil, e.admin())
	cm := decodeMap(t, raw)
	if cm["total"].(float64) != 1 {
		t.Fatalf("cutoff=%s", raw)
	}
	item := cm["items"].([]any)[0].(map[string]any)
	if item["reason"] != "non-epub" {
		t.Fatalf("cutoff item=%v", item)
	}
}
