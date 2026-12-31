package torznab

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/Cameron356/librarry/internal/store"
)

// Error is a non-2xx indexer response with a scrubbed body snippet.
type Error struct {
	Status  int
	Indexer string
	Body    string
}

func (e *Error) Error() string {
	if e.Body == "" {
		return fmt.Sprintf("HTTP %d", e.Status)
	}
	return fmt.Sprintf("HTTP %d: %s", e.Status, e.Body)
}

var apiKeyParamRe = regexp.MustCompile(`(?i)apikey=[^&\s]+`)

// ScrubSecret removes the API key and apikey= query values from a message.
func ScrubSecret(msg, key string) string {
	if key != "" {
		msg = strings.ReplaceAll(msg, key, "••••")
	}
	return apiKeyParamRe.ReplaceAllString(msg, "apikey=••••")
}

// Release is one parsed search result from the indexer.
type Release struct {
	ID          string
	Indexer     string
	IndexerID   int64
	Kind        string
	GUID        string
	Title       string
	Author      string
	Format      string
	Language    string
	Year        int
	SizeBytes   int64
	Categories  []int
	PublishDate *time.Time
	Protocol    string
	InfoURL     string
	InfoHash    string
	MD5         string
	MagnetURL   string
	Link        string
	Seeders     *int
	Leechers    *int
	Grabs       *int
	Attrs       map[string]string
}

// Query describes one search request.
type Query struct {
	Query, Title, Author string
	Categories           []int
	Limit, Offset        int
	Interactive          bool
}

// TestResult is the outcome of an indexer connectivity test.
type TestResult struct {
	OK        bool           `json:"ok"`
	Message   string         `json:"message"`
	ElapsedMS int64          `json:"elapsed_ms"`
	Details   map[string]any `json:"details"`
}

// Client talks Torznab/Newznab (including Prowlarr's per-indexer proxy).
type Client struct {
	row     *store.Indexer
	extra   map[string]any
	cats    []int
	key     string
	timeout time.Duration
	capsTTL time.Duration
	http    *http.Client
	Now     func() time.Time
}

// New builds a torznab client for an indexer row. cfg may be nil.
func New(row *store.Indexer, _ any) *Client {
	c := &Client{
		row:     row,
		key:     row.APIKey,
		timeout: 20 * time.Second,
		capsTTL: 86400 * time.Second,
		Now:     time.Now,
	}
	c.extra = map[string]any{}
	_ = json.Unmarshal([]byte(row.Extra), &c.extra)
	c.cats = parseCats(row.Categories)
	return c
}

func (c *Client) now() time.Time {
	if c.Now != nil {
		return c.Now()
	}
	return time.Now()
}

// SetRequestTimeout overrides the per-request timeout.
func (c *Client) SetRequestTimeout(d time.Duration) {
	if d > 0 {
		c.timeout = d
	}
}

// SetCapsCacheTTL overrides the capabilities cache TTL.
func (c *Client) SetCapsCacheTTL(d time.Duration) {
	c.capsTTL = d
}

// SetHTTPClient overrides the HTTP client (tests).
func (c *Client) SetHTTPClient(h *http.Client) { c.http = h }

func (c *Client) httpClient() *http.Client {
	if c.http != nil {
		return c.http
	}
	return &http.Client{Timeout: c.timeout}
}

func parseCats(raw string) []int {
	out := []int{}
	if strings.TrimSpace(raw) != "" {
		var v []int
		if json.Unmarshal([]byte(raw), &v) == nil && len(v) > 0 {
			out = v
		}
	}
	if len(out) == 0 {
		out = []int{7000}
	}
	return out
}

func extraInts(v any) []int {
	out := []int{}
	switch t := v.(type) {
	case []any:
		for _, x := range t {
			switch n := x.(type) {
			case float64:
				out = append(out, int(n))
			case int:
				out = append(out, n)
			case string:
				if i, err := strconv.Atoi(strings.TrimSpace(n)); err == nil {
					out = append(out, i)
				}
			}
		}
	case []int:
		out = append(out, t...)
	case float64:
		out = append(out, int(t))
	}
	return out
}

