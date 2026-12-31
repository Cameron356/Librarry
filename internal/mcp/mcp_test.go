package mcp

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Cameron356/librarry/internal/apiclient"
)

// expectedTools is the full public tool surface, in listing order.
var expectedTools = []string{
	"system_status", "system_health", "search", "search_grab",
	"series_list", "series_get", "series_add", "series_update",
	"wanted_missing", "wanted_cutoff",
	"queue_list", "queue_delete", "queue_retry", "queue_sync",
	"history_list", "calendar", "notifications_list",
	"command_run", "indexer_list", "indexer_test",
	"credential_list", "loans_list", "holds_list", "sources_list",
}

type recordedCall struct {
	Method      string
	Path        string
	Query       url.Values
	APIKey      string
	ContentType string
	Body        string
}

type fakeAPI struct {
	t       *testing.T
	mu      sync.Mutex
	calls   []recordedCall
	handler http.HandlerFunc
	srv     *httptest.Server
}

func newFakeAPI(t *testing.T, handler http.HandlerFunc) *fakeAPI {
	t.Helper()
	if handler == nil {
		handler = defaultFakeHandler
	}
	f := &fakeAPI{t: t, handler: handler}
	f.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		f.mu.Lock()
		f.calls = append(f.calls, recordedCall{
			Method:      r.Method,
			Path:        r.URL.Path,
			Query:       r.URL.Query(),
			APIKey:      r.Header.Get("x-api-key"),
			ContentType: r.Header.Get("Content-Type"),
			Body:        string(body),
		})
		f.mu.Unlock()
		f.handler(w, r)
	}))
	t.Cleanup(f.srv.Close)
	return f
}

func (f *fakeAPI) lastCall() recordedCall {
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.calls) == 0 {
		f.t.Fatal("no API request was made")
	}
	return f.calls[len(f.calls)-1]
}

func (f *fakeAPI) callCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.calls)
}

func writeJSONResponse(w http.ResponseWriter, status int, body string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_, _ = w.Write([]byte(body))
}

func defaultFakeHandler(w http.ResponseWriter, r *http.Request) {
	switch {
	case r.Method == http.MethodGet && r.URL.Path == "/api/v1/system/status":
		writeJSONResponse(w, 200, `{"version":"0.2.0","counts":{"series":2,"books":5}}`)
	case r.Method == http.MethodGet && r.URL.Path == "/api/v1/system/health":
		writeJSONResponse(w, 200, `{"status":"ok","version":"0.2.0","checks":[]}`)
	case r.Method == http.MethodGet && r.URL.Path == "/api/v1/series/7":
		writeJSONResponse(w, 200, `{"id":7,"name":"Mistborn","books":[]}`)
	case r.Method == http.MethodGet && r.URL.Path == "/api/v1/series/999":
		writeJSONResponse(w, 404, `{"error":{"code":"not_found","message":"series not found","status":404,"request_id":"req-1"}}`)
	case r.Method == http.MethodPost && r.URL.Path == "/api/v1/series":
		writeJSONResponse(w, 201, `{"id":8,"name":"Stormlight"}`)
	case r.Method == http.MethodPatch && r.URL.Path == "/api/v1/series/7":
		writeJSONResponse(w, 200, `{"id":7,"monitored":false}`)
	case r.Method == http.MethodGet && r.URL.Path == "/api/v1/search":
		writeJSONResponse(w, 200, `{"query":"dune","results":[],"sources_used":[],"errors":[]}`)
	case r.Method == http.MethodPost && r.URL.Path == "/api/v1/search/grab":
		writeJSONResponse(w, 202, `{"id":42,"status":"queued"}`)
	case r.Method == http.MethodPost && r.URL.Path == "/api/v1/command":
		writeJSONResponse(w, 202, `{"id":5,"name":"SearchMissing","status":"queued"}`)
	case r.Method == http.MethodDelete && r.URL.Path == "/api/v1/queue/3":
		w.WriteHeader(204)
	case r.Method == http.MethodPost && r.URL.Path == "/api/v1/queue/4/retry":
		writeJSONResponse(w, 202, `{"id":4,"status":"queued"}`)
	case r.Method == http.MethodPost && r.URL.Path == "/api/v1/queue/sync":
		writeJSONResponse(w, 202, `{"id":6,"name":"QueueSync"}`)
	case r.Method == http.MethodGet && r.URL.Path == "/api/v1/indexer":
		writeJSONResponse(w, 200, `{"items":[{"id":1,"name":"NZBgeek","api_key":"••••abcd"}]}`)
	case r.Method == http.MethodPost && r.URL.Path == "/api/v1/indexer/5/test":
		writeJSONResponse(w, 200, `{"ok":true,"message":"connected"}`)
	case r.Method == http.MethodPost && r.URL.Path == "/api/v1/indexer/test":
		writeJSONResponse(w, 200, `{"ok":true,"message":"connected"}`)
	case r.Method == http.MethodGet && r.URL.Path == "/api/v1/credential":
		writeJSONResponse(w, 200, `{"items":[{"id":1,"kind":"libby","secret_mask":"••••1234"}]}`)
	default:
		writeJSONResponse(w, 200, `{"ok":true,"path":"`+r.URL.Path+`"}`)
	}
}

func newTestServer(t *testing.T, f *fakeAPI, apiKey string) *Server {
	t.Helper()
	return NewServer(Options{Client: apiclient.New(f.srv.URL, apiKey), Version: "test-1.0.0"})
}

