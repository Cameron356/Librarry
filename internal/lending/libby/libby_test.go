package libby

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/Cameron356/librarry/internal/config"
	"github.com/Cameron356/librarry/internal/crypto"
	"github.com/Cameron356/librarry/internal/lending"
	"github.com/Cameron356/librarry/internal/store"
)

type libbyFixture struct {
	mu            sync.Mutex
	srv           *httptest.Server
	linked        bool
	linkBodies    []map[string]any
	hrefFetches   int
	syncCalls     int
	linkStatus    int
	linkIls       string
	borrowCalls   int
	renewCalls    int
	returnCalls   int
	holdCalls     int
	cancelCalls   int
	fulfillStatus int
	syncLoans     []map[string]any
	syncHolds     []map[string]any
}

func newLibbyFixture(t *testing.T) *libbyFixture {
	t.Helper()
	f := &libbyFixture{linkStatus: 200, fulfillStatus: 200}
	f.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		defer f.mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		path := r.URL.Path
		switch {
		case path == "/v2/libraries/pplc" || path == "/v2/libraries/pinellas":
			fmt.Fprint(w, `{"id":"pplc","preferredKey":"pplc","fulfillmentId":"pinellas","websiteId":235,"name":"Pinellas Public Library Cooperative","isConsortium":true}`)
		case path == "/v2/libraries/dod":
			fmt.Fprint(w, `{"id":"dod","preferredKey":"dod","fulfillmentId":"dod","websiteId":340536,"name":"Department of Defense","isConsortium":true}`)
		case strings.HasPrefix(path, "/v2/libraries/clearwater"):
			w.WriteHeader(404)
			fmt.Fprint(w, `{"error":"not found"}`)
		case path == "/v2/libraries/pplc/media":
			fmt.Fprint(w, `{"totalItems":4,"items":[
			  {"id":"10042808","title":"The Book","subtitle":"A Novel","series":"Levy","seriesNumber":"3","isAvailable":true,"isHoldable":true,"isOwned":false,"holdsCount":2,"estimatedWaitDays":0,"publishDate":"2020-01-01","reserveId":"r1","isbn":"9780000000001","creators":[{"name":"Chuck Dixon","role":"Author"}],"formats":[{"id":"ebook-epub-adobe","name":"EPUB"},{"id":"ebook-epub-open","name":"EPUB open"}],"type":{"id":"ebook","name":"eBook"}},
			  {"id":"20000001","title":"Kindle Only","creators":[{"name":"Chuck Dixon","role":"Author"}],"formats":[{"id":"ebook-kindle","name":"Kindle"}],"type":{"id":"ebook","name":"eBook"}},
			  {"id":"20000002","title":"Checked Out","isAvailable":false,"isHoldable":true,"holdsCount":5,"estimatedWaitDays":42,"creators":[{"name":"Chuck Dixon","role":"Author"}],"formats":[{"id":"ebook-epub-adobe","name":"EPUB"}],"type":{"id":"ebook","name":"eBook"}}
			]}`)
		case path == "/chip":
			fmt.Fprint(w, `{"chip":"chip-uuid","identity":"jwt-token-abc"}`)
		case path == "/chip/sync":
			f.syncCalls++
			if r.Header.Get("Authorization") != "Bearer jwt-token-abc" {
				w.WriteHeader(401)
				fmt.Fprint(w, `{"result":"unauthorized"}`)
				return
			}
			cards := []any{}
			if f.linked {
				cards = append(cards, map[string]any{"id": "card-1", "name": "PPLC", "websiteId": 235})
			}
			fmt.Fprintf(w, `{"result":"synchronized","cards":%s,"loans":%s,"holds":%s,"stashes":{},"summary":{}}`,
				jsonRaw(cards), jsonRaw(f.syncLoans), jsonRaw(f.syncHolds))
		case path == "/auth/forms/235":
			fmt.Fprint(w, `{"forms":[
			  {"type":"Local","ilsName":"other","displayName":"Other ILS","local":{"username":{"enabled":true},"password":{"enabled":true}}},
			  {"type":"Local","ilsName":"pinellas","displayName":"Pinellas Public Library Cooperative","local":{"username":{"enabled":true},"password":{"enabled":true}}}
			],"captcha":{"key":"hcaptcha-key","enabled":true}}`)
		case path == "/auth/forms/340536":
			fmt.Fprint(w, `{"forms":[{"type":"External","ilsName":"dod","displayName":"DOD MWR Libraries"}],"captcha":{"key":"","enabled":false}}`)
		case strings.HasPrefix(path, "/auth/link/"):
			var body map[string]any
			_ = json.NewDecoder(r.Body).Decode(&body)
			f.linkBodies = append(f.linkBodies, body)
			if f.linkStatus != 200 {
				w.WriteHeader(f.linkStatus)
				fmt.Fprint(w, `{"result":"login_failed"}`)
				return
			}
			f.linkIls, _ = body["ils"].(string)
			f.linked = true
			fmt.Fprint(w, `{"result":"linked"}`)
		case path == "/card/card-1/loan/10042808" && r.Method == "POST":
			f.borrowCalls++
			fmt.Fprint(w, `{"id":"10042808","cardId":"card-1","type":{"id":"ebook-epub-adobe"},"formats":[{"id":"ebook-epub-adobe"}],"expires":"2027-01-21T20:00:00.000Z","isLockedIn":false}`)
		case path == "/card/card-1/loan/10042808" && r.Method == "PUT":
			f.renewCalls++
			fmt.Fprint(w, `{"id":"10042808","expires":"2027-02-11T20:00:00.000Z"}`)
		case path == "/card/card-1/loan/10042808" && r.Method == "DELETE":
			f.returnCalls++
			w.WriteHeader(204)
		case path == "/card/card-1/loan/notrenewable" && r.Method == "PUT":
			w.WriteHeader(409)
			fmt.Fprint(w, `{"result":"not_renewable"}`)
		case path == "/card/card-1/hold/777" && r.Method == "POST":
			f.holdCalls++
			fmt.Fprint(w, `{"id":"777","cardId":"card-1","titleId":"777","estimatedWaitDays":30}`)
		case path == "/card/card-1/hold/777" && r.Method == "DELETE":
			f.cancelCalls++
			w.WriteHeader(204)
		case path == "/card/card-1/loan/10042808/fulfill/ebook-epub-adobe" && r.Method == "POST":
			if r.Header.Get("Authorization") != "Bearer jwt-token-abc" {
				w.WriteHeader(401)
				fmt.Fprint(w, `{"result":"unauthorized"}`)
				return
			}
			fmt.Fprintf(w, `{"fulfill":{"href":"%s/acsm/one?token=abc"}}`, f.srv.URL)
		case path == "/card/card-1/loan/chipbound/fulfill/ebook-epub-adobe":
			w.WriteHeader(403)
			fmt.Fprint(w, `{"result":"missing_chip"}`)
		case path == "/acsm/one":
			f.hrefFetches++
			if f.hrefFetches > 1 {
				w.WriteHeader(500)
				fmt.Fprint(w, `{"result":"missing_chip"}`)
				return
			}
			w.Header().Set("Content-Type", "application/octet-stream")
			fmt.Fprint(w, "ACSM-DATA")
		default:
			w.WriteHeader(404)
			fmt.Fprint(w, `{"error":"unknown path `+path+`"}`)
		}
	}))
	t.Cleanup(f.srv.Close)
	return f
}