func extraBool(m map[string]any, key string) bool {
	v, ok := m[key]
	if !ok || v == nil {
		return false
	}
	switch t := v.(type) {
	case bool:
		return t
	case string:
		s := strings.ToLower(strings.TrimSpace(t))
		return s == "true" || s == "1" || s == "yes"
	case float64:
		return t != 0
	}
	return false
}

func extraString(m map[string]any, key string) string {
	if v, ok := m[key].(string); ok {
		return strings.TrimSpace(v)
	}
	return ""
}

func extraInt(m map[string]any, key string) int {
	switch t := m[key].(type) {
	case float64:
		return int(t)
	case int:
		return t
	case string:
		if n, err := strconv.Atoi(strings.TrimSpace(t)); err == nil {
			return n
		}
	}
	return 0
}

func (c *Client) baseURL() (string, error) {
	raw := strings.TrimSpace(c.row.URL)
	if raw == "" {
		return "", errors.New("url is empty")
	}
	u, err := url.Parse(raw)
	if err != nil {
		return "", fmt.Errorf("invalid url: %v", err)
	}
	path := strings.TrimRight(u.Path, "/")
	if path == "" || path == "/" {
		ap := strings.TrimSpace(c.row.APIPath)
		if ap == "" {
			ap = "/api"
		}
		if !strings.HasPrefix(ap, "/") {
			ap = "/" + ap
		}
		u.Path = strings.TrimRight(ap, "/")
	} else {
		u.Path = path
	}
	u.RawQuery = ""
	u.Fragment = ""
	return strings.TrimRight(u.String(), "/"), nil
}

func (c *Client) timeoutDur() time.Duration {
	if c.timeout > 0 {
		return c.timeout
	}
	return 20 * time.Second
}

func (c *Client) protocol() string {
	p := "torrent"
	if c.row.Kind == "newznab" {
		p = "nzb"
	}
	if ov := strings.ToLower(extraString(c.extra, "protocol")); ov != "" {
		switch ov {
		case "usenet", "nzb", "newznab":
			p = "nzb"
		case "torrent", "torznab":
			p = "torrent"
		}
	}
	return p
}

func (c *Client) fetch(ctx context.Context, params url.Values) ([]byte, int, error) {
	base, err := c.baseURL()
	if err != nil {
		return nil, 0, err
	}
	if c.key != "" {
		params.Set("apikey", c.key)
	}
	params.Set("extended", "1")
	u := base
	if strings.Contains(base, "?") {
		u += "&" + params.Encode()
	} else {
		u += "?" + params.Encode()
	}
	cctx, cancel := context.WithTimeout(ctx, c.timeoutDur())
	defer cancel()
	req, err := http.NewRequestWithContext(cctx, "GET", u, nil)
	if err != nil {
		return nil, 0, errors.New(ScrubSecret(err.Error(), c.key))
	}
	req.Header.Set("User-Agent", "librarry/0.3")
	if c.key != "" {
		req.Header.Set("X-Api-Key", c.key)
	}
	resp, err := c.httpClient().Do(req)
	if err != nil {
		return nil, 0, errors.New(ScrubSecret(err.Error(), c.key))
	}
	defer resp.Body.Close()
	body, rerr := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
	if rerr != nil {
		return nil, resp.StatusCode, errors.New(ScrubSecret(rerr.Error(), c.key))
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		snippet := strings.TrimSpace(string(body))
		snippet = ScrubSecret(snippet, c.key)
		if len(snippet) > 20 {
			snippet = snippet[:20]
		}
		return nil, resp.StatusCode, &Error{Status: resp.StatusCode, Indexer: c.row.Name, Body: snippet}
	}
	return body, resp.StatusCode, nil
}

// ---- caps cache (shared in-memory, keyed by indexer id + updated_at) ----

type capsCacheEntry struct {
	key string
	at  time.Time
	doc *capDoc
}