func rpcCall(t *testing.T, s *Server, id int, method string, params any) map[string]any {
	t.Helper()
	req := map[string]any{"jsonrpc": "2.0", "id": id, "method": method}
	if params != nil {
		req["params"] = params
	}
	raw, err := json.Marshal(req)
	if err != nil {
		t.Fatal(err)
	}
	out := s.HandleMessage(context.Background(), raw)
	if out == nil {
		t.Fatalf("no response for %s", method)
	}
	var resp map[string]any
	if err := json.Unmarshal(out, &resp); err != nil {
		t.Fatalf("response is not JSON: %v (%s)", err, out)
	}
	return resp
}

func rpcNotify(t *testing.T, s *Server, method string, params any) []byte {
	t.Helper()
	req := map[string]any{"jsonrpc": "2.0", "method": method}
	if params != nil {
		req["params"] = params
	}
	raw, err := json.Marshal(req)
	if err != nil {
		t.Fatal(err)
	}
	return s.HandleMessage(context.Background(), raw)
}

func toolCall(t *testing.T, s *Server, name string, args any) map[string]any {
	t.Helper()
	if args == nil {
		args = map[string]any{}
	}
	return rpcCall(t, s, 1, "tools/call", map[string]any{"name": name, "arguments": args})
}

func errorCode(t *testing.T, resp map[string]any) int {
	t.Helper()
	e, ok := resp["error"].(map[string]any)
	if !ok {
		t.Fatalf("expected a JSON-RPC error, got %v", resp)
	}
	code, ok := e["code"].(float64)
	if !ok {
		t.Fatalf("error has no numeric code: %v", e)
	}
	if msg, _ := e["message"].(string); msg == "" {
		t.Errorf("error has no message: %v", e)
	}
	return int(code)
}

func resultText(t *testing.T, resp map[string]any) (string, bool) {
	t.Helper()
	if e, ok := resp["error"]; ok {
		t.Fatalf("unexpected JSON-RPC error: %v", e)
	}
	res, ok := resp["result"].(map[string]any)
	if !ok {
		t.Fatalf("response has no result object: %v", resp)
	}
	isErr, _ := res["isError"].(bool)
	content, ok := res["content"].([]any)
	if !ok || len(content) != 1 {
		t.Fatalf("result.content = %v, want one block", res["content"])
	}
	block, ok := content[0].(map[string]any)
	if !ok {
		t.Fatalf("content block = %v", content[0])
	}
	if block["type"] != "text" {
		t.Errorf("content type = %v, want text", block["type"])
	}
	text, ok := block["text"].(string)
	if !ok || text == "" {
		t.Fatalf("content text = %v", block["text"])
	}
	return text, isErr
}

func TestInitializeHandshake(t *testing.T) {
	f := newFakeAPI(t, nil)
	s := newTestServer(t, f, "k-123")

	resp := rpcCall(t, s, 1, "initialize", map[string]any{
		"protocolVersion": "2025-06-18",
		"capabilities":    map[string]any{},
		"clientInfo":      map[string]any{"name": "test-client", "version": "0.1"},
	})
	if resp["jsonrpc"] != "2.0" {
		t.Errorf("jsonrpc = %v", resp["jsonrpc"])
	}
	if id, _ := resp["id"].(float64); id != 1 {
		t.Errorf("id = %v", resp["id"])
	}
	res, ok := resp["result"].(map[string]any)
	if !ok {
		t.Fatalf("result = %v", resp["result"])
	}
	if res["protocolVersion"] != "2025-06-18" {
		t.Errorf("protocolVersion = %v", res["protocolVersion"])
	}
	caps, _ := res["capabilities"].(map[string]any)
	if _, ok := caps["tools"]; !ok {
		t.Errorf("capabilities.tools missing: %v", caps)
	}
	info, _ := res["serverInfo"].(map[string]any)
	if info["name"] != "librarry" {
		t.Errorf("serverInfo.name = %v", info["name"])
	}
	if info["version"] != "test-1.0.0" {
		t.Errorf("serverInfo.version = %v", info["version"])
	}
	if instr, _ := res["instructions"].(string); instr == "" {
		t.Error("instructions should be populated")
	}

	// notifications/initialized gets no reply.
	if out := rpcNotify(t, s, "notifications/initialized", nil); out != nil {
		t.Errorf("notification produced a reply: %s", out)
	}

	// ping returns an empty result object.
	ping := rpcCall(t, s, 2, "ping", nil)
	pres, ok := ping["result"].(map[string]any)
	if !ok || len(pres) != 0 {
		t.Errorf("ping result = %v, want {}", ping["result"])
	}

	if f.callCount() != 0 {
		t.Errorf("initialize/ping should not call the API; got %d calls", f.callCount())
	}
}

func TestInitializeProtocolNegotiation(t *testing.T) {
	f := newFakeAPI(t, nil)
	s := newTestServer(t, f, "k")
	for _, tc := range []struct{ requested, want string }{
		{"2024-11-05", "2024-11-05"},
		{"2025-03-26", "2025-03-26"},
		{"2099-01-01", ProtocolVersion},
		{"", ProtocolVersion},
	} {
		resp := rpcCall(t, s, 1, "initialize", map[string]any{"protocolVersion": tc.requested})
		res, _ := resp["result"].(map[string]any)
		if got := res["protocolVersion"]; got != tc.want {
			t.Errorf("requested %q: protocolVersion = %v, want %q", tc.requested, got, tc.want)
		}
	}
}