func jsonRaw(v any) string {
	b, _ := json.Marshal(v)
	return string(b)
}

type libbyEnv struct {
	env  *lending.Env
	db   *store.DB
	box  *crypto.Box
	cred *lending.Cred
	row  *store.Credential
	fix  *libbyFixture
}

func newLibbyEnv(t *testing.T, fix *libbyFixture, key string) *libbyEnv {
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
	keyBytes, _ := crypto.LoadOrCreateKey(filepath.Join(home, "secret.key"))
	box, _ := crypto.NewBox(keyBytes)
	_ = db.SetSetting(ctx, "libby.thunder_base", jsonRaw(fix.srv.URL))
	_ = db.SetSetting(ctx, "libby.sentry_base", jsonRaw(fix.srv.URL))
	env := &lending.Env{DB: db, Cfg: cfg, Box: box, WorkDir: filepath.Join(home, "work")}
	secrets := map[string]any{"username": "1234567890", "pin": "4321"}
	blob, _ := box.EncryptJSON(secrets)
	settings := map[string]any{"library_key": key}
	sraw, _ := json.Marshal(settings)
	row := &store.Credential{Kind: "libby_card", Label: "PPLC — Cameron", Priority: 10, Enabled: true,
		Settings: string(sraw), SecretEnc: blob, SecretFields: `["pin","username"]`,
		SecretMask: lending.MaskValue("libby_card", settings, secrets)}
	if err := db.CreateCredential(ctx, row); err != nil {
		t.Fatal(err)
	}
	cred, err := env.NewCred(row)
	if err != nil {
		t.Fatal(err)
	}
	return &libbyEnv{env: env, db: db, box: box, cred: cred, row: row, fix: fix}
}

