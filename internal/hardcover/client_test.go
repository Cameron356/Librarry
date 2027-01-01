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

func TestIsBundleTitleExtendedPatterns(t *testing.T) {
	cases := []struct {
		title string
		want  bool
	}{
		// Existing patterns stay caught.
		{"Complete Series", true},
		{"Volumes 1-6", true},
		{"Levon Cade: Books 1-3", true},
		{"The Omnibus", true},
		{"Boxed Set", true},
		{"Trilogy", true},
		// New patterns: pack, quintet, digit-pair suffix, edition, 1st, cases.
		{"A Series of Unfortunate Events Pack", true},
		{"A Wrinkle in Time Quintet", true},
		{"The Boxcar Children Mysteries 01 12", true},
		{"The Boxcar Children Fully Illustrated Edition", true},
		{"Shadow Saga 2 Shadow of the Hegemon 1st", true},
		{"The Jack Reacher Cases", true},
		// Normal single-volume titles stay.
		{"Night of the Werewolf", false},
		{"The Wailing Siren Mystery", false},
		{"Mystery of the Whale Tattoo", false},
		{"The Slippery Slope", false},
		{"The Bear and the Dragon", false},
		{"Levon Cade Run", false},
		{"The Bad Beginning", false},
	}
	for _, tc := range cases {
		if got := IsBundleTitle(tc.title); got != tc.want {
			t.Errorf("IsBundleTitle(%q)=%v want %v", tc.title, got, tc.want)
		}
	}
}

func TestIsBundleTitleSeriesArtifacts(t *testing.T) {
	cases := []struct {
		title  string
		series string
		want   bool
	}{
		{"A Series of Unfortunate Events", "A Series of Unfortunate Events", true},
		{"Hardy Boys", "Hardy Boys", true},
		{"The 39 Clues", "The 39 Clues", true},
		{"Tom Clancy's Jack Ryan", "Jack Ryan", true},
		{"Jack Ryan 11 The Bear and the Dragon", "Jack Ryan", true},
		{"Hardy Boys, the wailing siren mystery", "Hardy Boys", true},
		{"Lemony Snicket A Series Of Unfortunate Events 10 Slippery Slope", "A Series of Unfortunate Events", true},
		{"The Jack Reacher Cases", "Jack Reacher", true},
		// A normal volume carrying the series name as a prefix is not junk.
		{"Levon Cade Run", "Levon Cade", false},
		{"Night of the Werewolf", "Hardy Boys", false},
	}
	for _, tc := range cases {
		if got := IsBundleTitle(tc.title, tc.series); got != tc.want {
			t.Errorf("IsBundleTitle(%q, %q)=%v want %v", tc.title, tc.series, got, tc.want)
		}
	}
}

func TestDiffVolumesFuzzyOwnedMatching(t *testing.T) {
	cases := []struct {
		name       string
		title      string
		series     string
		owned      []string
		wantOwned  bool
		wantNotNew bool
	}{
		{"hardy boys wailing siren", "Hardy Boys, the wailing siren mystery", "Hardy Boys", []string{"The Wailing Siren Mystery"}, true, true},
		{"hardy boys whale tattoo", "Hardy Boys, mystery of the whale tattoo", "Hardy Boys", []string{"Mystery of the Whale Tattoo"}, true, true},
		{"jack ryan bear dragon", "Jack Ryan 11 The Bear and the Dragon", "Jack Ryan", []string{"The Bear and the Dragon"}, true, true},
		{"shadow saga hegemon", "Shadow Saga 2 Shadow of the Hegemon 1st", "Shadow Saga", []string{"Shadow of the Hegemon"}, true, true},
		{"snicket slippery slope", "Lemony Snicket A Series Of Unfortunate Events 10 Slippery Slope", "A Series of Unfortunate Events", []string{"The Slippery Slope"}, true, true},
		{"reptile room double", "The Reptile Room, The Bad Beginning", "A Series of Unfortunate Events", []string{"The Reptile Room"}, true, true},
		{"werewolf not owned", "Night of the Werewolf", "Hardy Boys", []string{"The Wailing Siren Mystery"}, false, false},
		{"dismal dinner not owned", "The Dismal Dinner", "A Series of Unfortunate Events", []string{"The Bad Beginning"}, false, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			d := DiffVolumes([]Volume{{Position: 1, Title: tc.title}}, tc.owned, tc.series)
			// The series-name artifacts may be classified as bundles before
			// owned matching; either way they must never be New.
			if tc.wantNotNew && len(d.New) != 0 {
				t.Fatalf("%q was classified New (owned=%v bundles=%v)", tc.title, d.Owned, d.Bundles)
			}
			if !tc.wantNotNew && len(d.New) != 1 {
				t.Fatalf("%q was not New (owned=%v bundles=%v)", tc.title, d.Owned, d.Bundles)
			}
			if tc.wantOwned && len(d.Owned) == 0 && len(d.Bundles) == 0 {
				t.Fatalf("%q neither owned nor bundle", tc.title)
			}
		})
	}
}

