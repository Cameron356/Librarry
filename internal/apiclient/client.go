// Package apiclient is a small HTTP client for the Librarry /api/v1 API.
//
// It is shared by the MCP server (internal/mcp) and any other agent tooling
// that talks to a running Librarry daemon. Requests authenticate with the
// x-api-key header (session cookies are for browsers; agents use API keys).
package apiclient

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"
)

const (
	// DefaultBaseURL is used when neither --url nor LIBRARRY_URL is set.
	DefaultBaseURL = "http://127.0.0.1:8787"

	// EnvURL names the environment variable holding the Librarry base URL.
	EnvURL = "LIBRARRY_URL"
	// EnvAPIKey names the environment variable holding the API key.
	EnvAPIKey = "LIBRARRY_API_KEY"
	// EnvAPIKeyFile names the environment variable holding a path to a file
	// that contains the API key (read and trimmed). LIBRARRY_API_KEY wins
	// when both are set.
	EnvAPIKeyFile = "LIBRARRY_API_KEY_FILE"

	// APIPrefix is the API mount point under the base URL.
	APIPrefix = "/api/v1"

	userAgent        = "librarry-apiclient/" + "0.2.0"
	maxResponseBytes = 32 << 20
	defaultTimeout   = 120 * time.Second
)

// ConfigFromEnv resolves the API base URL and API key from flags and the
// environment. Explicit flag values win over environment variables; the URL
// falls back to DefaultBaseURL and the key falls back to $LIBRARRY_API_KEY_FILE.
func ConfigFromEnv(urlFlag, keyFlag string) (baseURL, apiKey string, err error) {
	baseURL = strings.TrimSpace(urlFlag)
	if baseURL == "" {
		baseURL = strings.TrimSpace(os.Getenv(EnvURL))
	}
	if baseURL == "" {
		baseURL = DefaultBaseURL
	}
	baseURL = normalizeBaseURL(baseURL)

	apiKey = strings.TrimSpace(keyFlag)
	if apiKey == "" {
		apiKey = strings.TrimSpace(os.Getenv(EnvAPIKey))
	}
	if apiKey == "" {
		if path := strings.TrimSpace(os.Getenv(EnvAPIKeyFile)); path != "" {
			raw, rerr := os.ReadFile(expandHome(path))
			if rerr != nil {
				return "", "", fmt.Errorf("read %s: %w", EnvAPIKeyFile, rerr)
			}
			apiKey = strings.TrimSpace(string(raw))
		}
	}
	return baseURL, apiKey, nil
}

func normalizeBaseURL(raw string) string {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		raw = DefaultBaseURL
	}
	if !strings.Contains(raw, "://") {
		raw = "http://" + raw
	}
	return strings.TrimRight(raw, "/")
}

func expandHome(p string) string {
	if p == "~" || strings.HasPrefix(p, "~/") {
		if home, err := os.UserHomeDir(); err == nil {
			if p == "~" {
				return home
			}
			return home + p[1:]
		}
	}
	return p
}

// Client is a Librarry API client. It is safe for concurrent use.
type Client struct {
	BaseURL    string
	APIKey     string
	HTTPClient *http.Client
}

// New builds a client for baseURL and apiKey. An empty baseURL uses
// DefaultBaseURL, and a URL without a scheme defaults to http.
func New(baseURL, apiKey string) *Client {
	return &Client{
		BaseURL:    normalizeBaseURL(baseURL),
		APIKey:     strings.TrimSpace(apiKey),
		HTTPClient: &http.Client{Timeout: defaultTimeout},
	}
}

// Response is a decoded HTTP response (status + raw body).
type Response struct {
	Status int
	Body   json.RawMessage
}

// APIError is a non-2xx error returned by Librarry. When the server sent its
// standard {"error":{...}} envelope, Code/Message/Details/RequestID are filled
// from it; otherwise Message carries a snippet of the response body.
type APIError struct {
	Status    int
	Code      string
	Message   string
	Details   json.RawMessage
	RequestID string
}

func (e *APIError) Error() string {
	msg := fmt.Sprintf("librarry API HTTP %d", e.Status)
	if e.Code != "" {
		msg += " " + e.Code
	}
	if e.Message != "" {
		msg += ": " + e.Message
	}
	return msg
}

// Get performs a GET request against path (relative to /api/v1).
func (c *Client) Get(ctx context.Context, path string, query url.Values) (json.RawMessage, error) {
	return c.Do(ctx, http.MethodGet, path, query, nil)
}

// Post performs a POST request with an optional JSON body.
func (c *Client) Post(ctx context.Context, path string, body any) (json.RawMessage, error) {
	return c.Do(ctx, http.MethodPost, path, nil, body)
}

// Patch performs a PATCH request with a JSON body.
func (c *Client) Patch(ctx context.Context, path string, body any) (json.RawMessage, error) {
	return c.Do(ctx, http.MethodPatch, path, nil, body)
}