func TestToolsList(t *testing.T) {
	f := newFakeAPI(t, nil)
	s := newTestServer(t, f, "k")
	resp := rpcCall(t, s, 2, "tools/list", nil)
	res, ok := resp["result"].(map[string]any)
	if !ok {
		t.Fatalf("result = %v", resp["result"])
	}
	list, ok := res["tools"].([]any)
	if !ok {
		t.Fatalf("tools = %v", res["tools"])
	}
	if len(list) != len(expectedTools) {
		t.Errorf("tool count = %d, want %d", len(list), len(expectedTools))
	}
	seen := map[string]bool{}
	names := []string{}
	for _, item := range list {
		tool, ok := item.(map[string]any)
		if !ok {
			t.Fatalf("tool entry = %v", item)
		}
		name, _ := tool["name"].(string)
		if name == "" {
			t.Error("tool with empty name")
			continue
		}
		if seen[name] {
			t.Errorf("duplicate tool name %q", name)
		}
		seen[name] = true
		names = append(names, name)

		desc, _ := tool["description"].(string)
		if len(desc) < 30 {
			t.Errorf("tool %s: description too short (%d chars)", name, len(desc))
		}
		schema, ok := tool["inputSchema"].(map[string]any)
		if !ok {
			t.Errorf("tool %s: inputSchema is not an object", name)
			continue
		}
		if schema["type"] != "object" {
			t.Errorf("tool %s: inputSchema.type = %v, want object", name, schema["type"])
		}
		if _, ok := schema["properties"].(map[string]any); !ok {
			t.Errorf("tool %s: inputSchema.properties missing", name)
		}
		if schema["additionalProperties"] != false {
			t.Errorf("tool %s: inputSchema.additionalProperties = %v, want false", name, schema["additionalProperties"])
		}
		ann, ok := tool["annotations"].(map[string]any)
		if !ok {
			t.Errorf("tool %s: annotations missing", name)
		} else if _, ok := ann["readOnlyHint"].(bool); !ok {
			t.Errorf("tool %s: annotations.readOnlyHint missing", name)
		}
	}
	for _, want := range expectedTools {
		if !seen[want] {
			t.Errorf("missing expected tool %q", want)
		}
	}
	for i, want := range expectedTools {
		if i < len(names) && names[i] != want {
			t.Errorf("tool order[%d] = %q, want %q", i, names[i], want)
		}
	}

	// Spot-check annotations: reads are read-only, delete is destructive.
	for _, item := range list {
		tool := item.(map[string]any)
		ann := tool["annotations"].(map[string]any)
		switch tool["name"] {
		case "system_status", "search", "series_list":
			if ann["readOnlyHint"] != true {
				t.Errorf("%s should be readOnlyHint=true", tool["name"])
			}
		case "queue_delete":
			if ann["readOnlyHint"] != false || ann["destructiveHint"] != true {
				t.Errorf("queue_delete annotations = %v", ann)
			}
		}
	}
	if f.callCount() != 0 {
		t.Errorf("tools/list should not call the API; got %d calls", f.callCount())
	}
}