func TestTestHappyPathStoresSessionAndReusesIt(t *testing.T) {
	fix := newLibbyFixture(t)
	le := newLibbyEnv(t, fix, "pplc")
	ctx := context.Background()
	p := New(le.env, le.cred)
	res := p.Test(ctx, le.cred)
	if !res.OK || res.Status != "ok" {
		t.Fatalf("test result=%+v", res)
	}
	if res.Message != "linked Pinellas Public Library Cooperative — card ••••7890" {
		t.Fatalf("message=%q", res.Message)
	}
	lib, _ := res.Details["library"].(map[string]any)
	if lib["name"] != "Pinellas Public Library Cooperative" || lib["website_id"].(int64) != 235 {
		t.Fatalf("details=%v", res.Details)
	}
	if res.Quota == nil || res.Quota.Limit != 10 || res.Quota.Day == "" {
		t.Fatalf("quota=%+v", res.Quota)
	}
	// Form selection picked ilsName=pinellas among two Local forms.
	if fix.linkIls != "pinellas" {
		t.Fatalf("link ils=%q", fix.linkIls)
	}
	// Body carried the card + pin (not asserted into logs; fixture only).
	if fix.linkBodies[0]["username"] != "1234567890" || fix.linkBodies[0]["password"] != "4321" {
		t.Fatalf("link body=%v", fix.linkBodies[0])
	}
	// Session row stores identity encrypted (never plaintext).
	srow, err := le.db.GetSession(ctx, le.row.ID)
	if err != nil {
		t.Fatalf("session row: %v", err)
	}
	if srow.CardID != "card-1" || srow.WebsiteID == nil || *srow.WebsiteID != 235 {
		t.Fatalf("session=%+v", srow)
	}
	if strings.Contains(string(srow.IdentityEnc), "jwt-token-abc") {
		t.Fatal("identity stored in plaintext")
	}
	if got := store.SessionIdentity(srow, le.box); got != "jwt-token-abc" {
		t.Fatalf("decrypted identity=%q", got)
	}
	// A second provider instance reuses the stored session (no new auth/link).
	cred2, _ := le.env.NewCred(le.row)
	if cred2.Session == nil || cred2.Session.CardID != "card-1" {
		t.Fatalf("session not loaded: %+v", cred2.Session)
	}
	p2 := New(le.env, cred2)
	linksBefore := len(fix.linkBodies)
	if res2 := p2.Test(ctx, cred2); !res2.OK {
		t.Fatalf("second test failed: %+v", res2)
	}
	if len(fix.linkBodies) != linksBefore {
		t.Fatalf("second test re-linked: %v", fix.linkBodies)
	}
	// Persisted settings.website_id / ils are auto-filled by the library lookup.
	rowAfter, _ := le.db.GetCredential(ctx, le.row.ID)
	if !strings.Contains(rowAfter.Settings, `"website_id":235`) || !strings.Contains(rowAfter.Settings, `"ils":"pinellas"`) {
		t.Fatalf("settings not auto-filled: %s", rowAfter.Settings)
	}
}

