package hardcover

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Cameron356/librarry/internal/config"
)

func fixtureServer(t *testing.T, completed bool) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if got := r.Header.Get("Authorization"); got != "Bearer hc_test_token" {
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = w.Write([]byte(`{"errors":[{"message":"unauthorized"}]}`))
			return
		}
		raw, _ := io.ReadAll(r.Body)
		var req struct {
			Query     string         `json:"query"`
			Variables map[string]any `json:"variables"`
		}
		_ = json.Unmarshal(raw, &req)
		w.Header().Set("Content-Type", "application/json")
		switch {
		case strings.Contains(req.Query, "search("):
			// Real shape: search.results is a JSON document (string) with hits[].document.
			results := map[string]any{
				"hits": []any{
					map[string]any{"document": map[string]any{
						"id": 148039, "name": "Levon Cade", "is_completed": completed,
						"books_count": 12,
						"books": []any{
							map[string]any{"title": "Trade", "position": 1},
							map[string]any{"title": "Complete Series", "position": 0},
						},
					}},
				},
			}
			rb, _ := json.Marshal(results)
			_ = json.NewEncoder(w).Encode(map[string]any{
				"data": map[string]any{"search": map[string]any{"results": string(rb)}},
			})
		case strings.Contains(req.Query, "series("):
			if !strings.Contains(req.Query, "canonical_id") {
				w.WriteHeader(http.StatusBadRequest)
				_, _ = w.Write([]byte(`{"errors":[{"message":"series query must request canonical_id"}]}`))
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"data": map[string]any{"series": []any{map[string]any{
					"name": "Levon Cade", "books_count": 12, "primary_books_count": 12,
					"is_completed": completed,
					"book_series": []any{
						map[string]any{"position": 1, "book": map[string]any{"id": 101, "title": "Trade", "canonical_id": nil}},
						map[string]any{"position": 2, "book": map[string]any{"id": 102, "title": "Night", "canonical_id": nil}},
						map[string]any{"position": 2.5, "book": map[string]any{"id": 103, "title": "Ride", "canonical_id": nil}},
						map[string]any{"position": 3, "book": map[string]any{"id": 104, "title": "Run", "canonical_id": nil}},
						map[string]any{"position": 0, "book": map[string]any{"id": 105, "title": "Complete Series", "canonical_id": nil}},
						map[string]any{"position": 0, "book": map[string]any{"id": 106, "title": "Volumes 1-6", "canonical_id": nil}},
						// Translations/editions: canonical_id points at the canonical book.
						map[string]any{"position": 4, "book": map[string]any{"id": 201, "title": "Run (Deutsch)", "canonical_id": 104}},
						map[string]any{"position": 9, "book": map[string]any{"id": 202, "title": "Trade (Français)", "canonical_id": 101}},
						map[string]any{"position": 0, "book": map[string]any{"id": 203, "title": "Levon Cade Sammelband", "canonical_id": 104}},
					},
				}}},
			})
		default:
			w.WriteHeader(http.StatusBadRequest)
			_, _ = w.Write([]byte(`{"errors":[{"message":"unknown query"}]}`))
		}
	}))
	t.Cleanup(srv.Close)
	return srv
}