func TestToolsCallRequestMappings(t *testing.T) {
	f := newFakeAPI(t, nil)
	s := newTestServer(t, f, "k-123")

	cases := []struct {
		name       string
		tool       string
		args       map[string]any
		method     string
		path       string
		query      url.Values
		bodySubset map[string]any
	}{
		{
			name: "system_status", tool: "system_status", args: nil,
			method: http.MethodGet, path: "/api/v1/system/status",
		},
		{
			name: "system_health", tool: "system_health", args: nil,
			method: http.MethodGet, path: "/api/v1/system/health",
		},
		{
			name: "search", tool: "search",
			args:   map[string]any{"query": "dune", "author": "Herbert", "limit": 10, "series_id": 3, "mode": "automatic", "indexers": []any{1, 2}},
			method: http.MethodGet, path: "/api/v1/search",
			query: url.Values{"q": {"dune"}, "author": {"Herbert"}, "limit": {"10"}, "series_id": {"3"}, "mode": {"automatic"}, "indexers": {"1,2"}},
		},
		{
			name: "search_grab", tool: "search_grab",
			args:   map[string]any{"indexer_id": 2, "guid": "guid-abc", "title": "Dune epub", "author": "Herbert", "format": "epub", "force": true},
			method: http.MethodPost, path: "/api/v1/search/grab",
			bodySubset: map[string]any{"indexer_id": 2, "guid": "guid-abc", "title": "Dune epub", "author": "Herbert", "format": "epub", "force": true},
		},
		{
			name: "series_list", tool: "series_list",
			args:   map[string]any{"q": "mist", "monitored": true, "sort": "name", "page_size": 10},
			method: http.MethodGet, path: "/api/v1/series",
			query: url.Values{"q": {"mist"}, "monitored": {"true"}, "sort": {"name"}, "page_size": {"10"}},
		},
		{
			name: "series_get", tool: "series_get", args: map[string]any{"id": 7},
			method: http.MethodGet, path: "/api/v1/series/7",
		},
		{
			name: "series_add", tool: "series_add",
			args:   map[string]any{"name": "Mistborn", "author": "Brandon Sanderson", "monitored": true, "last_num": 3, "match": []any{"mistborn"}, "status": "ended"},
			method: http.MethodPost, path: "/api/v1/series",
			bodySubset: map[string]any{"name": "Mistborn", "author": "Brandon Sanderson", "monitored": true, "last_num": 3, "match": []any{"mistborn"}, "status": "ended"},
		},
		{
			name: "series_update", tool: "series_update",
			args:   map[string]any{"id": 7, "monitored": false, "last_num": 5},
			method: http.MethodPatch, path: "/api/v1/series/7",
			bodySubset: map[string]any{"monitored": false, "last_num": 5},
		},
		{
			name: "wanted_missing", tool: "wanted_missing",
			args:   map[string]any{"series": "Mistborn", "monitored": true, "page": 2},
			method: http.MethodGet, path: "/api/v1/wanted/missing",
			query: url.Values{"series": {"Mistborn"}, "monitored": {"true"}, "page": {"2"}},
		},
		{
			name: "wanted_cutoff", tool: "wanted_cutoff",
			args:   map[string]any{"series": "Mistborn"},
			method: http.MethodGet, path: "/api/v1/wanted/cutoff",
			query: url.Values{"series": {"Mistborn"}},
		},
		{
			name: "queue_list", tool: "queue_list",
			args:   map[string]any{"status": "all", "series_id": 3, "page_size": 5},
			method: http.MethodGet, path: "/api/v1/queue",
			query: url.Values{"status": {"all"}, "series_id": {"3"}, "page_size": {"5"}},
		},
		{
			name: "queue_delete", tool: "queue_delete",
			args:   map[string]any{"id": 3, "remove_from_client": true, "delete_files": false, "blocklist": true},
			method: http.MethodDelete, path: "/api/v1/queue/3",
			query: url.Values{"remove_from_client": {"true"}, "delete_files": {"false"}, "blocklist": {"true"}},
		},
		{
			name: "queue_retry", tool: "queue_retry", args: map[string]any{"id": 4},
			method: http.MethodPost, path: "/api/v1/queue/4/retry",
		},
		{
			name: "queue_sync", tool: "queue_sync", args: nil,
			method: http.MethodPost, path: "/api/v1/queue/sync",
		},
		{
			name: "history_list", tool: "history_list",
			args:   map[string]any{"event_type": "imported", "since": "2026-01-01T00:00:00Z", "page": 1},
			method: http.MethodGet, path: "/api/v1/history",
			query: url.Values{"event_type": {"imported"}, "since": {"2026-01-01T00:00:00Z"}, "page": {"1"}},
		},
		{
			name: "calendar", tool: "calendar",
			args:   map[string]any{"series": "Mistborn", "series_id": 7},
			method: http.MethodGet, path: "/api/v1/calendar",
			query: url.Values{"series": {"Mistborn"}, "series_id": {"7"}},
		},
		{
			name: "notifications_list", tool: "notifications_list",
			args:   map[string]any{"event": "grab"},
			method: http.MethodGet, path: "/api/v1/notifications",
			query: url.Values{"event": {"grab"}},
		},
		{
			name: "command_run", tool: "command_run",
			args:   map[string]any{"name": "SearchMissing", "seriesId": 2, "args": map[string]any{"grab": true, "limit": 3}},
			method: http.MethodPost, path: "/api/v1/command",
			bodySubset: map[string]any{"name": "SearchMissing", "seriesId": 2, "args": map[string]any{"grab": true, "limit": 3}},
		},
		{
			name: "indexer_list", tool: "indexer_list", args: nil,
			method: http.MethodGet, path: "/api/v1/indexer",
		},
		{
			name: "indexer_test_saved", tool: "indexer_test", args: map[string]any{"id": 5},
			method: http.MethodPost, path: "/api/v1/indexer/5/test",
		},
		{
			name: "indexer_test_unsaved", tool: "indexer_test",
			args:   map[string]any{"kind": "torznab", "url": "http://prowlarr:9696/1/api", "api_key": "secret", "categories": []any{7000}},
			method: http.MethodPost, path: "/api/v1/indexer/test",
			bodySubset: map[string]any{"kind": "torznab", "url": "http://prowlarr:9696/1/api", "api_key": "secret", "categories": []any{7000}},
		},
		{
			name: "credential_list", tool: "credential_list",
			args:   map[string]any{"kind": "libby"},
			method: http.MethodGet, path: "/api/v1/credential",
			query: url.Values{"kind": {"libby"}},
		},
		{
			name: "loans_list", tool: "loans_list",
			args:   map[string]any{"state": "active", "source": "libby", "credential_id": 1},
			method: http.MethodGet, path: "/api/v1/loans",
			query: url.Values{"state": {"active"}, "source": {"libby"}, "credential_id": {"1"}},
		},
		{
			name: "holds_list", tool: "holds_list",
			args:   map[string]any{"state": "waiting", "source": "libby"},
			method: http.MethodGet, path: "/api/v1/holds",
			query: url.Values{"state": {"waiting"}, "source": {"libby"}},
		},
		{
			name: "sources_list", tool: "sources_list", args: nil,
			method: http.MethodGet, path: "/api/v1/sources",
		},
	}

	covered := map[string]bool{}
	for i, tc := range cases {
		covered[tc.tool] = true
		before := f.callCount()
		resp := toolCall(t, s, tc.tool, tc.args)
		text, isErr := resultText(t, resp)
		if isErr {
			t.Errorf("%s: unexpected isError: %s", tc.name, text)
			continue
		}
		if !json.Valid([]byte(text)) {
			t.Errorf("%s: result text is not valid JSON: %s", tc.name, text)
		}
		if f.callCount() != before+1 {
			t.Errorf("%s: expected exactly one API call, got %d", tc.name, f.callCount()-before)
			continue
		}
		call := f.lastCall()
		if call.Method != tc.method || call.Path != tc.path {
			t.Errorf("%s: request = %s %s, want %s %s", tc.name, call.Method, call.Path, tc.method, tc.path)
		}
		if call.APIKey != "k-123" {
			t.Errorf("%s: x-api-key = %q, want k-123", tc.name, call.APIKey)
		}
		wantQuery := ""
		if tc.query != nil {
			wantQuery = tc.query.Encode()
		}
		if got := call.Query.Encode(); got != wantQuery {
			t.Errorf("%s: query = %q, want %q", tc.name, got, wantQuery)
		}
		if tc.bodySubset != nil {
			if call.ContentType != "application/json" {
				t.Errorf("%s: Content-Type = %q", tc.name, call.ContentType)
			}
			got := map[string]any{}
			if err := json.Unmarshal([]byte(call.Body), &got); err != nil {
				t.Errorf("%s: request body is not JSON: %s", tc.name, call.Body)
				continue
			}
			assertSubset(t, tc.name, got, tc.bodySubset)
		}
		if i == 0 && strings.TrimSpace(text) != `{"version":"0.2.0","counts":{"series":2,"books":5}}` {
			t.Errorf("system_status text = %s", text)
		}
	}

	// Every registered tool must be exercised above.
	for i := range s.Tools() {
		name := s.Tools()[i].Name
		if !covered[name] {
			t.Errorf("tool %q has no mapping test case", name)
		}
	}
}

