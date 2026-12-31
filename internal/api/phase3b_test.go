package api

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Cameron356/librarry/internal/lending"
	"github.com/Cameron356/librarry/internal/store"
)

type stubTester struct {
	res   lending.TestResult
	calls int
}

func (s *stubTester) TestCredential(ctx context.Context, c *lending.Cred) lending.TestResult {
	s.calls++
	return s.res
}

func overrideAPIFactory(t *testing.T, kind string, f lending.Factory) {
	t.Helper()
	orig := lending.FactoryFor(kind)
	lending.Register(kind, f)
	t.Cleanup(func() { lending.Register(kind, orig) })
}

func TestPhase3bCredentialValidationMaskingAndSources(t *testing.T) {
	e := newTestEnv(t)
	// Missing pin → 422 with field error.
	resp, raw := e.do(t, "POST", "/api/v1/credential", map[string]any{
		"kind": "libby_card", "label": "PPLC",
		"settings": map[string]any{"library_key": "pplc"},
		"secret":   map[string]any{"username": "1234567890"},
	}, e.admin())
	if resp.StatusCode != 422 {
		t.Fatalf("missing pin status=%d body=%s", resp.StatusCode, raw)
	}
	_, env := errCode(t, raw)
	details, _ := env["details"].(map[string]any)
	fields, _ := details["fields"].([]any)
	foundPin := false
	for _, f := range fields {
		fm := f.(map[string]any)
		if fm["field"] == "pin" && fm["code"] == "required" {
			foundPin = true
		}
	}
	if !foundPin {
		t.Fatalf("missing pin field error: %s", raw)
	}
	// Unknown secret key → 422 unknown_field.
	resp, raw = e.do(t, "POST", "/api/v1/credential", map[string]any{
		"kind": "libby_card", "label": "PPLC",
		"settings": map[string]any{"library_key": "pplc"},
		"secret":   map[string]any{"username": "1234567890", "pin": "4321", "bogus": "x"},
	}, e.admin())
	if resp.StatusCode != 422 || !strings.Contains(string(raw), "unknown_field") {
		t.Fatalf("unknown secret field status=%d body=%s", resp.StatusCode, raw)
	}
	// Valid libby card: settings normalised, secret_fields sorted, mask last4 of card.
	resp, raw = e.do(t, "POST", "/api/v1/credential", map[string]any{
		"kind": "libby_card", "label": "PPLC — Cameron",
		"settings": map[string]any{"library_key": " PPLC ", "loan_days": 14},
		"secret":   map[string]any{"username": "1234567890", "pin": "4321"},
		"priority": 10,
	}, e.admin())
	if resp.StatusCode != 201 {
		t.Fatalf("create libby status=%d body=%s", resp.StatusCode, raw)
	}
	if strings.Contains(string(raw), "1234567890") || strings.Contains(string(raw), "4321") {
		t.Fatalf("secret leaked in create response: %s", raw)
	}
	cr := decodeMap(t, raw)
	if cr["secret_mask"] != "••••7890" {
		t.Fatalf("mask=%v", cr["secret_mask"])
	}
	sf := cr["secret_fields"].([]any)
	if len(sf) != 2 || sf[0] != "pin" || sf[1] != "username" {
		t.Fatalf("secret_fields=%v", sf)
	}
	settings := cr["settings"].(map[string]any)
	if settings["library_key"] != "pplc" {
		t.Fatalf("library_key normalisation=%v", settings)
	}
	if cr["status"] != "unknown" {
		t.Fatalf("new credential status=%v", cr["status"])
	}
	libbyID := int64(cr["id"].(float64))

	// Legacy settings.username alias → encrypted secret, removed from settings.
	resp, raw = e.do(t, "POST", "/api/v1/credential", map[string]any{
		"kind": "libby_card", "label": "DoD MWR",
		"settings": map[string]any{"library_key": "dod", "username": "111122223333"},
		"secret":   map[string]any{"pin": "9999"},
	}, e.admin())
	if resp.StatusCode != 201 {
		t.Fatalf("legacy alias create status=%d body=%s", resp.StatusCode, raw)
	}
	cr2 := decodeMap(t, raw)
	if _, ok := cr2["settings"].(map[string]any)["username"]; ok {
		t.Fatalf("legacy username left in settings: %s", raw)
	}
	if cr2["secret_mask"] != "••••3333" {
		t.Fatalf("legacy mask=%v", cr2["secret_mask"])
	}
	sf2 := cr2["secret_fields"].([]any)
	if len(sf2) != 2 || sf2[0] != "pin" || sf2[1] != "username" {
		t.Fatalf("legacy secret_fields=%v", sf2)
	}

	// GET /credential never leaks secrets.
	resp, raw = e.do(t, "GET", "/api/v1/credential", nil, e.admin())
	if resp.StatusCode != 200 {
		t.Fatalf("list credentials=%d", resp.StatusCode)
	}
	if strings.Contains(string(raw), "1234567890") || strings.Contains(string(raw), "4321") {
		t.Fatalf("list leaked secret: %s", raw)
	}

	// PATCH without secret keeps it; PATCH with new pin resets status to unknown.
	ctx := context.Background()
	_ = e.DB.SetCredentialStatus(ctx, libbyID, "ok", "")
	resp, raw = e.do(t, "PATCH", "/api/v1/credential/"+itoa(libbyID), map[string]any{"settings": map[string]any{"library_key": "pplc", "loan_days": 21}}, e.admin())
	if resp.StatusCode != 200 || decodeMap(t, raw)["secret_set"] != true {
		t.Fatalf("patch keep secret status=%d body=%s", resp.StatusCode, raw)
	}
	if decodeMap(t, raw)["status"] != "ok" {
		t.Fatalf("settings-only patch changed status: %s", raw)
	}
	resp, raw = e.do(t, "PATCH", "/api/v1/credential/"+itoa(libbyID), map[string]any{"secret": map[string]any{"pin": "5678"}}, e.admin())
	if resp.StatusCode != 200 {
		t.Fatalf("patch pin status=%d body=%s", resp.StatusCode, raw)
	}
	if decodeMap(t, raw)["status"] != "unknown" {
		t.Fatalf("new secret did not reset status: %s", raw)
	}
	if decodeMap(t, raw)["secret_mask"] != "••••7890" {
		t.Fatalf("mask after pin change=%s", raw)
	}

	// Test endpoint stubs via Server.Lending.
	for _, tc := range []lending.TestResult{
		{OK: true, Status: "ok", Message: "linked Pinellas — card ••••7890", Quota: &lending.QuotaInfo{Limit: 10, Used: 0, Day: "2026-12-31"}},
		{OK: false, Status: "login_failed", Message: "library rejected the card or PIN"},
		{OK: false, Status: "quota_exhausted", Message: "daily quota reached"},
	} {
		st := &stubTester{res: tc}
		e.Server.Lending = st
		resp, raw = e.do(t, "POST", "/api/v1/credential/"+itoa(libbyID)+"/test", nil, e.admin())
		if resp.StatusCode != 200 {
			t.Fatalf("test endpoint status=%d body=%s", resp.StatusCode, raw)
		}
		tm := decodeMap(t, raw)
		if tm["ok"] != tc.OK || tm["status"] != tc.Status || tm["message"] != tc.Message {
			t.Fatalf("test response=%v want %+v", tm, tc)
		}
		if _, ok := tm["elapsed_ms"]; !ok {
			t.Fatalf("missing elapsed_ms: %v", tm)
		}
		if tc.OK {
			q := tm["quota"].(map[string]any)
			if int(q["limit"].(float64)) != 10 {
				t.Fatalf("quota=%v", q)
			}
		}
		crow, _ := e.DB.GetCredential(ctx, libbyID)
		if crow.Status != tc.Status {
			t.Fatalf("stored status=%s want %s", crow.Status, tc.Status)
		}
	}
	if st := e.Server.Lending.(*stubTester); st.calls != 1 {
		t.Fatalf("tester calls=%d", st.calls)
	}
	e.Server.Lending = nil
	_ = e.DB.SetCredentialStatus(ctx, libbyID, "ok", "")

	// Sources registry flags and per-kind fields.
	resp, raw = e.do(t, "GET", "/api/v1/sources", nil, e.admin())
	if resp.StatusCode != 200 {
		t.Fatalf("sources status=%d", resp.StatusCode)
	}
	byKind := map[string]map[string]any{}
	for _, it := range decodeMap(t, raw)["items"].([]any) {
		m := it.(map[string]any)
		byKind[m["kind"].(string)] = m
	}
	lib := byKind["libby_card"]
	if lib["implemented"] != true || lib["usable"] != true || int64(lib["credential_id"].(float64)) != libbyID {
		t.Fatalf("libby source=%v", lib)
	}
	creds := lib["credentials"].([]any)
	if len(creds) != 2 {
		t.Fatalf("libby credentials=%v", creds)
	}
	if byKind["ia_account"]["usable"] != false || byKind["ia_account"]["implemented"] != true {
		t.Fatalf("ia source=%v", byKind["ia_account"])
	}
	hoopla := byKind["hoopla_card"]
	if hoopla["implemented"] != false || !strings.Contains(hoopla["reason"].(string), "streaming-only") {
		t.Fatalf("hoopla source=%v", hoopla)
	}
	// Fields schema carries libby_card secret username.
	foundSecret := false
	for _, f := range lib["fields"].([]any) {
		fm := f.(map[string]any)
		if fm["name"] == "username" && fm["secret"] == true && fm["scope"] == "secret" {
			foundSecret = true
		}
	}
	if !foundSecret {
		t.Fatalf("libby fields missing secret username: %v", lib["fields"])
	}
}