func TestDiffVolumesRealJunkRowsNeverNew(t *testing.T) {
	cases := []struct {
		series string
		owned  []string
		vols   []Volume
		want   []string
	}{
		{
			series: "Hardy Boys",
			owned:  []string{"The Wailing Siren Mystery", "Mystery of the Whale Tattoo"},
			vols: []Volume{
				{Title: "Hardy Boys"},
				{Title: "Hardy Boys, the wailing siren mystery"},
				{Title: "Hardy Boys, mystery of the whale tattoo"},
				{Title: "Night of the Werewolf", Position: 4},
			},
			want: []string{"Night of the Werewolf"},
		},
		{
			series: "Jack Ryan",
			owned:  []string{"The Bear and the Dragon"},
			vols: []Volume{
				{Title: "Tom Clancy's Jack Ryan"},
				{Title: "Jack Ryan 11 The Bear and the Dragon"},
				{Title: "The Teeth of the Tiger", Position: 12},
			},
			want: []string{"The Teeth of the Tiger"},
		},
		{
			series: "A Series of Unfortunate Events",
			owned:  []string{"The Slippery Slope", "The Bad Beginning", "The Reptile Room"},
			vols: []Volume{
				{Title: "A Series of Unfortunate Events"},
				{Title: "A Series of Unfortunate Events Pack"},
				{Title: "Lemony Snicket A Series Of Unfortunate Events 10 Slippery Slope"},
				{Title: "The Reptile Room, The Bad Beginning"},
				{Title: "The Dismal Dinner", Position: 0.5},
			},
			want: []string{"The Dismal Dinner"},
		},
		{
			series: "The Boxcar Children",
			owned:  nil,
			vols: []Volume{
				{Title: "The Boxcar Children"},
				{Title: "The Boxcar Children Mysteries 01 12"},
				{Title: "The Boxcar Children Fully Illustrated Edition"},
				{Title: "Surprise Island", Position: 2},
			},
			want: []string{"Surprise Island"},
		},
		{
			series: "Shadow Saga",
			owned:  []string{"Shadow of the Hegemon"},
			vols: []Volume{
				{Title: "Shadow Saga 2 Shadow of the Hegemon 1st"},
				{Title: "Shadow Puppets", Position: 3},
			},
			want: []string{"Shadow Puppets"},
		},
		{
			series: "Odd Thomas",
			owned:  nil,
			vols: []Volume{
				{Title: "The Jack Reacher Cases"},
				{Title: "A Wrinkle in Time Quintet"},
			},
			want: nil,
		},
	}
	for _, tc := range cases {
		t.Run(tc.series, func(t *testing.T) {
			d := DiffVolumes(tc.vols, tc.owned, tc.series)
			if len(d.New) != len(tc.want) {
				t.Fatalf("new=%v want %v (owned=%v bundles=%v)", d.New, tc.want, d.Owned, d.Bundles)
			}
			for i := range tc.want {
				if d.New[i].Title != tc.want[i] {
					t.Fatalf("new[%d]=%q want %q", i, d.New[i].Title, tc.want[i])
				}
			}
		})
	}
	// Title equal to the series name is silently skipped, not counted as bundle.
	equal := DiffVolumes([]Volume{{Title: "The 39 Clues"}}, nil, "The 39 Clues")
	if len(equal.New) != 0 || len(equal.Owned) != 0 || len(equal.Bundles) != 0 {
		t.Fatalf("series-name row should be skipped: %+v", equal)
	}
}