func assertSubset(t *testing.T, label string, got, want map[string]any) {
	t.Helper()
	for k, wv := range want {
		gv, ok := got[k]
		if !ok {
			t.Errorf("%s: request body missing %q (body=%v)", label, k, got)
			continue
		}
		wj, _ := json.Marshal(wv)
		gj, _ := json.Marshal(gv)
		if string(wj) != string(gj) {
			t.Errorf("%s: request body %q = %s, want %s", label, k, gj, wj)
		}
	}
}

func TestSystemHealth503IsReported(t *testing.T) {
	f := newFakeAPI(t, func(w http.ResponseWriter, r *http.Request) {
		writeJSONResponse(w, http.StatusServiceUnavailable, `{"status":"error","version":"0.2.0","checks":[{"name":"database","status":"error"}]}`)
	})
	s := newTestServer(t, f, "k")
	resp := toolCall(t, s, "system_health", nil)
	text, isErr := resultText(t, resp)
	if isErr {
		t.Fatalf("503 health report should not be a tool error: %s", text)
	}
	var payload map[string]any
	if err := json.Unmarshal([]byte(text), &payload); err != nil {
		t.Fatalf("text not JSON: %v", err)
	}
	if payload["status"] != "error" {
		t.Errorf("status = %v", payload["status"])
	}
	if payload["http_status"] != float64(503) {
		t.Errorf("http_status = %v, want 503", payload["http_status"])
	}
}

func TestAuthHeaderPropagationFromEnv(t *testing.T) {
	f := newFakeAPI(t, nil)
	t.Setenv(apiclient.EnvURL, f.srv.URL)
	t.Setenv(apiclient.EnvAPIKey, "env-secret-key")
	t.Setenv(apiclient.EnvAPIKeyFile, "")
	baseURL, apiKey, err := apiclient.ConfigFromEnv("", "")
	if err != nil {
		t.Fatalf("ConfigFromEnv: %v", err)
	}
	s := NewServer(Options{Client: apiclient.New(baseURL, apiKey), Version: "env-test"})
	resp := toolCall(t, s, "system_status", nil)
	if _, isErr := resultText(t, resp); isErr {
		t.Fatal("unexpected isError")
	}
	call := f.lastCall()
	if call.APIKey != "env-secret-key" {
		t.Errorf("x-api-key = %q, want env-secret-key", call.APIKey)
	}
	if call.Path != "/api/v1/system/status" {
		t.Errorf("path = %q", call.Path)
	}
}