// Delete performs a DELETE request with optional query parameters.
func (c *Client) Delete(ctx context.Context, path string, query url.Values) (json.RawMessage, error) {
	return c.Do(ctx, http.MethodDelete, path, query, nil)
}

// Do performs an HTTP request and returns the response body as raw JSON.
// Non-2xx responses are returned as *APIError. Successful responses with an
// empty body (e.g. 204 No Content) are returned as {"ok":true}.
func (c *Client) Do(ctx context.Context, method, path string, query url.Values, body any) (json.RawMessage, error) {
	resp, err := c.DoRaw(ctx, method, path, query, body)
	if err != nil {
		return nil, err
	}
	if resp.Status >= 400 {
		return nil, newAPIError(resp.Status, resp.Body)
	}
	if len(bytes.TrimSpace(resp.Body)) == 0 {
		return json.RawMessage(`{"ok":true}`), nil
	}
	return resp.Body, nil
}

// DoRaw performs an HTTP request and returns the status and raw body without
// interpreting non-2xx statuses. Only transport and non-JSON responses are
// returned as errors. Use this for endpoints whose error status still carries
// a meaningful JSON payload (e.g. /system/health returning 503).
func (c *Client) DoRaw(ctx context.Context, method, path string, query url.Values, body any) (*Response, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	method = strings.ToUpper(strings.TrimSpace(method))
	if method == "" {
		return nil, errors.New("apiclient: method is required")
	}
	path = strings.TrimSpace(path)
	if path == "" {
		return nil, errors.New("apiclient: path is required")
	}
	if !strings.HasPrefix(path, "/") {
		path = "/" + path
	}
	if path != APIPrefix && !strings.HasPrefix(path, APIPrefix+"/") {
		path = APIPrefix + path
	}
	base := c.BaseURL
	if base == "" {
		base = DefaultBaseURL
	}
	u := strings.TrimRight(base, "/") + path
	if len(query) > 0 {
		u += "?" + query.Encode()
	}
	var rdr io.Reader
	if body != nil {
		raw, err := json.Marshal(body)
		if err != nil {
			return nil, fmt.Errorf("apiclient: encode request body: %w", err)
		}
		rdr = bytes.NewReader(raw)
	}
	req, err := http.NewRequestWithContext(ctx, method, u, rdr)
	if err != nil {
		return nil, fmt.Errorf("apiclient: build request: %w", err)
	}
	req.Header.Set("Accept", "application/json")
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if c.APIKey != "" {
		req.Header.Set("x-api-key", c.APIKey)
	}
	req.Header.Set("User-Agent", userAgent)
	hc := c.HTTPClient
	if hc == nil {
		hc = &http.Client{Timeout: defaultTimeout}
	}
	res, err := hc.Do(req)
	if err != nil {
		return nil, fmt.Errorf("apiclient: %s %s: %w", method, path, err)
	}
	defer res.Body.Close()
	data, err := io.ReadAll(io.LimitReader(res.Body, maxResponseBytes))
	if err != nil {
		return nil, fmt.Errorf("apiclient: read response: %w", err)
	}
	trimmed := bytes.TrimSpace(data)
	if len(trimmed) > 0 && !json.Valid(trimmed) {
		snippet := string(trimmed)
		if len(snippet) > 512 {
			snippet = snippet[:512]
		}
		if res.StatusCode >= 400 {
			return &Response{Status: res.StatusCode, Body: nil}, newAPIErrorWithSnippet(res.StatusCode, snippet)
		}
		return nil, fmt.Errorf("apiclient: non-JSON response from %s %s (HTTP %d)", method, path, res.StatusCode)
	}
	return &Response{Status: res.StatusCode, Body: json.RawMessage(trimmed)}, nil
}

// ErrorFromResponse converts a non-2xx status and body into *APIError, decoding
// the standard {"error":{...}} envelope when present.
func ErrorFromResponse(status int, body json.RawMessage) *APIError {
	return newAPIError(status, body)
}

func newAPIError(status int, body []byte) *APIError {
	e := &APIError{Status: status}
	var env struct {
		Error struct {
			Code      string          `json:"code"`
			Message   string          `json:"message"`
			Details   json.RawMessage `json:"details"`
			RequestID string          `json:"request_id"`
		} `json:"error"`
	}
	if err := json.Unmarshal(bytes.TrimSpace(body), &env); err == nil && (env.Error.Code != "" || env.Error.Message != "") {
		e.Code = env.Error.Code
		e.Message = env.Error.Message
		e.Details = env.Error.Details
		e.RequestID = env.Error.RequestID
		return e
	}
	return newAPIErrorWithSnippet(status, string(bytes.TrimSpace(body)))
}

func newAPIErrorWithSnippet(status int, snippet string) *APIError {
	msg := strings.TrimSpace(snippet)
	if len(msg) > 512 {
		msg = msg[:512]
	}
	if msg == "" {
		msg = http.StatusText(status)
	}
	return &APIError{Status: status, Message: msg}
}