func TestPhase3bLoansHoldsQuotaEndpoints(t *testing.T) {
	e := newTestEnv(t)
	ctx := context.Background()
	// Create a libby credential via the API.
	resp, raw := e.do(t, "POST", "/api/v1/credential", map[string]any{
		"kind": "libby_card", "label": "PPLC — Cameron",
		"settings": map[string]any{"library_key": "pplc"},
		"secret":   map[string]any{"username": "1234567890", "pin": "4321"},
	}, e.admin())
	if resp.StatusCode != 201 {
		t.Fatalf("create cred status=%d body=%s", resp.StatusCode, raw)
	}
	credID := int64(decodeMap(t, raw)["id"].(float64))

	renewErr := error(nil)
	fake := &lending.Fake{KindName: "libby_card",
		Capsv:    lending.Capabilities{Search: true, Borrow: true, Download: true, Return: true, Renew: true, Holds: true},
		OnReturn: func(l *lending.Loan) error { return nil },
		OnRenew: func(l *lending.Loan, days int) (*lending.Loan, error) {
			if renewErr != nil {
				return nil, renewErr
			}
			exp := time.Now().UTC().Add(14 * 24 * time.Hour)
			out := *l
			out.ExpiresAt = &exp
			return &out, nil
		},
		OnDownload: func(l *lending.Loan, opts lending.DownloadOptions) (*lending.Artifact, error) {
			_ = os.MkdirAll(opts.WorkDir, 0o700)
			p := filepath.Join(opts.WorkDir, "book.acsm")
			_ = os.WriteFile(p, []byte("ACSM"), 0o600)
			return &lending.Artifact{Kind: "acsm", File: p, Filename: "The Book - Chuck Dixon.acsm"}, nil
		},
		OnPlaceHold: func(titleID, format string) (*lending.Hold, error) {
			if titleID == "exists" {
				return nil, &lending.BorrowError{Code: "hold_exists", Message: "hold already exists"}
			}
			return &lending.Hold{HoldID: titleID, TitleID: titleID, Title: "Held Book", Author: "Chuck Dixon",
				CardID: "card-1", Format: "ebook-epub-adobe", State: "waiting", WaitDays: 12}, nil
		},
		OnCancelHold: func(h *lending.Hold) error { return nil },
		OnBorrow: func(r lending.BorrowRequest) (*lending.Loan, error) {
			exp := time.Now().UTC().Add(21 * 24 * time.Hour)
			return &lending.Loan{ExternalID: r.TitleID, TitleID: r.TitleID, CardID: "card-1", Format: r.Format,
				BorrowedAt: time.Now().UTC(), ExpiresAt: &exp}, nil
		},
	}
	overrideAPIFactory(t, "libby_card", func(env *lending.Env, c *lending.Cred) lending.Provider { return fake })
	if err := e.DB.SetSetting(ctx, "loans.acsm_mode", `"disabled"`); err != nil {
		t.Fatal(err)
	}
	// Insert loans directly.
	now := time.Now().UTC()
	future := now.Add(10 * 24 * time.Hour).Format(store.TimeFormat)
	soon := now.Add(time.Hour).Format(store.TimeFormat)
	book := &store.Book{Title: "The Book", Author: "Chuck Dixon", Monitored: true, Status: "wanted"}
	if err := e.DB.CreateBook(ctx, book); err != nil {
		t.Fatal(err)
	}
	l1 := &store.Loan{CredentialID: &credID, BookID: &book.ID, Source: "libby_card", LibraryKey: "pplc", CardID: "card-1",
		TitleID: "10042808", ExternalID: "10042808", Title: "The Book", Author: "Chuck Dixon", Series: "Levy",
		Format: "epub", FormatRequested: "ebook-epub-adobe", State: "active", BorrowedAt: store.Now(),
		ExpiresAt: &future, AutoReturn: true, Data: "{}"}
	l2 := &store.Loan{CredentialID: &credID, Source: "libby_card", TitleID: "20000001", ExternalID: "20000001",
		Title: "Soon", Author: "Chuck Dixon", State: "active", BorrowedAt: store.Now(), ExpiresAt: &soon, AutoReturn: true, Data: "{}"}
	l3 := &store.Loan{CredentialID: &credID, Source: "libby_card", TitleID: "30000001", Title: "Old",
		State: "returned", BorrowedAt: store.Now(), Data: "{}"}
	for _, l := range []*store.Loan{l1, l2, l3} {
		if err := e.DB.CreateLoan(ctx, l); err != nil {
			t.Fatal(err)
		}
	}
	// GET /loans collection + filters.
	resp, raw = e.do(t, "GET", "/api/v1/loans?state=active", nil, e.admin())
	if resp.StatusCode != 200 {
		t.Fatalf("list loans status=%d body=%s", resp.StatusCode, raw)
	}
	col := decodeMap(t, raw)
	if int(col["total"].(float64)) != 2 || len(col["items"].([]any)) != 2 {
		t.Fatalf("active loans=%s", raw)
	}
	var item map[string]any
	for _, it := range col["items"].([]any) {
		m := it.(map[string]any)
		if m["title_id"] == "10042808" {
			item = m
		}
	}
	if item == nil {
		t.Fatalf("book loan not in items: %s", raw)
	}
	if item["credential_label"] != "PPLC — Cameron" || item["library_key"] != "pplc" || item["title_id"] == "" {
		t.Fatalf("loan item=%v", item)
	}
	if _, ok := item["data"].(map[string]any); !ok {
		t.Fatalf("loan data not object: %v", item["data"])
	}
	for _, q := range []string{
		"?source=libby_card", "?credential_id=" + itoa(credID), "?book_id=" + itoa(book.ID),
		"?due_before=" + now.Add(2*time.Hour).Format(store.TimeFormat),
	} {
		resp, raw = e.do(t, "GET", "/api/v1/loans"+q, nil, e.admin())
		if resp.StatusCode != 200 {
			t.Fatalf("filter %s status=%d body=%s", q, resp.StatusCode, raw)
		}
		if decodeMap(t, raw)["total"].(float64) < 1 {
			t.Fatalf("filter %s total 0: %s", q, raw)
		}
	}
	resp, raw = e.do(t, "GET", "/api/v1/loans?state=bogus", nil, e.admin())
	if resp.StatusCode != 400 {
		t.Fatalf("bad state filter status=%d", resp.StatusCode)
	}
	// GET /loans/{id}.
	resp, raw = e.do(t, "GET", "/api/v1/loans/"+itoa(l1.ID), nil, e.admin())
	if resp.StatusCode != 200 || decodeMap(t, raw)["title"] != "The Book" {
		t.Fatalf("get loan status=%d body=%s", resp.StatusCode, raw)
	}
	// POST /loans/{id}/download (acsm disabled mode → artifact kind acsm, no error).
	resp, raw = e.do(t, "POST", "/api/v1/loans/"+itoa(l1.ID)+"/download", map[string]any{}, e.admin())
	if resp.StatusCode != 200 {
		t.Fatalf("download status=%d body=%s", resp.StatusCode, raw)
	}
	dm := decodeMap(t, raw)
	if dm["imported"] != false || dm["artifact"].(map[string]any)["kind"] != "acsm" {
		t.Fatalf("download response=%v", dm)
	}
	if _, hasErr := dm["error"]; hasErr {
		t.Fatalf("download error=%v", dm["error"])
	}
	// POST /loans/{id}/renew.
	resp, raw = e.do(t, "POST", "/api/v1/loans/"+itoa(l2.ID)+"/renew", map[string]any{"days": 14}, e.admin())
	if resp.StatusCode != 200 {
		t.Fatalf("renew status=%d body=%s", resp.StatusCode, raw)
	}
	rm := decodeMap(t, raw)
	if int(rm["renewed_count"].(float64)) != 1 {
		t.Fatalf("renew response=%v", rm)
	}
	renewErr = &lending.BorrowError{Code: "not_renewable", Message: "hold exists"}
	resp, raw = e.do(t, "POST", "/api/v1/loans/"+itoa(l2.ID)+"/renew", map[string]any{"days": 14}, e.admin())
	if resp.StatusCode != 409 || !strings.Contains(string(raw), "not_renewable") {
		t.Fatalf("not renewable status=%d body=%s", resp.StatusCode, raw)
	}
	renewErr = nil
	// POST /loans/{id}/return.
	resp, raw = e.do(t, "POST", "/api/v1/loans/"+itoa(l1.ID)+"/return", map[string]any{"force": false}, e.admin())
	if resp.StatusCode != 200 || decodeMap(t, raw)["state"] != "returned" {
		t.Fatalf("return status=%d body=%s", resp.StatusCode, raw)
	}
	resp, raw = e.do(t, "POST", "/api/v1/loans/"+itoa(l1.ID)+"/return", nil, e.admin())
	if resp.StatusCode != 409 || !strings.Contains(string(raw), "not_active") {
		t.Fatalf("second return status=%d body=%s", resp.StatusCode, raw)
	}
	// DELETE active → 409 loan_active; DELETE returned → 204.
	resp, raw = e.do(t, "DELETE", "/api/v1/loans/"+itoa(l2.ID), nil, e.admin())
	if resp.StatusCode != 409 || !strings.Contains(string(raw), "loan_active") {
		t.Fatalf("delete active status=%d body=%s", resp.StatusCode, raw)
	}
	resp, _ = e.do(t, "DELETE", "/api/v1/loans/"+itoa(l1.ID), nil, e.admin())
	if resp.StatusCode != 204 {
		t.Fatalf("delete returned status=%d", resp.StatusCode)
	}
	// Quota endpoint.
	if _, err := e.DB.AddQuotaUsage(ctx, credID, "libby_card", time.Now().UTC().Format("2006-01-02"), 1, 10); err != nil {
		t.Fatal(err)
	}
	resp, raw = e.do(t, "GET", "/api/v1/loans/quota", nil, e.admin())
	if resp.StatusCode != 200 {
		t.Fatalf("quota status=%d body=%s", resp.StatusCode, raw)
	}
	qitems := decodeMap(t, raw)["items"].([]any)
	if len(qitems) != 1 {
		t.Fatalf("quota items=%v", qitems)
	}
	qi := qitems[0].(map[string]any)
	if int64(qi["credential_id"].(float64)) != credID || int(qi["used"].(float64)) != 1 || int(qi["limit"].(float64)) != 10 || int(qi["remaining"].(float64)) != 9 {
		t.Fatalf("quota item=%v", qi)
	}

	// Holds: POST /holds, duplicate 409, GET, DELETE, borrow.
	resp, raw = e.do(t, "POST", "/api/v1/holds", map[string]any{"book_id": book.ID, "title_id": "555", "format": "ebook-epub-adobe"}, e.admin())
	if resp.StatusCode != 201 {
		t.Fatalf("create hold status=%d body=%s", resp.StatusCode, raw)
	}
	hm := decodeMap(t, raw)
	if hm["state"] != "waiting" || hm["title_id"] != "555" || int(hm["wait_days"].(float64)) != 12 {
		t.Fatalf("hold=%v", hm)
	}
	holdID := int64(hm["id"].(float64))
	resp, raw = e.do(t, "POST", "/api/v1/holds", map[string]any{"title_id": "555"}, e.admin())
	if resp.StatusCode != 409 || !strings.Contains(string(raw), "hold_exists") {
		t.Fatalf("duplicate hold status=%d body=%s", resp.StatusCode, raw)
	}
	resp, raw = e.do(t, "GET", "/api/v1/holds?credential_id="+itoa(credID)+"&state=waiting", nil, e.admin())
	if resp.StatusCode != 200 || len(decodeMap(t, raw)["items"].([]any)) != 1 {
		t.Fatalf("list holds status=%d body=%s", resp.StatusCode, raw)
	}
	// Mark ready then borrow it via the API.
	hrow, _ := e.DB.GetHold(ctx, holdID)
	readyStr := store.Now()
	hrow.State = "ready"
	hrow.ReadyAt = &readyStr
	if err := e.DB.UpdateHold(ctx, hrow); err != nil {
		t.Fatal(err)
	}
	resp, raw = e.do(t, "POST", "/api/v1/holds/"+itoa(holdID)+"/borrow", nil, e.admin())
	if resp.StatusCode != 200 {
		t.Fatalf("borrow hold status=%d body=%s", resp.StatusCode, raw)
	}
	bm := decodeMap(t, raw)
	if bm["loan"].(map[string]any)["title_id"] != "555" || bm["hold"].(map[string]any)["state"] != "borrowed" {
		t.Fatalf("borrow hold response=%v", bm)
	}
	// Second hold → DELETE cancels.
	resp, raw = e.do(t, "POST", "/api/v1/holds", map[string]any{"title_id": "556"}, e.admin())
	if resp.StatusCode != 201 {
		t.Fatalf("second hold status=%d body=%s", resp.StatusCode, raw)
	}
	hold2 := int64(decodeMap(t, raw)["id"].(float64))
	resp, raw = e.do(t, "DELETE", "/api/v1/holds/"+itoa(hold2), nil, e.admin())
	if resp.StatusCode != 204 {
		t.Fatalf("delete hold status=%d body=%s", resp.StatusCode, raw)
	}
	h2, _ := e.DB.GetHold(ctx, hold2)
	if h2.State != "cancelled" || h2.CancelledAt == nil {
		t.Fatalf("deleted hold=%+v", h2)
	}
}