func TestAuthHeaderPropagationFromKeyFile(t *testing.T) {
	f := newFakeAPI(t, nil)
	keyFile := t.TempDir() + "/key"
	if err := os.WriteFile(keyFile, []byte("file-secret-key\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv(apiclient.EnvURL, f.srv.URL)
	t.Setenv(apiclient.EnvAPIKey, "")
	t.Setenv(apiclient.EnvAPIKeyFile, keyFile)
	baseURL, apiKey, err := apiclient.ConfigFromEnv("", "")
	if err != nil {
		t.Fatalf("ConfigFromEnv: %v", err)
	}
	s := NewServer(Options{Client: apiclient.New(baseURL, apiKey), Version: "env-test"})
	resp := toolCall(t, s, "credential_list", nil)
	text, isErr := resultText(t, resp)
	if isErr {
		t.Fatalf("unexpected isError: %s", text)
	}
	if call := f.lastCall(); call.APIKey != "file-secret-key" {
		t.Errorf("x-api-key = %q, want file-secret-key", call.APIKey)
	}
	if strings.Contains(text, "file-secret-key") {
		t.Errorf("API key leaked in tool output: %s", text)
	}
}

func TestToolsCallIsErrorPath(t *testing.T) {
	f := newFakeAPI(t, nil)
	s := newTestServer(t, f, "k")

	// API 404 with error envelope -> tool result isError:true, no JSON-RPC error.
	resp := toolCall(t, s, "series_get", map[string]any{"id": 999})
	if _, hasErr := resp["error"]; hasErr {
		t.Fatalf("API error must not be a JSON-RPC protocol error: %v", resp["error"])
	}
	text, isErr := resultText(t, resp)
	if !isErr {
		t.Fatalf("expected isError:true, got %s", text)
	}
	var payload map[string]any
	if err := json.Unmarshal([]byte(text), &payload); err != nil {
		t.Fatalf("error text is not JSON: %s", text)
	}
	if payload["ok"] != false {
		t.Errorf("ok = %v, want false", payload["ok"])
	}
	errObj, _ := payload["error"].(map[string]any)
	if errObj["status"] != float64(404) {
		t.Errorf("error.status = %v", errObj["status"])
	}
	if errObj["code"] != "not_found" {
		t.Errorf("error.code = %v", errObj["code"])
	}
	if errObj["message"] != "series not found" {
		t.Errorf("error.message = %v", errObj["message"])
	}
	if errObj["request_id"] != "req-1" {
		t.Errorf("error.request_id = %v", errObj["request_id"])
	}

	// API 500 with a non-envelope body -> isError:true.
	f2 := newFakeAPI(t, func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
		_, _ = w.Write([]byte("db exploded"))
	})
	s2 := newTestServer(t, f2, "k")
	resp = toolCall(t, s2, "system_status", nil)
	text, isErr = resultText(t, resp)
	if !isErr {
		t.Fatalf("expected isError:true for 500, got %s", text)
	}
	payload = map[string]any{}
	_ = json.Unmarshal([]byte(text), &payload)
	errObj, _ = payload["error"].(map[string]any)
	if errObj["status"] != float64(500) {
		t.Errorf("error.status = %v, want 500", errObj["status"])
	}

	// Unreachable API -> isError:true with a transport error message.
	dead := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
	deadURL := dead.URL
	dead.Close()
	s3 := NewServer(Options{Client: apiclient.New(deadURL, "k"), Version: "t"})
	resp = toolCall(t, s3, "system_status", nil)
	if _, hasErr := resp["error"]; hasErr {
		t.Fatalf("transport failure must not be a JSON-RPC error: %v", resp["error"])
	}
	text, isErr = resultText(t, resp)
	if !isErr {
		t.Fatalf("expected isError:true for unreachable API, got %s", text)
	}
	if !strings.Contains(text, "ok") && !strings.Contains(text, "error") {
		t.Errorf("unexpected error text: %s", text)
	}
}

func TestJSONRPCProtocolErrors(t *testing.T) {
	f := newFakeAPI(t, nil)
	s := newTestServer(t, f, "k")

	// Unknown method -> -32601.
	resp := rpcCall(t, s, 9, "resources/list", nil)
	if code := errorCode(t, resp); code != CodeMethodNotFound {
		t.Errorf("unknown method code = %d, want %d", code, CodeMethodNotFound)
	}
	if id, _ := resp["id"].(float64); id != 9 {
		t.Errorf("error response id = %v, want 9", resp["id"])
	}
	if e := resp["error"].(map[string]any); !strings.Contains(e["message"].(string), "resources/list") {
		t.Errorf("error message = %v", e["message"])
	}

	// Unknown tool -> -32602.
	resp = toolCall(t, s, "does_not_exist", map[string]any{})
	if code := errorCode(t, resp); code != CodeInvalidParams {
		t.Errorf("unknown tool code = %d, want %d", code, CodeInvalidParams)
	}
	if e := resp["error"].(map[string]any); !strings.Contains(e["message"].(string), "unknown tool") {
		t.Errorf("error message = %v", e["message"])
	}

	// Missing required argument -> -32602.
	resp = toolCall(t, s, "series_get", map[string]any{})
	if code := errorCode(t, resp); code != CodeInvalidParams {
		t.Errorf("missing required arg code = %d, want %d", code, CodeInvalidParams)
	}
	if e := resp["error"].(map[string]any); !strings.Contains(e["message"].(string), "id") {
		t.Errorf("error message = %v", e["message"])
	}

	// Wrong argument type -> -32602.
	resp = toolCall(t, s, "series_get", map[string]any{"id": "abc"})
	if code := errorCode(t, resp); code != CodeInvalidParams {
		t.Errorf("wrong arg type code = %d, want %d", code, CodeInvalidParams)
	}
	resp = toolCall(t, s, "series_get", map[string]any{"id": 0})
	if code := errorCode(t, resp); code != CodeInvalidParams {
		t.Errorf("non-positive id code = %d, want %d", code, CodeInvalidParams)
	}

	// Out-of-range / unknown enum arguments -> -32602.
	resp = toolCall(t, s, "search", map[string]any{"query": "x", "mode": "bogus"})
	if code := errorCode(t, resp); code != CodeInvalidParams {
		t.Errorf("bad mode code = %d, want %d", code, CodeInvalidParams)
	}
	resp = toolCall(t, s, "search", map[string]any{"query": "x", "limit": 999})
	if code := errorCode(t, resp); code != CodeInvalidParams {
		t.Errorf("bad limit code = %d, want %d", code, CodeInvalidParams)
	}
	resp = toolCall(t, s, "search", map[string]any{})
	if code := errorCode(t, resp); code != CodeInvalidParams {
		t.Errorf("search without query code = %d, want %d", code, CodeInvalidParams)
	}

	// Command names are validated locally against the API's allowed list.
	resp = toolCall(t, s, "command_run", map[string]any{"name": "DropDatabase"})
	if code := errorCode(t, resp); code != CodeInvalidParams {
		t.Errorf("bad command code = %d, want %d", code, CodeInvalidParams)
	}
	if !strings.Contains(resp["error"].(map[string]any)["message"].(string), "unknown command") {
		t.Errorf("bad command message = %v", resp["error"])
	}
	// SearchSeries requires seriesId (validated locally as well).
	resp = toolCall(t, s, "command_run", map[string]any{"name": "SearchSeries"})
	if code := errorCode(t, resp); code != CodeInvalidParams {
		t.Errorf("SearchSeries without seriesId code = %d, want %d", code, CodeInvalidParams)
	}
	if f.callCount() != 0 {
		t.Errorf("invalid arguments must not reach the API; got %d calls", f.callCount())
	}

	// indexer_test needs either id or kind.
	resp = toolCall(t, s, "indexer_test", map[string]any{})
	if code := errorCode(t, resp); code != CodeInvalidParams {
		t.Errorf("indexer_test without id/kind code = %d", code)
	}
	resp = toolCall(t, s, "indexer_test", map[string]any{"id": 1, "kind": "torznab"})
	if code := errorCode(t, resp); code != CodeInvalidParams {
		t.Errorf("indexer_test with both id and kind code = %d", code)
	}
	resp = toolCall(t, s, "indexer_test", map[string]any{"kind": "bogus"})
	if code := errorCode(t, resp); code != CodeInvalidParams {
		t.Errorf("indexer_test with bad kind code = %d", code)
	}

	// tools/call without params / with non-object arguments -> -32602.
	resp = rpcCall(t, s, 10, "tools/call", nil)
	if code := errorCode(t, resp); code != CodeInvalidParams {
		t.Errorf("tools/call without params code = %d", code)
	}
	resp = rpcCall(t, s, 11, "tools/call", map[string]any{"arguments": map[string]any{}})
	if code := errorCode(t, resp); code != CodeInvalidParams {
		t.Errorf("tools/call without tool name code = %d", code)
	}
	resp = rpcCall(t, s, 12, "tools/call", map[string]any{"name": "system_status", "arguments": []any{1}})
	if code := errorCode(t, resp); code != CodeInvalidParams {
		t.Errorf("tools/call with array arguments code = %d", code)
	}

	// Parse error -> -32700 with id null.
	raw := s.HandleMessage(context.Background(), []byte("{not json"))
	var parsed map[string]any
	if err := json.Unmarshal(raw, &parsed); err != nil {
		t.Fatalf("parse error response not JSON: %s", raw)
	}
	if code := errorCode(t, parsed); code != CodeParseError {
		t.Errorf("parse error code = %d, want %d", code, CodeParseError)
	}
	if parsed["id"] != nil {
		t.Errorf("parse error id = %v, want null", parsed["id"])
	}

	// Invalid request: wrong jsonrpc version, missing method, batch array.
	resp = rpcCall(t, s, 13, "", nil)
	if code := errorCode(t, resp); code != CodeInvalidRequest {
		t.Errorf("missing method code = %d, want %d", code, CodeInvalidRequest)
	}
	raw = s.HandleMessage(context.Background(), []byte(`{"jsonrpc":"1.0","id":14,"method":"ping"}`))
	parsed = map[string]any{}
	if err := json.Unmarshal(raw, &parsed); err != nil {
		t.Fatalf("bad-version response not JSON: %s", raw)
	}
	if code := errorCode(t, parsed); code != CodeInvalidRequest {
		t.Errorf("wrong jsonrpc version code = %d, want %d", code, CodeInvalidRequest)
	}
	raw = s.HandleMessage(context.Background(), []byte(`[{"jsonrpc":"2.0","id":15,"method":"ping"}]`))
	parsed = map[string]any{}
	if err := json.Unmarshal(raw, &parsed); err != nil {
		t.Fatalf("batch response not JSON: %s", raw)
	}
	if code := errorCode(t, parsed); code != CodeInvalidRequest {
		t.Errorf("batch code = %d, want %d", code, CodeInvalidRequest)
	}

	// Notifications never produce a reply, even for unknown methods.
	if out := rpcNotify(t, s, "notifications/cancelled", map[string]any{"requestId": 1}); out != nil {
		t.Errorf("cancelled notification produced a reply: %s", out)
	}
	if out := s.HandleMessage(context.Background(), []byte(`{"jsonrpc":"2.0","method":"notifications/unknown"}`)); out != nil {
		t.Errorf("unknown notification produced a reply: %s", out)
	}
	if f.callCount() != 0 {
		t.Errorf("protocol-error tests must not reach the API; got %d calls", f.callCount())
	}
}

func TestServeStdioLoopStreaming(t *testing.T) {
	f := newFakeAPI(t, nil)
	s := newTestServer(t, f, "k-123")

	inR, inW := io.Pipe()
	out := &lineBuffer{}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- s.Serve(ctx, inR, out) }()

	writeLine := func(msg string) {
		t.Helper()
		if _, err := io.WriteString(inW, msg+"\n"); err != nil {
			t.Fatalf("write: %v", err)
		}
	}
	writeLine(`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-06-18","capabilities":{},"clientInfo":{"name":"pipe-test","version":"1"}}}`)
	first := out.nextLine(t)
	assertResponseID(t, first, 1)

	// A notification produces no response; the next line must be the reply to
	// the following request (id 2).
	writeLine(`{"jsonrpc":"2.0","method":"notifications/initialized"}`)
	writeLine(`{"jsonrpc":"2.0","id":2,"method":"ping"}`)
	second := out.nextLine(t)
	assertResponseID(t, second, 2)

	writeLine("")
	writeLine(`{"jsonrpc":"2.0","id":3,"method":"tools/list"}`)
	third := out.nextLine(t)
	assertResponseID(t, third, 3)

	writeLine(`{"jsonrpc":"2.0","id":"abc","method":"tools/call","params":{"name":"system_status","arguments":{}}}`)
	fourth := out.nextLine(t)
	var resp map[string]any
	if err := json.Unmarshal([]byte(fourth), &resp); err != nil {
		t.Fatalf("fourth line not JSON: %q", fourth)
	}
	if resp["id"] != "abc" {
		t.Errorf("string id not echoed: %v", resp["id"])
	}
	if _, ok := resp["result"].(map[string]any); !ok {
		t.Errorf("tools/call result missing: %v", resp)
	}

	if err := inW.Close(); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("Serve returned %v, want nil on EOF", err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("Serve did not return after stdin EOF")
	}
	if rest := strings.TrimSpace(out.pending()); rest != "" {
		t.Errorf("unexpected trailing output: %q", rest)
	}
}

