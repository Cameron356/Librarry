// Package hardcover is a small typed GraphQL client for the Hardcover metadata
// API (series lookup and series volume lists). It is optional: without a token
// every call reports ErrNoToken so callers can fall back cleanly.
package hardcover

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/Cameron356/librarry/internal/config"
)

const DefaultEndpoint = "https://api.hardcover.app/v1/graphql"

// ErrNoToken is returned by calls when no Hardcover token is configured.
var ErrNoToken = errors.New("hardcover token not configured")

// ErrNotFound is returned when a series id has no matching Hardcover row.
var ErrNotFound = errors.New("hardcover series not found")

// Token resolves the Hardcover API token from environment, config or the token
// file. The token is never logged.
func Token(cfg *config.Settings) string {
	for _, k := range []string{"HARDCOVER_TOKEN", "BOOK_ACQUIRE_HARDCOVER_TOKEN"} {
		if v := strings.TrimSpace(os.Getenv(k)); v != "" {
			return v
		}
	}
	if cfg != nil && strings.TrimSpace(cfg.HardcoverToken) != "" {
		return strings.TrimSpace(cfg.HardcoverToken)
	}
	// When a config is provided but no token path was resolved, treat Hardcover
	// as unconfigured (tests/partial configs must not pick up a stray token).
	path := ""
	if cfg == nil {
		path = config.DefaultHardcoverTokenPath()
	} else {
		path = strings.TrimSpace(cfg.HardcoverTokenPath)
	}
	if path == "" {
		return ""
	}
	path = config.ExpandUser(path)
	raw, err := os.ReadFile(path)
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(raw))
}

// Client talks to the Hardcover GraphQL endpoint.
type Client struct {
	Endpoint   string
	Token      string
	HTTPClient *http.Client
}

// New builds a client from config. A missing token yields a disabled client.
func New(cfg *config.Settings) *Client {
	endpoint := DefaultEndpoint
	if cfg != nil && strings.TrimSpace(cfg.HardcoverAPIURL) != "" {
		endpoint = strings.TrimSpace(cfg.HardcoverAPIURL)
	}
	return &Client{
		Endpoint:   endpoint,
		Token:      Token(cfg),
		HTTPClient: &http.Client{Timeout: 15 * time.Second},
	}
}

// NewWithToken builds a client with explicit endpoint/token (tests).
func NewWithToken(endpoint, token string, hc *http.Client) *Client {
	if endpoint == "" {
		endpoint = DefaultEndpoint
	}
	if hc == nil {
		hc = &http.Client{Timeout: 15 * time.Second}
	}
	return &Client{Endpoint: endpoint, Token: token, HTTPClient: hc}
}

// Enabled reports whether the client has a token and can make calls.
func (c *Client) Enabled() bool {
	return c != nil && strings.TrimSpace(c.Token) != "" && strings.TrimSpace(c.Endpoint) != ""
}

// SeriesHit is a search result document for a series.
type SeriesHit struct {
	ID          int64
	Name        string
	IsCompleted bool
	BooksCount  int
	Books       []Volume
}

// Series is the detail payload for one Hardcover series.
type Series struct {
	ID                int64
	Name              string
	BooksCount        int
	PrimaryBooksCount int
	IsCompleted       bool
	Volumes           []Volume
}

// Volume is one book_series row (position is community data; 2.5 exists).
// CanonicalID is nil for the canonical/primary edition of a work; translations
// and alternate editions point it at the canonical book's id.
type Volume struct {
	Position    float64
	Title       string
	BookID      int64
	CanonicalID *int64
}

// IsCanonical reports whether this row is the canonical edition of a work.
func (v Volume) IsCanonical() bool { return v.CanonicalID == nil }

type gqlError struct {
	Message string `json:"message"`
}

type gqlResponse struct {
	Data   json.RawMessage `json:"data"`
	Errors []gqlError      `json:"errors"`
}

