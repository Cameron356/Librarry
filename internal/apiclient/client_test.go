package apiclient

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestConfigFromEnvDefaults(t *testing.T) {
	t.Setenv(EnvURL, "")
	t.Setenv(EnvAPIKey, "")
	t.Setenv(EnvAPIKeyFile, "")
	baseURL, key, err := ConfigFromEnv("", "")
	if err != nil {
		t.Fatalf("ConfigFromEnv: %v", err)
	}
	if baseURL != DefaultBaseURL {
		t.Errorf("baseURL = %q, want %q", baseURL, DefaultBaseURL)
	}
	if key != "" {
		t.Errorf("key = %q, want empty", key)
	}
}

func TestConfigFromEnvPrecedence(t *testing.T) {
	keyFile := filepath.Join(t.TempDir(), "key")
	if err := os.WriteFile(keyFile, []byte("  file-key\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	t.Setenv(EnvURL, "http://env.example:1234/")
	t.Setenv(EnvAPIKey, "")
	t.Setenv(EnvAPIKeyFile, keyFile)
	baseURL, key, err := ConfigFromEnv("", "")
	if err != nil {
		t.Fatalf("ConfigFromEnv: %v", err)
	}
	if baseURL != "http://env.example:1234" {
		t.Errorf("baseURL = %q", baseURL)
	}
	if key != "file-key" {
		t.Errorf("key from file = %q, want file-key", key)
	}

	// LIBRARRY_API_KEY wins over the key file.
	t.Setenv(EnvAPIKey, "env-key")
	if _, key, err = ConfigFromEnv("", ""); err != nil || key != "env-key" {
		t.Errorf("key = %q, err = %v; want env-key", key, err)
	}

	// Explicit flags win over the environment.
	baseURL, key, err = ConfigFromEnv("127.0.0.1:9999", "flag-key")
	if err != nil {
		t.Fatalf("ConfigFromEnv: %v", err)
	}
	if baseURL != "http://127.0.0.1:9999" {
		t.Errorf("baseURL = %q, want http://127.0.0.1:9999", baseURL)
	}
	if key != "flag-key" {
		t.Errorf("key = %q, want flag-key", key)
	}
}

func TestConfigFromEnvMissingKeyFile(t *testing.T) {
	t.Setenv(EnvURL, "")
	t.Setenv(EnvAPIKey, "")
	t.Setenv(EnvAPIKeyFile, filepath.Join(t.TempDir(), "does-not-exist"))
	if _, _, err := ConfigFromEnv("", ""); err == nil {
		t.Fatal("expected an error for a missing key file")
	}
}

type recordedRequest struct {
	Method      string
	Path        string
	RawQuery    string
	APIKey      string
	ContentType string
	Accept      string
	UserAgent   string
	Body        string
}

func newRecordedServer(t *testing.T, handler func(w http.ResponseWriter, r *http.Request)) (*httptest.Server, *[]recordedRequest) {
	t.Helper()
	var reqs []recordedRequest
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		reqs = append(reqs, recordedRequest{
			Method:      r.Method,
			Path:        r.URL.Path,
			RawQuery:    r.URL.RawQuery,
			APIKey:      r.Header.Get("x-api-key"),
			ContentType: r.Header.Get("Content-Type"),
			Accept:      r.Header.Get("Accept"),
			UserAgent:   r.Header.Get("User-Agent"),
			Body:        string(body),
		})
		handler(w, r)
	}))
	t.Cleanup(srv.Close)
	return srv, &reqs
}

func TestClientGetPostHeadersAndBody(t *testing.T) {
	srv, reqs := newRecordedServer(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"id":7,"name":"Mistborn"}`))
	})
	c := New(srv.URL, "secret-key")

	q := url.Values{"monitored": {"true"}, "q": {"mist"}}
	raw, err := c.Get(context.Background(), "/series/7", q)
	if err != nil {
		t.Fatalf("Get: %v", err)
	}
	if string(raw) != `{"id":7,"name":"Mistborn"}` {
		t.Errorf("body = %s", raw)
	}

	raw, err = c.Post(context.Background(), "/series", map[string]any{"name": "Stormlight"})
	if err != nil {
		t.Fatalf("Post: %v", err)
	}
	if string(raw) != `{"id":7,"name":"Mistborn"}` {
		t.Errorf("body = %s", raw)
	}

	if len(*reqs) != 2 {
		t.Fatalf("requests = %d, want 2", len(*reqs))
	}
	first := (*reqs)[0]
	if first.Method != http.MethodGet || first.Path != "/api/v1/series/7" {
		t.Errorf("first request = %s %s", first.Method, first.Path)
	}
	if first.RawQuery != "monitored=true&q=mist" {
		t.Errorf("query = %q", first.RawQuery)
	}
	if first.APIKey != "secret-key" {
		t.Errorf("x-api-key = %q", first.APIKey)
	}
	if first.Accept != "application/json" {
		t.Errorf("Accept = %q", first.Accept)
	}
	if !strings.HasPrefix(first.UserAgent, "librarry-apiclient/") {
		t.Errorf("User-Agent = %q", first.UserAgent)
	}
	second := (*reqs)[1]
	if second.Method != http.MethodPost || second.Path != "/api/v1/series" {
		t.Errorf("second request = %s %s", second.Method, second.Path)
	}
	if second.ContentType != "application/json" {
		t.Errorf("Content-Type = %q", second.ContentType)
	}
	if second.Body != `{"name":"Stormlight"}` {
		t.Errorf("body = %s", second.Body)
	}
}

func TestClientNoKeySendsNoHeader(t *testing.T) {
	srv, reqs := newRecordedServer(t, func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"status":"ok"}`))
	})
	c := New(srv.URL, "")
	if _, err := c.Get(context.Background(), "/system/health", nil); err != nil {
		t.Fatalf("Get: %v", err)
	}
	if (*reqs)[0].APIKey != "" {
		t.Errorf("x-api-key sent without a key: %q", (*reqs)[0].APIKey)
	}
}