var (
	capsMu    sync.Mutex
	capsCache = map[int64]capsCacheEntry{}
)

// ResetCapsCache clears the caps cache (tests).
func ResetCapsCache() {
	capsMu.Lock()
	capsCache = map[int64]capsCacheEntry{}
	capsMu.Unlock()
}

func (c *Client) cacheKey() string {
	return fmt.Sprintf("%d:%s", c.row.ID, c.row.UpdatedAt)
}

func (c *Client) getCachedCaps() *capDoc {
	if c.capsTTL <= 0 {
		return nil
	}
	capsMu.Lock()
	defer capsMu.Unlock()
	e, ok := capsCache[c.row.ID]
	if !ok || e.doc == nil || e.key != c.cacheKey() {
		return nil
	}
	if c.now().Sub(e.at) > c.capsTTL {
		return nil
	}
	return e.doc
}

func (c *Client) putCachedCaps(doc *capDoc) {
	if c.capsTTL <= 0 || doc == nil {
		return
	}
	capsMu.Lock()
	capsCache[c.row.ID] = capsCacheEntry{key: c.cacheKey(), at: c.now(), doc: doc}
	capsMu.Unlock()
}

func (c *Client) fetchCaps(ctx context.Context, force bool) (*capDoc, error) {
	if !force {
		if doc := c.getCachedCaps(); doc != nil {
			return doc, nil
		}
	}
	params := url.Values{}
	params.Set("t", "caps")
	body, status, err := c.fetch(ctx, params)
	if err != nil {
		return nil, err
	}
	doc, perr := parseCapsBytes(body)
	if perr != nil {
		// Keep status alongside parse failure for test messages.
		return nil, &capsError{status: status, err: perr}
	}
	doc.Status = status
	c.putCachedCaps(doc)
	return doc, nil
}

type capsError struct {
	status int
	err    error
}

func (e *capsError) Error() string { return e.err.Error() }
func (e *capsError) Unwrap() error { return e.err }

// Capabilities returns the cached capabilities (or fetches them).
func (c *Client) Capabilities(ctx context.Context) (Capabilities, error) {
	doc, err := c.fetchCaps(ctx, false)
	if err != nil {
		return Capabilities{}, err
	}
	return doc.capabilities(c.protocol()), nil
}

// Search runs t=search (or booksearch when enabled and supported).
func (c *Client) Search(ctx context.Context, q Query) ([]Release, error) {
	caps, cerr := c.Capabilities(ctx)
	useCaps := cerr == nil
	maxLimit := 0
	if useCaps && caps.MaxLimit > 0 {
		maxLimit = caps.MaxLimit
	}
	limit := q.Limit
	if limit <= 0 {
		limit = extraInt(c.extra, "limit")
	}
	if limit <= 0 {
		limit = 100
	}
	if maxLimit > 0 && limit > maxLimit {
		limit = maxLimit
	}
	cats := q.Categories
	if len(cats) == 0 {
		cats = append(cats, c.cats...)
		cats = append(cats, extraInts(c.extra["category_extra"])...)
	}
	catStr := intsToCSV(cats)

	if extraBool(c.extra, "use_booksearch") && useCaps && caps.BookSearch {
		rel, err := c.searchBooksearch(ctx, q, catStr, limit, maxLimit)
		if err == nil && len(rel) > 0 {
			return rel, nil
		}
		if err != nil {
			// Only fall back on 4xx; other errors propagate.
			var apiErr *Error
			if !errors.As(err, &apiErr) || apiErr.Status < 400 || apiErr.Status >= 500 {
				return nil, err
			}
		}
	}
	return c.searchQuery(ctx, q, catStr, limit)
}