func (c *Client) do(ctx context.Context, query string, variables map[string]any, out any) error {
	if !c.Enabled() {
		return ErrNoToken
	}
	payload := map[string]any{"query": query}
	if variables != nil {
		payload["variables"] = variables
	}
	body, err := json.Marshal(payload)
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.Endpoint, bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+c.Token)
	// Never let the token leak through a malformed URL error.
	hc := c.HTTPClient
	if hc == nil {
		hc = &http.Client{Timeout: 15 * time.Second}
	}
	resp, err := hc.Do(req)
	if err != nil {
		return fmt.Errorf("hardcover request failed: %s", c.scrub(err.Error()))
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if err != nil {
		return err
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return fmt.Errorf("hardcover HTTP %d: %s", resp.StatusCode, c.scrub(truncate(string(raw), 200)))
	}
	var env gqlResponse
	if err := json.Unmarshal(raw, &env); err != nil {
		return fmt.Errorf("hardcover response: %w", err)
	}
	if len(env.Errors) > 0 {
		return fmt.Errorf("hardcover gql error: %s", c.scrub(env.Errors[0].Message))
	}
	if len(env.Data) == 0 {
		return errors.New("hardcover empty response")
	}
	if err := json.Unmarshal(env.Data, out); err != nil {
		return fmt.Errorf("hardcover data: %w", err)
	}
	return nil
}

func (c *Client) scrub(s string) string {
	if c != nil && c.Token != "" {
		s = strings.ReplaceAll(s, c.Token, "••••")
	}
	return s
}

func truncate(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n]
}

// SearchSeries searches Hardcover for series matching query.
func (c *Client) SearchSeries(ctx context.Context, query string) ([]SeriesHit, error) {
	const q = `query SearchSeries($query: String!) {
  search(query: $query, query_type: "Series") {
    results
  }
}`
	var data struct {
		Search struct {
			Results json.RawMessage `json:"results"`
		} `json:"search"`
	}
	if err := c.do(ctx, q, map[string]any{"query": query}, &data); err != nil {
		return nil, err
	}
	return parseSearchResults(data.Search.Results), nil
}

// GetSeries fetches one series with its volume list by Hardcover series id.
func (c *Client) GetSeries(ctx context.Context, id int64) (*Series, error) {
	const q = `query SeriesByID($id: Int!) {
  series(where: {id: {_eq: $id}}) {
    name
    books_count
    primary_books_count
    is_completed
    book_series(order_by: {position: asc}) {
      position
      book { id title canonical_id }
    }
  }
}`
	var data struct {
		Series json.RawMessage `json:"series"`
	}
	if err := c.do(ctx, q, map[string]any{"id": id}, &data); err != nil {
		return nil, err
	}
	raw := data.Series
	if len(raw) == 0 {
		return nil, ErrNotFound
	}
	var list []json.RawMessage
	if err := json.Unmarshal(raw, &list); err != nil {
		// Some responses may return an object instead of an array.
		var obj map[string]json.RawMessage
		if oerr := json.Unmarshal(raw, &obj); oerr != nil {
			return nil, fmt.Errorf("hardcover series shape: %w", err)
		}
		if len(obj) == 0 {
			return nil, ErrNotFound
		}
		list = []json.RawMessage{raw}
	}
	if len(list) == 0 {
		return nil, ErrNotFound
	}
	s, err := parseRawSeries(list[0])
	if err != nil {
		return nil, err
	}
	s.ID = id
	return s, nil
}

func parseRawSeries(raw json.RawMessage) (*Series, error) {
	var m map[string]json.RawMessage
	if err := json.Unmarshal(raw, &m); err != nil {
		return nil, err
	}
	out := &Series{}
	out.Name = rawString(m["name"])
	out.BooksCount = rawInt(m["books_count"])
	out.PrimaryBooksCount = rawInt(m["primary_books_count"])
	out.IsCompleted = rawBool(m["is_completed"])
	if v, ok := rawIntOK(m["id"]); ok {
		out.ID = v
	}
	var bsr []struct {
		Position *float64 `json:"position"`
		Book     *struct {
			ID          json.RawMessage `json:"id"`
			Title       string          `json:"title"`
			CanonicalID json.RawMessage `json:"canonical_id"`
		} `json:"book"`
	}
	if rawBS := m["book_series"]; len(rawBS) > 0 {
		if err := json.Unmarshal(rawBS, &bsr); err == nil {
			for _, row := range bsr {
				title := ""
				var bookID int64
				if row.Book != nil {
					title = strings.TrimSpace(row.Book.Title)
					if id, ok := rawIntOK(row.Book.ID); ok {
						bookID = id
					}
				}
				if title == "" {
					continue
				}
				pos := 0.0
				if row.Position != nil {
					pos = *row.Position
				}
				vol := Volume{Position: pos, Title: title, BookID: bookID}
				if row.Book != nil {
					vol.CanonicalID = rawNullableInt(row.Book.CanonicalID)
				}
				out.Volumes = append(out.Volumes, vol)
			}
		}
	}
	return out, nil
}