func TestTestClearwaterAliasAndUnknownKey(t *testing.T) {
	fix := newLibbyFixture(t)
	le := newLibbyEnv(t, fix, "clearwater")
	ctx := context.Background()
	p := New(le.env, le.cred)
	res := p.Test(ctx, le.cred)
	if !res.OK {
		t.Fatalf("clearwater alias should resolve via pinellas->pplc: %+v", res)
	}
	// Unknown key yields status error "unknown library key".
	le2 := newLibbyEnv(t, fix, "nowhere")
	p2 := New(le2.env, le2.cred)
	res2 := p2.Test(ctx, le2.cred)
	if res2.OK || res2.Status != "error" || !strings.Contains(res2.Message, "unknown library key") {
		t.Fatalf("unknown key result=%+v", res2)
	}
}

func TestTestLoginFailedOn401(t *testing.T) {
	fix := newLibbyFixture(t)
	fix.linkStatus = 401
	le := newLibbyEnv(t, fix, "pplc")
	ctx := context.Background()
	p := New(le.env, le.cred)
	res := p.Test(ctx, le.cred)
	if res.OK || res.Status != "login_failed" {
		t.Fatalf("result=%+v", res)
	}
	if res.Details["user_action_required"] != true {
		t.Fatalf("details=%v", res.Details)
	}
	if res.Message != "library rejected the card or PIN" {
		t.Fatalf("message=%q", res.Message)
	}
}

func TestExternalFormBrowserFallback(t *testing.T) {
	fix := newLibbyFixture(t)
	fix.linkStatus = 403
	le := newLibbyEnv(t, fix, "dod")
	ctx := context.Background()
	fb := &lending.FakeBrowser{Session: &lending.Session{CardID: "card-9", WebsiteID: 340536, Chip: "chip-uuid", Identity: "jwt-token-abc"}}
	le.env.Browser = fb
	p := New(le.env, le.cred)
	res := p.Test(ctx, le.cred)
	if !res.OK {
		t.Fatalf("browser fallback test should succeed: %+v", res)
	}
	if len(fb.Calls) == 0 || fb.Calls[0] != "AcquireLibby" {
		t.Fatalf("browser calls=%v", fb.Calls)
	}
	// External form was attempted via auth/link first, then browser.
	if fix.linkBodies[0]["ils"] != "dod" {
		t.Fatalf("link body=%v", fix.linkBodies[0])
	}
	// Without a browser → login_failed + user_action_required.
	le2 := newLibbyEnv(t, fix, "dod")
	le2.env.Browser = nil
	p2 := New(le2.env, le2.cred)
	res2 := p2.Test(ctx, le2.cred)
	if res2.OK || res2.Status != "login_failed" || res2.Details["user_action_required"] != true {
		t.Fatalf("no-browser result=%+v", res2)
	}
}

func linkedProvider(t *testing.T, fix *libbyFixture) (*libbyEnv, *Provider) {
	t.Helper()
	fix.linkStatus = 200
	le := newLibbyEnv(t, fix, "pplc")
	ctx := context.Background()
	p := New(le.env, le.cred)
	if _, err := p.link(ctx); err != nil {
		t.Fatalf("link: %v", err)
	}
	return le, p
}