func TestServeLineDelimitedBatchAndTrailingNoNewline(t *testing.T) {
	f := newFakeAPI(t, nil)
	s := newTestServer(t, f, "k")
	input := strings.Join([]string{
		`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-06-18"}}`,
		`{"jsonrpc":"2.0","method":"notifications/initialized"}`,
		"",
		`{"jsonrpc":"2.0","id":2,"method":"ping"}`,
		`{"jsonrpc":"2.0","id":3,"method":"tools/list"}`,
	}, "\n") // no trailing newline on the last line
	var out bytes.Buffer
	if err := s.Serve(context.Background(), strings.NewReader(input), &out); err != nil {
		t.Fatalf("Serve: %v", err)
	}
	lines := strings.Split(strings.TrimRight(out.String(), "\n"), "\n")
	if len(lines) != 3 {
		t.Fatalf("got %d output lines, want 3: %q", len(lines), out.String())
	}
	wantIDs := []float64{1, 2, 3}
	for i, line := range lines {
		if !json.Valid([]byte(line)) {
			t.Fatalf("line %d is not JSON: %q", i, line)
		}
		if strings.Contains(line, "\n") {
			t.Fatalf("line %d contains embedded newline", i)
		}
		var resp map[string]any
		if err := json.Unmarshal([]byte(line), &resp); err != nil {
			t.Fatal(err)
		}
		if resp["jsonrpc"] != "2.0" {
			t.Errorf("line %d jsonrpc = %v", i, resp["jsonrpc"])
		}
		if id, _ := resp["id"].(float64); id != wantIDs[i] {
			t.Errorf("line %d id = %v, want %v", i, resp["id"], wantIDs[i])
		}
		if _, hasErr := resp["error"]; hasErr {
			t.Errorf("line %d unexpected error: %v", i, resp["error"])
		}
	}
}