func TestClientNoContentBecomesOK(t *testing.T) {
	srv, _ := newRecordedServer(t, func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	})
	c := New(srv.URL, "k")
	raw, err := c.Delete(context.Background(), "/queue/3", nil)
	if err != nil {
		t.Fatalf("Delete: %v", err)
	}
	if string(raw) != `{"ok":true}` {
		t.Errorf("body = %s, want {\"ok\":true}", raw)
	}
}

func TestClientAPIErrorEnvelope(t *testing.T) {
	srv, _ := newRecordedServer(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusNotFound)
		_, _ = w.Write([]byte(`{"error":{"code":"not_found","message":"series not found","status":404,"details":{"field":"id"},"request_id":"req-42"}}`))
	})
	c := New(srv.URL, "k")
	_, err := c.Get(context.Background(), "/series/999", nil)
	if err == nil {
		t.Fatal("expected an error")
	}
	var apiErr *APIError
	if !errors.As(err, &apiErr) {
		t.Fatalf("error is %T, want *APIError", err)
	}
	if apiErr.Status != 404 || apiErr.Code != "not_found" || apiErr.Message != "series not found" || apiErr.RequestID != "req-42" {
		t.Errorf("APIError = %+v", apiErr)
	}
	var details map[string]any
	if err := json.Unmarshal(apiErr.Details, &details); err != nil || details["field"] != "id" {
		t.Errorf("details = %s (err %v)", apiErr.Details, err)
	}
	if !strings.Contains(apiErr.Error(), "404") || !strings.Contains(apiErr.Error(), "series not found") {
		t.Errorf("Error() = %q", apiErr.Error())
	}
}

func TestClientNonJSONErrorBody(t *testing.T) {
	srv, _ := newRecordedServer(t, func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusBadGateway)
		_, _ = w.Write([]byte("upstream exploded"))
	})
	c := New(srv.URL, "k")
	_, err := c.Get(context.Background(), "/system/status", nil)
	var apiErr *APIError
	if !errors.As(err, &apiErr) {
		t.Fatalf("error = %v, want *APIError", err)
	}
	if apiErr.Status != 502 || !strings.Contains(apiErr.Message, "upstream exploded") {
		t.Errorf("APIError = %+v", apiErr)
	}
}

func TestClientNonJSONSuccessIsError(t *testing.T) {
	srv, _ := newRecordedServer(t, func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte("<html>not json</html>"))
	})
	c := New(srv.URL, "k")
	if _, err := c.Get(context.Background(), "/system/status", nil); err == nil {
		t.Fatal("expected an error for a non-JSON 200 response")
	}
}

func TestClientBasePathAndDoRaw(t *testing.T) {
	srv, reqs := newRecordedServer(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusServiceUnavailable)
		_, _ = w.Write([]byte(`{"status":"error","version":"0.2.0","checks":[]}`))
	})
	c := New(srv.URL+"/librarry/", "k")
	resp, err := c.DoRaw(context.Background(), http.MethodGet, "/system/health", nil, nil)
	if err != nil {
		t.Fatalf("DoRaw: %v", err)
	}
	if resp.Status != http.StatusServiceUnavailable {
		t.Errorf("status = %d", resp.Status)
	}
	if !strings.Contains(string(resp.Body), `"status":"error"`) {
		t.Errorf("body = %s", resp.Body)
	}
	if (*reqs)[0].Path != "/librarry/api/v1/system/health" {
		t.Errorf("path = %q", (*reqs)[0].Path)
	}
}

func TestClientTransportError(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
	url := srv.URL
	srv.Close()
	c := New(url, "k")
	if _, err := c.Get(context.Background(), "/system/status", nil); err == nil {
		t.Fatal("expected a transport error")
	}
}