func TestBorrowRenewReturnHold(t *testing.T) {
	fix := newLibbyFixture(t)
	_, p := linkedProvider(t, fix)
	ctx := context.Background()
	loan, err := p.Borrow(ctx, lending.BorrowRequest{TitleID: "10042808", Format: "ebook-epub-adobe", Days: 21})
	if err != nil {
		t.Fatalf("borrow: %v", err)
	}
	if loan.CardID != "card-1" || loan.ExpiresAt == nil || loan.TitleID != "10042808" {
		t.Fatalf("loan=%+v", loan)
	}
	if fix.borrowCalls != 1 {
		t.Fatalf("borrow calls=%d", fix.borrowCalls)
	}
	renewed, err := p.Renew(ctx, loan, 14)
	if err != nil {
		t.Fatalf("renew: %v", err)
	}
	if renewed.ExpiresAt == nil || renewed.ExpiresAt.Month() != 2 {
		t.Fatalf("renewed=%+v", renewed)
	}
	if _, err := p.Renew(ctx, &lending.Loan{CardID: "card-1", TitleID: "notrenewable", Format: "ebook-epub-adobe"}, 14); err == nil {
		t.Fatal("expected renewal refusal")
	}
	if err := p.Return(ctx, loan); err != nil {
		t.Fatalf("return: %v", err)
	}
	if fix.returnCalls != 1 {
		t.Fatalf("return calls=%d", fix.returnCalls)
	}
	hold, err := p.PlaceHold(ctx, "777", "ebook-epub-adobe")
	if err != nil {
		t.Fatalf("hold: %v", err)
	}
	if hold.HoldID != "777" || hold.State != "waiting" || hold.WaitDays != 30 {
		t.Fatalf("hold=%+v", hold)
	}
	if err := p.CancelHold(ctx, hold); err != nil {
		t.Fatalf("cancel hold: %v", err)
	}
	if fix.cancelCalls != 1 {
		t.Fatalf("cancel calls=%d", fix.cancelCalls)
	}
}

func TestSearchMappingAndFormatPreference(t *testing.T) {
	fix := newLibbyFixture(t)
	le := newLibbyEnv(t, fix, "pplc")
	ctx := context.Background()
	p := New(le.env, le.cred)
	hits, err := p.Search(ctx, lending.Query{Title: "The Book", Author: "Chuck Dixon", Limit: 10})
	if err != nil {
		t.Fatal(err)
	}
	if len(hits) != 2 {
		t.Fatalf("hits=%d: %+v", len(hits), hits)
	}
	first := hits[0]
	if first.Format != "ebook-epub-open" || len(first.Formats) != 2 {
		t.Fatalf("format preference wrong: %+v", first)
	}
	if first.TitleID != "10042808" || first.Author != "Chuck Dixon" || first.SeriesIndex != "3" || !first.Available || !first.Holdable {
		t.Fatalf("mapping wrong: %+v", first)
	}
	second := hits[1]
	if second.Available || !second.Holdable || second.WaitDays != 42 || second.Holds != 5 || second.Format != "ebook-epub-adobe" {
		t.Fatalf("second=%+v", second)
	}
	// Kindle-only title skipped entirely.
	for _, h := range hits {
		if h.TitleID == "20000001" {
			t.Fatal("kindle-only title must be skipped")
		}
	}
}