func TestServeContentLengthFramingAccepted(t *testing.T) {
	f := newFakeAPI(t, nil)
	s := newTestServer(t, f, "k")
	msg1 := `{"jsonrpc":"2.0","id":1,"method":"ping"}`
	msg2 := `{"jsonrpc":"2.0","id":2,"method":"ping"}`
	var in bytes.Buffer
	for _, m := range []string{msg1, msg2} {
		in.WriteString("Content-Length: " + itoa(len(m)) + "\r\n\r\n")
		in.WriteString(m)
	}
	var out bytes.Buffer
	if err := s.Serve(context.Background(), &in, &out); err != nil {
		t.Fatalf("Serve: %v", err)
	}
	lines := strings.Split(strings.TrimRight(out.String(), "\n"), "\n")
	if len(lines) != 2 {
		t.Fatalf("got %d lines, want 2: %q", len(lines), out.String())
	}
	for i, line := range lines {
		var resp map[string]any
		if err := json.Unmarshal([]byte(line), &resp); err != nil {
			t.Fatalf("line %d not JSON: %q", i, line)
		}
		if id, _ := resp["id"].(float64); id != float64(i+1) {
			t.Errorf("line %d id = %v, want %d", i, resp["id"], i+1)
		}
	}
}

func TestServeStopsOnContextCancel(t *testing.T) {
	f := newFakeAPI(t, nil)
	s := newTestServer(t, f, "k")
	inR, inW := io.Pipe()
	defer inW.Close()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- s.Serve(ctx, inR, io.Discard) }()
	time.Sleep(20 * time.Millisecond)
	cancel()
	select {
	case err := <-done:
		if err != nil && err != io.ErrClosedPipe {
			t.Fatalf("Serve returned %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("Serve did not return after context cancel")
	}
}

func TestNewServerDefaults(t *testing.T) {
	s := NewServer(Options{})
	if len(s.Tools()) != len(expectedTools) {
		t.Errorf("tool count = %d", len(s.Tools()))
	}
	resp := rpcCall(t, s, 1, "initialize", nil)
	res, _ := resp["result"].(map[string]any)
	info, _ := res["serverInfo"].(map[string]any)
	if info["version"] != "0.0.0-dev" {
		t.Errorf("default version = %v", info["version"])
	}
	// No client configured: tool calls fail cleanly with isError.
	call := toolCall(t, s, "system_status", nil)
	text, isErr := resultText(t, call)
	if !isErr {
		t.Fatalf("expected isError without a client, got %s", text)
	}
}

// --- test helpers ---

func assertResponseID(t *testing.T, line string, want int) {
	t.Helper()
	var resp map[string]any
	if err := json.Unmarshal([]byte(line), &resp); err != nil {
		t.Fatalf("line is not JSON: %q (%v)", line, err)
	}
	if id, _ := resp["id"].(float64); id != float64(want) {
		t.Errorf("response id = %v, want %d (line=%s)", resp["id"], want, line)
	}
}

// lineBuffer is a concurrency-safe writer/line reader for stdio tests.
type lineBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *lineBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *lineBuffer) pending() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

func (b *lineBuffer) nextLine(t *testing.T) string {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		b.mu.Lock()
		s := b.buf.String()
		if i := strings.IndexByte(s, '\n'); i >= 0 {
			line := s[:i]
			b.buf.Reset()
			b.buf.WriteString(s[i+1:])
			b.mu.Unlock()
			return line
		}
		b.mu.Unlock()
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for a response line; pending=%q", b.pending())
	return ""
}

func itoa(n int) string {
	if n == 0 {
		return "0"
	}
	var buf [20]byte
	i := len(buf)
	for n > 0 {
		i--
		buf[i] = byte('0' + n%10)
		n /= 10
	}
	return string(buf[i:])
}