// rawNullableInt parses a nullable GraphQL integer: null/missing -> nil, a
// number (or numeric string) -> pointer.
func rawNullableInt(raw json.RawMessage) *int64 {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || string(trimmed) == "null" {
		return nil
	}
	if n, ok := rawIntOK(raw); ok {
		return &n
	}
	return nil
}

func parseSearchResults(raw json.RawMessage) []SeriesHit {
	if len(raw) == 0 {
		return nil
	}
	// results may be a JSON string containing the JSON document.
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) > 0 && trimmed[0] == '"' {
		var s string
		if err := json.Unmarshal(trimmed, &s); err == nil {
			raw = []byte(s)
			trimmed = bytes.TrimSpace(raw)
		}
	}
	if len(trimmed) == 0 {
		return nil
	}
	var root map[string]json.RawMessage
	var hitsRaw json.RawMessage
	if trimmed[0] == '[' {
		hitsRaw = trimmed
	} else if err := json.Unmarshal(trimmed, &root); err == nil {
		hitsRaw = root["hits"]
	}
	if len(hitsRaw) == 0 {
		return nil
	}
	var hits []struct {
		Document json.RawMessage `json:"document"`
	}
	if err := json.Unmarshal(hitsRaw, &hits); err != nil {
		return nil
	}
	out := []SeriesHit{}
	for _, h := range hits {
		if len(h.Document) == 0 {
			continue
		}
		var doc map[string]json.RawMessage
		if err := json.Unmarshal(h.Document, &doc); err != nil {
			continue
		}
		id, ok := rawIntOK(doc["id"])
		if !ok || id <= 0 {
			continue
		}
		hit := SeriesHit{
			ID:          id,
			Name:        rawString(doc["name"]),
			IsCompleted: rawBool(doc["is_completed"]),
			BooksCount:  rawInt(doc["books_count"]),
		}
		if rawBooks := doc["books"]; len(rawBooks) > 0 {
			hit.Books = parseBookList(rawBooks)
		}
		out = append(out, hit)
	}
	return out
}

func parseBookList(raw json.RawMessage) []Volume {
	var rows []struct {
		Title    string   `json:"title"`
		Position *float64 `json:"position"`
		Book     *struct {
			Title    string   `json:"title"`
			Position *float64 `json:"position"`
		} `json:"book"`
	}
	if err := json.Unmarshal(raw, &rows); err != nil {
		return nil
	}
	out := []Volume{}
	for _, r := range rows {
		title := strings.TrimSpace(r.Title)
		pos := 0.0
		if r.Position != nil {
			pos = *r.Position
		}
		if r.Book != nil {
			if title == "" {
				title = strings.TrimSpace(r.Book.Title)
			}
			if r.Position == nil && r.Book.Position != nil {
				pos = *r.Book.Position
			}
		}
		if title == "" {
			continue
		}
		out = append(out, Volume{Position: pos, Title: title})
	}
	return out
}

func rawString(raw json.RawMessage) string {
	if len(raw) == 0 {
		return ""
	}
	var s string
	if err := json.Unmarshal(raw, &s); err == nil {
		return s
	}
	return ""
}

func rawBool(raw json.RawMessage) bool {
	if len(raw) == 0 {
		return false
	}
	var b bool
	if err := json.Unmarshal(raw, &b); err == nil {
		return b
	}
	return false
}

func rawInt(raw json.RawMessage) int {
	n, _ := rawIntOK(raw)
	return int(n)
}

func rawIntOK(raw json.RawMessage) (int64, bool) {
	if len(raw) == 0 {
		return 0, false
	}
	var f float64
	if err := json.Unmarshal(raw, &f); err == nil {
		return int64(f), true
	}
	var s string
	if err := json.Unmarshal(raw, &s); err == nil {
		if n, perr := strconv.ParseInt(strings.TrimSpace(s), 10, 64); perr == nil {
			return n, true
		}
	}
	return 0, false
}