func TestPhase3bCommandsRolesAndLibraries(t *testing.T) {
	e := newTestEnv(t)
	// Create a user-role API key.
	resp, raw := e.do(t, "POST", "/api/v1/apikey", map[string]any{"name": "user", "role": "user"}, e.admin())
	if resp.StatusCode != 201 {
		t.Fatalf("create apikey status=%d body=%s", resp.StatusCode, raw)
	}
	key, _ := decodeMap(t, raw)["key"].(string)
	userH := map[string]string{"x-api-key": key}
	for _, name := range []string{"LoanSync", "ReturnDueLoans", "HoldSync"} {
		resp, raw = e.do(t, "POST", "/api/v1/command", map[string]any{"name": name}, userH)
		if resp.StatusCode != 403 {
			t.Fatalf("%s user role status=%d body=%s", name, resp.StatusCode, raw)
		}
		resp, raw = e.do(t, "POST", "/api/v1/command", map[string]any{"name": name, "args": map[string]any{"dryRun": true}}, e.admin())
		if resp.StatusCode != 202 && resp.StatusCode != 200 {
			t.Fatalf("%s admin status=%d body=%s", name, resp.StatusCode, raw)
		}
	}
	// Bad args for LoanSync rejected.
	resp, raw = e.do(t, "POST", "/api/v1/command", map[string]any{"name": "LoanSync", "args": map[string]any{"bogus": 1}}, e.admin())
	if resp.StatusCode != 422 {
		t.Fatalf("bad LoanSync args status=%d body=%s", resp.StatusCode, raw)
	}

	// GET /lending/libraries against a thunder fixture.
	thunder := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/v2/libraries":
			page := r.URL.Query().Get("page")
			if page == "1" {
				_ = json.NewEncoder(w).Encode(map[string]any{"items": []map[string]any{
					{"id": "pplc", "preferredKey": "pplc", "fulfillmentId": "pinellas", "websiteId": 235, "name": "Pinellas Public Library Cooperative", "isConsortium": true},
					{"id": "dod", "preferredKey": "dod", "fulfillmentId": "dod", "websiteId": 340536, "name": "Department of Defense", "isConsortium": true},
					{"id": "queens", "preferredKey": "queens", "fulfillmentId": "queens", "websiteId": 999, "name": "Queens Public Library"},
				}})
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"items": []map[string]any{}})
		case "/v2/libraries/pplc", "/v2/libraries/pinellas":
			_ = json.NewEncoder(w).Encode(map[string]any{"id": "pplc", "preferredKey": "pplc", "fulfillmentId": "pinellas", "websiteId": 235, "name": "Pinellas Public Library Cooperative", "isConsortium": true})
		case "/v2/libraries/clearwater":
			w.WriteHeader(404)
			_, _ = w.Write([]byte(`{"error":"not found"}`))
		default:
			w.WriteHeader(404)
		}
	}))
	t.Cleanup(thunder.Close)
	if err := e.DB.SetSetting(context.Background(), "libby.thunder_base", `"`+thunder.URL+`"`); err != nil {
		t.Fatal(err)
	}
	e.Server.HTTPClient = thunder.Client()
	resp, raw = e.do(t, "GET", "/api/v1/lending/libraries?q=pinellas", nil, e.admin())
	if resp.StatusCode != 200 {
		t.Fatalf("libraries status=%d body=%s", resp.StatusCode, raw)
	}
	items := decodeMap(t, raw)["items"].([]any)
	if len(items) != 1 || items[0].(map[string]any)["key"] != "pplc" || int(items[0].(map[string]any)["website_id"].(float64)) != 235 {
		t.Fatalf("libraries q=%s: %s", "pinellas", raw)
	}
	resp, raw = e.do(t, "GET", "/api/v1/lending/libraries?key=clearwater", nil, e.admin())
	if resp.StatusCode != 200 {
		t.Fatalf("key alias status=%d body=%s", resp.StatusCode, raw)
	}
	items = decodeMap(t, raw)["items"].([]any)
	if len(items) != 1 || items[0].(map[string]any)["key"] != "pplc" || items[0].(map[string]any)["fulfillment_id"] != "pinellas" {
		t.Fatalf("clearwater alias=%s", raw)
	}
	resp, _ = e.do(t, "GET", "/api/v1/lending/libraries?key=nowhere", nil, e.admin())
	if resp.StatusCode != 404 {
		t.Fatalf("unknown key status=%d", resp.StatusCode)
	}
}