func (c *Client) searchQuery(ctx context.Context, q Query, catStr string, limit int) ([]Release, error) {
	params := url.Values{}
	params.Set("t", "search")
	params.Set("q", strings.TrimSpace(q.Query))
	if catStr != "" {
		params.Set("cat", catStr)
	}
	params.Set("limit", strconv.Itoa(limit))
	params.Set("offset", strconv.Itoa(q.Offset))
	body, _, err := c.fetch(ctx, params)
	if err != nil {
		return nil, err
	}
	return ParseSearch(body, parseParams{IndexerID: c.row.ID, IndexerName: c.row.Name, Kind: c.row.Kind, APIKey: c.key})
}

func (c *Client) searchBooksearch(ctx context.Context, q Query, catStr string, limit, maxLimit int) ([]Release, error) {
	params := url.Values{}
	params.Set("t", "booksearch")
	title := strings.TrimSpace(q.Title)
	if title == "" {
		title = strings.TrimSpace(q.Query)
	}
	params.Set("title", title)
	if strings.TrimSpace(q.Author) != "" {
		params.Set("author", strings.TrimSpace(q.Author))
	}
	if catStr != "" {
		params.Set("cat", catStr)
	}
	params.Set("limit", strconv.Itoa(limit))
	params.Set("offset", strconv.Itoa(q.Offset))
	body, _, err := c.fetch(ctx, params)
	if err != nil {
		return nil, err
	}
	return ParseSearch(body, parseParams{IndexerID: c.row.ID, IndexerName: c.row.Name, Kind: c.row.Kind, APIKey: c.key})
}

func intsToCSV(vals []int) string {
	seen := map[int]bool{}
	parts := []string{}
	for _, v := range vals {
		if v == 0 || seen[v] {
			continue
		}
		seen[v] = true
		parts = append(parts, strconv.Itoa(v))
	}
	return strings.Join(parts, ",")
}

// GetURL builds the t=get download URL for a guid (phase 4 seam).
func (c *Client) GetURL(guid string) (string, error) {
	base, err := c.baseURL()
	if err != nil {
		return "", err
	}
	params := url.Values{}
	params.Set("t", "get")
	params.Set("id", guid)
	if c.key != "" {
		params.Set("apikey", c.key)
	}
	sep := "?"
	if strings.Contains(base, "?") {
		sep = "&"
	}
	return base + sep + params.Encode(), nil
}

// Test fetches caps and reports the rich details shape from the spec.
func (c *Client) Test(ctx context.Context) TestResult {
	start := time.Now()
	res := TestResult{OK: false, Message: "", Details: map[string]any{}, ElapsedMS: 0}
	defer func() { res.ElapsedMS = time.Since(start).Milliseconds() }()
	base, err := c.baseURL()
	if err != nil {
		if err.Error() == "url is empty" {
			res.Message = "url is empty"
		} else {
			res.Message = ScrubSecret(err.Error(), c.key)
		}
		return res
	}
	host := ""
	if u, perr := url.Parse(base); perr == nil {
		host = u.Host
	}
	doc, err := c.fetchCaps(ctx, true)
	if err != nil {
		var apiErr *Error
		var ce *capsError
		if errors.As(err, &apiErr) {
			res.Details["status"] = apiErr.Status
			res.Message = fmt.Sprintf("HTTP %d", apiErr.Status)
		} else if errors.As(err, &ce) {
			res.Details["status"] = ce.status
			res.Message = ScrubSecret(ce.Error(), c.key)
		} else {
			res.Message = ScrubSecret(err.Error(), c.key)
		}
		res.Details["url_host"] = host
		return res
	}
	proto := c.protocol()
	res.OK = true
	res.Message = "caps ok"
	res.Details = map[string]any{
		"status":         doc.Status,
		"url_host":       host,
		"protocol":       proto,
		"server":         map[string]any{"title": doc.ServerTitle, "version": doc.ServerVersion},
		"limits":         map[string]any{"default": doc.DefaultLimit, "max": doc.MaxLimit},
		"searching":      map[string]any{"search": doc.Search, "booksearch": doc.BookSearch, "tvsearch": doc.TVSearch},
		"categories":     doc.Categories,
		"category_count": len(doc.Categories),
	}
	return res
}