func TestTokenResolutionFromEnvAndFile(t *testing.T) {
	home := t.TempDir()
	tokenPath := filepath.Join(home, "hardcover.token")
	if err := os.WriteFile(tokenPath, []byte("  file_token_1234 \n"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("HARDCOVER_TOKEN", "")
	t.Setenv("BOOK_ACQUIRE_HARDCOVER_TOKEN", "")
	cfg := &config.Settings{HardcoverTokenPath: tokenPath}
	if got := Token(cfg); got != "file_token_1234" {
		t.Fatalf("token from file=%q", got)
	}
	t.Setenv("HARDCOVER_TOKEN", "env_token_9999")
	if got := Token(cfg); got != "env_token_9999" {
		t.Fatalf("env token should win, got %q", got)
	}
}

func TestDisabledWithoutToken(t *testing.T) {
	t.Setenv("HARDCOVER_TOKEN", "")
	t.Setenv("BOOK_ACQUIRE_HARDCOVER_TOKEN", "")
	cfg := &config.Settings{HardcoverTokenPath: filepath.Join(t.TempDir(), "missing.token")}
	c := New(cfg)
	if c.Enabled() {
		t.Fatal("client should be disabled without token")
	}
	if _, err := c.SearchSeries(context.Background(), "Levon Cade"); !errors.Is(err, ErrNoToken) {
		t.Fatalf("SearchSeries err=%v want ErrNoToken", err)
	}
	if _, err := c.GetSeries(context.Background(), 148039); !errors.Is(err, ErrNoToken) {
		t.Fatalf("GetSeries err=%v want ErrNoToken", err)
	}
}

func TestSearchSeriesAndGetSeriesShapes(t *testing.T) {
	srv := fixtureServer(t, false)
	c := NewWithToken(srv.URL, "hc_test_token", srv.Client())
	hits, err := c.SearchSeries(context.Background(), "Levon Cade")
	if err != nil {
		t.Fatal(err)
	}
	if len(hits) != 1 || hits[0].ID != 148039 || hits[0].Name != "Levon Cade" || hits[0].IsCompleted {
		t.Fatalf("hits=%+v", hits)
	}
	if len(hits[0].Books) != 2 || hits[0].Books[0].Title != "Trade" || hits[0].Books[0].Position != 1 {
		t.Fatalf("search books=%+v", hits[0].Books)
	}
	s, err := c.GetSeries(context.Background(), 148039)
	if err != nil {
		t.Fatal(err)
	}
	if s.Name != "Levon Cade" || s.BooksCount != 12 || s.PrimaryBooksCount != 12 || s.IsCompleted {
		t.Fatalf("series=%+v", s)
	}
	if len(s.Volumes) != 9 {
		t.Fatalf("volumes=%+v", s.Volumes)
	}
	if s.Volumes[2].Title != "Ride" || s.Volumes[2].Position != 2.5 {
		t.Fatalf("2.5 volume=%+v", s.Volumes[2])
	}
	if s.Volumes[0].BookID != 101 || !s.Volumes[0].IsCanonical() {
		t.Fatalf("canonical volume=%+v", s.Volumes[0])
	}
	tr := s.Volumes[6]
	if tr.Title != "Run (Deutsch)" || tr.CanonicalID == nil || *tr.CanonicalID != 104 || tr.IsCanonical() {
		t.Fatalf("translation volume=%+v", tr)
	}
	// is_completed is respected in parsing.
	srv2 := fixtureServer(t, true)
	c2 := NewWithToken(srv2.URL, "hc_test_token", srv2.Client())
	hits2, err := c2.SearchSeries(context.Background(), "Levon Cade")
	if err != nil || !hits2[0].IsCompleted {
		t.Fatalf("completed hit=%+v err=%v", hits2, err)
	}
	s2, err := c2.GetSeries(context.Background(), 148039)
	if err != nil || !s2.IsCompleted {
		t.Fatalf("completed series=%+v err=%v", s2, err)
	}
}

func TestErrorHandlingDoesNotLeakToken(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
		_, _ = w.Write([]byte(`upstream failed for ` + r.Header.Get("Authorization")))
	}))
	t.Cleanup(srv.Close)
	c := NewWithToken(srv.URL, "hc_secret_value", srv.Client())
	_, err := c.SearchSeries(context.Background(), "Levon Cade")
	if err == nil {
		t.Fatal("expected error")
	}
	if strings.Contains(err.Error(), "hc_secret_value") {
		t.Fatalf("token leaked in error: %v", err)
	}
	// GraphQL error body.
	srv2 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"errors":[{"message":"bad query"}]}`))
	}))
	t.Cleanup(srv2.Close)
	c2 := NewWithToken(srv2.URL, "hc_secret_value", srv2.Client())
	if _, err := c2.GetSeries(context.Background(), 1); err == nil || !strings.Contains(err.Error(), "bad query") {
		t.Fatalf("gql error=%v", err)
	}
}

func TestDiffVolumesTitleSetBundlesAndPositions(t *testing.T) {
	canon104 := int64(104)
	canon101 := int64(101)
	canon105 := int64(105)
	vols := []Volume{
		{Position: 1, Title: "Trade"},
		{Position: 2, Title: "Night"},
		{Position: 2.5, Title: "Ride"},
		{Position: 3, Title: "Run"},
		{Position: 0, Title: "Complete Series"},
		{Position: 0, Title: "Volumes 1-6"},
		{Position: 0, Title: "Levon Cade: Books 1-3"},
		// Translations/editions must be ignored by diff and MaxVolumePosition.
		{Position: 4, Title: "Run (Deutsch)", CanonicalID: &canon104},
		{Position: 9, Title: "Trade (Français)", CanonicalID: &canon101},
		{Position: 12, Title: "Traducción de Complete Series", CanonicalID: &canon105},
	}
	d := DiffVolumes(vols, []string{"RUN", "Night (Levon Cade #2)"})
	if len(d.Bundles) != 3 {
		t.Fatalf("bundles=%+v", d.Bundles)
	}
	if len(d.Owned) != 2 {
		t.Fatalf("owned=%+v", d.Owned)
	}
	if len(d.New) != 2 {
		t.Fatalf("new=%+v", d.New)
	}
	names := map[string]float64{}
	for _, v := range d.New {
		names[v.Title] = v.Position
	}
	if names["Trade"] != 1 || names["Ride"] != 2.5 {
		t.Fatalf("new volumes=%v", names)
	}
	if FormatPosition(2.5) != "2.5" || FormatPosition(3) != "3" || FormatPosition(0) != "" {
		t.Fatalf("FormatPosition: %q %q %q", FormatPosition(2.5), FormatPosition(3), FormatPosition(0))
	}
	if got := MaxVolumePosition(vols); got != 3 {
		t.Fatalf("MaxVolumePosition=%d want 3", got)
	}
}