func TestSyncMapsLoansAndHolds(t *testing.T) {
	fix := newLibbyFixture(t)
	fix.syncLoans = []map[string]any{{
		"id": "10042808", "cardId": "card-1", "type": map[string]any{"id": "ebook-epub-adobe"},
		"formats": []any{map[string]any{"id": "ebook-epub-adobe"}}, "expires": "2027-01-21T20:00:00.000Z",
	}}
	fix.syncHolds = []map[string]any{{
		"id": "h1", "cardId": "card-1", "titleId": "777", "title": "Held Book", "available": true,
		"estimatedWaitDays": 0,
	}}
	_, p := linkedProvider(t, fix)
	ctx := context.Background()
	state, err := p.Sync(ctx)
	if err != nil {
		t.Fatalf("sync: %v", err)
	}
	if len(state.Cards) != 1 || state.Cards[0].ID != "card-1" {
		t.Fatalf("cards=%+v", state.Cards)
	}
	if len(state.Loans) != 1 || state.Loans[0].TitleID != "10042808" || state.Loans[0].ExpiresAt == nil {
		t.Fatalf("loans=%+v", state.Loans)
	}
	if len(state.Holds) != 1 || state.Holds[0].State != "ready" || state.Holds[0].TitleID != "777" {
		t.Fatalf("holds=%+v", state.Holds)
	}
	holds, err := p.Holds(ctx)
	if err != nil || len(holds) != 1 || holds[0].State != "ready" {
		t.Fatalf("holds=%+v err=%v", holds, err)
	}
}

func TestDownloadACSMFetchesHrefOnce(t *testing.T) {
	fix := newLibbyFixture(t)
	le, p := linkedProvider(t, fix)
	ctx := context.Background()
	art, err := p.Download(ctx, &lending.Loan{TitleID: "10042808", CardID: "card-1", Title: "The Book", Author: "Chuck Dixon", Format: "ebook-epub-adobe"},
		lending.DownloadOptions{WorkDir: filepath.Join(le.env.WorkDir, "loan-1")})
	if err != nil {
		t.Fatalf("download: %v", err)
	}
	if art.Kind != "acsm" || art.Filename != "The Book - Chuck Dixon.acsm" {
		t.Fatalf("artifact=%+v", art)
	}
	data, _ := readFile(art.File)
	if string(data) != "ACSM-DATA" {
		t.Fatalf("acsm bytes=%q", data)
	}
	if fix.hrefFetches != 1 {
		t.Fatalf("href fetched %d times", fix.hrefFetches)
	}
	// A second download gets a new href; the old signed URL was never re-fetched.
	_, _ = p.Download(ctx, &lending.Loan{TitleID: "10042808", CardID: "card-1", Title: "The Book", Author: "Chuck Dixon", Format: "ebook-epub-adobe"},
		lending.DownloadOptions{WorkDir: filepath.Join(le.env.WorkDir, "loan-2")})
	if fix.hrefFetches != 2 {
		t.Fatalf("href fetches=%d want 2 (one per loan)", fix.hrefFetches)
	}
}

func TestDownloadMissingChipBrowserFallback(t *testing.T) {
	fix := newLibbyFixture(t)
	le, p := linkedProvider(t, fix)
	fb := &lending.FakeBrowser{ACSM: []byte("BROWSER-ACSM")}
	le.env.Browser = fb
	ctx := context.Background()
	art, err := p.Download(ctx, &lending.Loan{TitleID: "chipbound", CardID: "card-1", Title: "Chip Bound", Author: "A. Writer", Format: "ebook-epub-adobe"},
		lending.DownloadOptions{WorkDir: filepath.Join(le.env.WorkDir, "loan-3")})
	if err != nil {
		t.Fatalf("download: %v", err)
	}
	if art.Kind != "acsm" || art.Filename != "Chip Bound - A. Writer.acsm" {
		t.Fatalf("artifact=%+v", art)
	}
	data, _ := readFile(art.File)
	if string(data) != "BROWSER-ACSM" {
		t.Fatalf("bytes=%q", data)
	}
	if len(fb.Calls) == 0 || fb.Calls[0] != "DownloadLibbyACSM" {
		t.Fatalf("browser calls=%v", fb.Calls)
	}
	if fix.hrefFetches != 0 {
		t.Fatalf("href should not be fetched on missing_chip: %d", fix.hrefFetches)
	}
}

func readFile(path string) ([]byte, error) {
	return os.ReadFile(path)
}
