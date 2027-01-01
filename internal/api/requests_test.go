package api

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Cameron356/librarry/internal/store"
)

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func createRoleKey(t *testing.T, e *testEnv, name, role string) string {
	t.Helper()
	resp, raw := e.do(t, "POST", "/api/v1/apikey", map[string]any{"name": name, "role": role}, e.admin())
	if resp.StatusCode != 201 {
		t.Fatalf("create apikey status=%d body=%s", resp.StatusCode, raw)
	}
	key, _ := decodeMap(t, raw)["key"].(string)
	if key == "" {
		t.Fatalf("no key in response: %s", raw)
	}
	return key
}

func TestRequestPortalAutoApproveUser(t *testing.T) {
	e := newTestEnv(t)
	sisKey := createRoleKey(t, e, "sis", "user")
	sis := map[string]string{"x-api-key": sisKey}

	// Lookup stays usable by role=user (stubbed providers).
	lookupStub := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"docs":[{"title":"The Hobbit","author_name":["J.R.R. Tolkien"],"first_publish_year":1937,"isbn":["9780261102217"],"first_sentence":["In a hole in the ground there lived a hobbit."],"key":"/works/OL1W","cover_i":123}]}`))
	}))
	t.Cleanup(lookupStub.Close)
	e.Server.HTTPClient = &http.Client{Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
		clone := req.Clone(req.Context())
		clone.URL.Scheme = "http"
		clone.URL.Host = lookupStub.Listener.Addr().String()
		return http.DefaultTransport.RoundTrip(clone)
	})}
	resp, raw := e.do(t, "GET", "/api/v1/book/lookup?q=hobbit", nil, sis)
	if resp.StatusCode != 200 {
		t.Fatalf("lookup as user status=%d body=%s", resp.StatusCode, raw)
	}
	lm := decodeMap(t, raw)
	results, _ := lm["results"].([]any)
	if len(results) != 1 {
		t.Fatalf("lookup results=%v", lm)
	}
	first := results[0].(map[string]any)
	if first["title"] != "The Hobbit" || first["description"] == "" {
		t.Fatalf("lookup result=%v", first)
	}

	// POST /request as role=user -> 201 auto-approved + standalone book + job.
	resp, raw = e.do(t, "POST", "/api/v1/request",
		map[string]any{"title": "The Standalone Book", "author": "Jane Doe", "year": 2020, "isbn": "1234567890"}, sis)
	if resp.StatusCode != 201 {
		t.Fatalf("create request status=%d body=%s", resp.StatusCode, raw)
	}
	created := decodeMap(t, raw)
	if created["status"] != "approved" {
		t.Fatalf("request status=%v body=%s", created["status"], raw)
	}
	if created["username"] != "apikey:sis" {
		t.Fatalf("username=%v", created["username"])
	}
	reqID := int64(created["id"].(float64))
	bookID := int64(created["book_id"].(float64))
	if created["book_status"] != "wanted" {
		t.Fatalf("book_status=%v", created["book_status"])
	}

	// Standalone book: series_id NULL, monitored, wanted, sources ['request'].
	b, err := e.DB.GetBook(t.Context(), bookID)
	if err != nil {
		t.Fatal(err)
	}
	if b.SeriesID != nil || !b.Monitored || b.Status != "wanted" || b.Author != "Jane Doe" ||
		b.ISBN != "1234567890" || b.Year == nil || *b.Year != 2020 {
		t.Fatalf("book=%+v", b)
	}
	foundSource := false
	for _, s := range b.Sources {
		if s == "request" {
			foundSource = true
		}
	}
	if !foundSource {
		t.Fatalf("book sources=%v want request", b.Sources)
	}

	// SearchMissing job enqueued for the new book.
	jobs, _, err := e.DB.ListJobs(t.Context(), store.JobFilter{Name: "SearchMissing", Limit: 10})
	if err != nil {
		t.Fatal(err)
	}
	foundJob := false
	for _, j := range jobs {
		if j.BookID != nil && *j.BookID == bookID {
			foundJob = true
			if !strings.Contains(j.Args, `"grab":true`) {
				t.Fatalf("job args=%s", j.Args)
			}
		}
	}
	if !foundJob {
		t.Fatalf("no SearchMissing job for book %d: jobs=%+v", bookID, jobs)
	}

	// Duplicate request is rejected with already_requested.
	resp, raw = e.do(t, "POST", "/api/v1/request",
		map[string]any{"title": "the standalone book"}, sis)
	if resp.StatusCode != 409 {
		t.Fatalf("duplicate status=%d body=%s", resp.StatusCode, raw)
	}
	if code, details := errCode(t, raw); code != "conflict" || details["details"].(map[string]any)["code"] != "already_requested" {
		t.Fatalf("duplicate code=%s body=%s", code, raw)
	}

	// Owner sees own request.
	resp, raw = e.do(t, "GET", "/api/v1/request", nil, sis)
	if resp.StatusCode != 200 {
		t.Fatalf("list status=%d body=%s", resp.StatusCode, raw)
	}
	list := decodeMap(t, raw)
	if list["total"].(float64) != 1 {
		t.Fatalf("list total=%v", list["total"])
	}
	item := list["items"].([]any)[0].(map[string]any)
	if int64(item["id"].(float64)) != reqID {
		t.Fatalf("list item=%v", item)
	}

	// Title validation.
	resp, raw = e.do(t, "POST", "/api/v1/request", map[string]any{"title": "  "}, sis)
	if resp.StatusCode != 422 {
		t.Fatalf("empty title status=%d body=%s", resp.StatusCode, raw)
	}
	// Unauthenticated is rejected.
	resp, _ = e.do(t, "GET", "/api/v1/request", nil, nil)
	if resp.StatusCode != 401 {
		t.Fatalf("unauthenticated status=%d", resp.StatusCode)
	}
}

func TestRequestPortalApprovalAndDeny(t *testing.T) {
	e := newTestEnv(t)
	sisKey := createRoleKey(t, e, "sis", "user")
	sis := map[string]string{"x-api-key": sisKey}

	// Turn off auto-approve via the settings API.
	resp, raw := e.do(t, "PUT", "/api/v1/system/settings",
		map[string]any{"requests.auto_approve": false}, e.admin())
	if resp.StatusCode != 200 {
		t.Fatalf("put settings status=%d body=%s", resp.StatusCode, raw)
	}
	if got := e.DB.SettingBool(t.Context(), "requests.auto_approve", true); got {
		t.Fatal("requests.auto_approve should be false")
	}

	// Request stays pending: no book, no job.
	resp, raw = e.do(t, "POST", "/api/v1/request",
		map[string]any{"title": "Pending Book", "author": "A. Writer", "note": "please"}, sis)
	if resp.StatusCode != 201 {
		t.Fatalf("create status=%d body=%s", resp.StatusCode, raw)
	}
	created := decodeMap(t, raw)
	if created["status"] != "pending" || created["book_id"] != nil {
		t.Fatalf("pending request=%v", created)
	}
	reqID := int64(created["id"].(float64))
	if _, total, _ := e.DB.ListBooks(t.Context(), store.BookFilter{Limit: 10}); total != 0 {
		t.Fatalf("books created on pending request: %d", total)
	}
	if _, total, _ := e.DB.ListJobs(t.Context(), store.JobFilter{Name: "SearchMissing", Limit: 10}); total != 0 {
		t.Fatalf("job enqueued on pending request: %d", total)
	}

	// User cannot approve or deny.
	resp, raw = e.do(t, "POST", "/api/v1/request/"+itoa(reqID)+"/approve", map[string]any{}, sis)
	if resp.StatusCode != 403 {
		t.Fatalf("user approve status=%d body=%s", resp.StatusCode, raw)
	}
	resp, raw = e.do(t, "POST", "/api/v1/request/"+itoa(reqID)+"/deny", map[string]any{}, sis)
	if resp.StatusCode != 403 {
		t.Fatalf("user deny status=%d body=%s", resp.StatusCode, raw)
	}

	// Admin approve creates standalone book and enqueues SearchMissing.
	resp, raw = e.do(t, "POST", "/api/v1/request/"+itoa(reqID)+"/approve", map[string]any{}, e.admin())
	if resp.StatusCode != 200 {
		t.Fatalf("admin approve status=%d body=%s", resp.StatusCode, raw)
	}
	approved := decodeMap(t, raw)
	if approved["status"] != "approved" && approved["status"] != "searching" {
		t.Fatalf("approved status=%v", approved["status"])
	}
	if approved["decided_by"] == nil || approved["decided_at"] == nil {
		t.Fatalf("approval not recorded: %v", approved)
	}
	bookID := int64(approved["book_id"].(float64))
	b, err := e.DB.GetBook(t.Context(), bookID)
	if err != nil {
		t.Fatal(err)
	}
	if b.SeriesID != nil || !b.Monitored || b.Status != "wanted" {
		t.Fatalf("book=%+v", b)
	}
	jobs, _, _ := e.DB.ListJobs(t.Context(), store.JobFilter{Name: "SearchMissing", Limit: 10})
	foundJob := false
	for _, j := range jobs {
		if j.BookID != nil && *j.BookID == bookID {
			foundJob = true
		}
	}
	if !foundJob {
		t.Fatalf("approve did not enqueue SearchMissing: %+v", jobs)
	}

	// A second pending request can be denied.
	resp, raw = e.do(t, "POST", "/api/v1/request", map[string]any{"title": "Denied Book"}, sis)
	if resp.StatusCode != 201 {
		t.Fatalf("create 2 status=%d body=%s", resp.StatusCode, raw)
	}
	req2 := int64(decodeMap(t, raw)["id"].(float64))
	resp, raw = e.do(t, "POST", "/api/v1/request/"+itoa(req2)+"/deny", map[string]any{}, e.admin())
	if resp.StatusCode != 200 {
		t.Fatalf("deny status=%d body=%s", resp.StatusCode, raw)
	}
	denied := decodeMap(t, raw)
	if denied["status"] != "denied" || denied["decided_by"] == nil {
		t.Fatalf("denied=%v", denied)
	}
	// Owner cannot cancel a denied request; admin can delete it.
	resp, _ = e.do(t, "DELETE", "/api/v1/request/"+itoa(req2), nil, sis)
	if resp.StatusCode != 409 {
		t.Fatalf("owner delete denied status=%d", resp.StatusCode)
	}
	resp, _ = e.do(t, "DELETE", "/api/v1/request/"+itoa(req2), nil, e.admin())
	if resp.StatusCode != 204 {
		t.Fatalf("admin delete denied status=%d", resp.StatusCode)
	}

	// PATCH status is admin-only and works.
	resp, raw = e.do(t, "PATCH", "/api/v1/request/"+itoa(reqID), map[string]any{"status": "failed"}, sis)
	if resp.StatusCode != 403 {
		t.Fatalf("user patch status=%d body=%s", resp.StatusCode, raw)
	}
	resp, raw = e.do(t, "PATCH", "/api/v1/request/"+itoa(reqID), map[string]any{"status": "failed"}, e.admin())
	if resp.StatusCode != 200 {
		t.Fatalf("admin patch status=%d body=%s", resp.StatusCode, raw)
	}
	if decodeMap(t, raw)["status"] != "failed" {
		t.Fatalf("patch response=%s", raw)
	}
}

func TestRequestPortalVisibilityAndDeleteRules(t *testing.T) {
	e := newTestEnv(t)
	e.DB.SetSetting(t.Context(), "requests.auto_approve", "false")
	keyA := createRoleKey(t, e, "alice", "user")
	keyB := createRoleKey(t, e, "bob", "user")
	aH := map[string]string{"x-api-key": keyA}
	bH := map[string]string{"x-api-key": keyB}

	resp, raw := e.do(t, "POST", "/api/v1/request", map[string]any{"title": "Alice Book"}, aH)
	if resp.StatusCode != 201 {
		t.Fatalf("create A status=%d body=%s", resp.StatusCode, raw)
	}
	reqA := int64(decodeMap(t, raw)["id"].(float64))
	resp, raw = e.do(t, "POST", "/api/v1/request", map[string]any{"title": "Bob Book"}, bH)
	if resp.StatusCode != 201 {
		t.Fatalf("create B status=%d body=%s", resp.StatusCode, raw)
	}
	reqB := int64(decodeMap(t, raw)["id"].(float64))

	// Own list contains only own requests.
	resp, raw = e.do(t, "GET", "/api/v1/request", nil, aH)
	if resp.StatusCode != 200 || decodeMap(t, raw)["total"].(float64) != 1 {
		t.Fatalf("A list status=%d body=%s", resp.StatusCode, raw)
	}
	if decodeMap(t, raw)["items"].([]any)[0].(map[string]any)["title"] != "Alice Book" {
		t.Fatalf("A list wrong: %s", raw)
	}
	resp, raw = e.do(t, "GET", "/api/v1/request", nil, bH)
	if decodeMap(t, raw)["total"].(float64) != 1 || decodeMap(t, raw)["items"].([]any)[0].(map[string]any)["title"] != "Bob Book" {
		t.Fatalf("B list: %s", raw)
	}
	// Admin sees all.
	resp, raw = e.do(t, "GET", "/api/v1/request", nil, e.admin())
	if resp.StatusCode != 200 || decodeMap(t, raw)["total"].(float64) != 2 {
		t.Fatalf("admin list status=%d body=%s", resp.StatusCode, raw)
	}
	// Status filter.
	resp, raw = e.do(t, "GET", "/api/v1/request?status=denied", nil, e.admin())
	if resp.StatusCode != 200 || decodeMap(t, raw)["total"].(float64) != 0 {
		t.Fatalf("status filter body=%s", raw)
	}
	resp, _ = e.do(t, "GET", "/api/v1/request?status=bogus", nil, e.admin())
	if resp.StatusCode != 400 {
		t.Fatalf("invalid status filter status=%d", resp.StatusCode)
	}
	// Owner-only visibility on detail.
	resp, raw = e.do(t, "GET", "/api/v1/request/"+itoa(reqB), nil, aH)
	if resp.StatusCode != 403 {
		t.Fatalf("A get B status=%d body=%s", resp.StatusCode, raw)
	}
	resp, _ = e.do(t, "GET", "/api/v1/request/"+itoa(reqA), nil, aH)
	if resp.StatusCode != 200 {
		t.Fatalf("A get A status=%d", resp.StatusCode)
	}
	resp, raw = e.do(t, "GET", "/api/v1/request/"+itoa(reqA), nil, e.admin())
	if resp.StatusCode != 200 {
		t.Fatalf("admin get A status=%d body=%s", resp.StatusCode, raw)
	}

	// Delete: non-owner forbidden; owner may cancel pending; admin any.
	resp, _ = e.do(t, "DELETE", "/api/v1/request/"+itoa(reqB), nil, aH)
	if resp.StatusCode != 403 {
		t.Fatalf("A delete B status=%d", resp.StatusCode)
	}
	resp, _ = e.do(t, "DELETE", "/api/v1/request/"+itoa(reqA), nil, aH)
	if resp.StatusCode != 204 {
		t.Fatalf("owner delete pending status=%d", resp.StatusCode)
	}
	// Owner cannot delete a searching/available request; admin can.
	book := &store.Book{Title: "Owned Book", Author: "X", Monitored: true, Status: "imported"}
	if err := e.DB.CreateBook(t.Context(), book); err != nil {
		t.Fatal(err)
	}
	f := &store.File{BookID: book.ID, Path: "/tmp/owned.epub", Format: "epub", ExistsFlag: true, Verified: true}
	if err := e.DB.CreateFile(t.Context(), f); err != nil {
		t.Fatal(err)
	}
	uA, _ := e.DB.GetUserByName(t.Context(), "apikey:alice")
	avail := &store.Request{UserID: uA.ID, Title: "Owned Book", Status: "available", BookID: &book.ID}
	if err := e.DB.CreateRequest(t.Context(), avail); err != nil {
		t.Fatal(err)
	}
	resp, raw = e.do(t, "DELETE", "/api/v1/request/"+itoa(avail.ID), nil, aH)
	if resp.StatusCode != 409 {
		t.Fatalf("owner delete available status=%d body=%s", resp.StatusCode, raw)
	}
	resp, _ = e.do(t, "DELETE", "/api/v1/request/"+itoa(avail.ID), nil, e.admin())
	if resp.StatusCode != 204 {
		t.Fatalf("admin delete available status=%d", resp.StatusCode)
	}
}

func TestRequestAvailableDerivation(t *testing.T) {
	e := newTestEnv(t)
	sisKey := createRoleKey(t, e, "sis", "user")
	sis := map[string]string{"x-api-key": sisKey}
	resp, raw := e.do(t, "POST", "/api/v1/request", map[string]any{"title": "Found Later", "author": "Author"}, sis)
	if resp.StatusCode != 201 {
		t.Fatalf("create status=%d body=%s", resp.StatusCode, raw)
	}
	created := decodeMap(t, raw)
	reqID := int64(created["id"].(float64))
	bookID := int64(created["book_id"].(float64))

	// Before the file exists the request stays approved/searching.
	resp, raw = e.do(t, "GET", "/api/v1/request/"+itoa(reqID), nil, sis)
	if resp.StatusCode != 200 {
		t.Fatalf("get status=%d body=%s", resp.StatusCode, raw)
	}
	pre := decodeMap(t, raw)
	if pre["status"] != "approved" && pre["status"] != "searching" {
		t.Fatalf("pre status=%v", pre["status"])
	}
	if pre["has_file"] != false {
		t.Fatalf("pre has_file=%v", pre["has_file"])
	}

	// Add a verified file row: GET derives 'available'.
	f := &store.File{BookID: bookID, Path: "/tmp/found-later.epub", Format: "epub", ExistsFlag: true, Verified: true}
	if err := e.DB.CreateFile(t.Context(), f); err != nil {
		t.Fatal(err)
	}
	resp, raw = e.do(t, "GET", "/api/v1/request/"+itoa(reqID), nil, sis)
	if resp.StatusCode != 200 {
		t.Fatalf("get2 status=%d body=%s", resp.StatusCode, raw)
	}
	post := decodeMap(t, raw)
	if post["status"] != "available" || post["has_file"] != true {
		t.Fatalf("post status=%v has_file=%v body=%s", post["status"], post["has_file"], raw)
	}
	// Also reflected in the list and persisted.
	resp, raw = e.do(t, "GET", "/api/v1/request", nil, sis)
	item := decodeMap(t, raw)["items"].([]any)[0].(map[string]any)
	if item["status"] != "available" {
		t.Fatalf("list status=%v", item["status"])
	}
	stored, _ := e.DB.GetRequest(t.Context(), reqID)
	if stored.Status != "available" {
		t.Fatalf("stored status=%s", stored.Status)
	}
}

func TestRequestStatusFieldsJSON(t *testing.T) {
	// Sanity check the API's JSON encoding helpers keep fields stable.
	e := newTestEnv(t)
	sisKey := createRoleKey(t, e, "sis", "user")
	sis := map[string]string{"x-api-key": sisKey}
	resp, raw := e.do(t, "POST", "/api/v1/request", map[string]any{"title": "JSON Check"}, sis)
	if resp.StatusCode != 201 {
		t.Fatalf("create status=%d body=%s", resp.StatusCode, raw)
	}
	var out struct {
		ID         int64  `json:"id"`
		Status     string `json:"status"`
		BookStatus string `json:"book_status"`
		Title      string `json:"title"`
	}
	if err := json.Unmarshal(raw, &out); err != nil {
		t.Fatalf("json: %v", err)
	}
	if out.ID == 0 || out.Title != "JSON Check" || out.Status != "approved" {
		t.Fatalf("out=%+v", out)
	}
}
