// Package indexers provides the common indexer interface, registry and
// built-in libgen / z-lib phone adapters.
package indexers

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/Cameron356/librarry/internal/config"
	"github.com/Cameron356/librarry/internal/indexers/torznab"
	"github.com/Cameron356/librarry/internal/store"
)

// Category is a Torznab/Newznab category.
type Category struct {
	ID            int        `json:"id"`
	Name          string     `json:"name"`
	SubCategories []Category `json:"subcategories,omitempty"`
}

// Capabilities describes what an indexer can do.
type Capabilities struct {
	Search       bool
	BookSearch   bool
	TVSearch     bool
	Categories   []Category
	DefaultLimit int
	MaxLimit     int
	Protocol     string
}

// Query describes one search request.
type Query struct {
	Query, Title, Author string
	Categories           []int
	Limit, Offset        int
	Interactive          bool
}

// Release is one search result from any indexer.
type Release struct {
	ID          string            `json:"id"`
	Indexer     string            `json:"indexer"`
	IndexerID   int64             `json:"indexer_id"`
	Kind        string            `json:"kind"`
	GUID        string            `json:"guid"`
	Title       string            `json:"title"`
	Author      string            `json:"author"`
	Format      string            `json:"format"`
	Language    string            `json:"language"`
	Year        int               `json:"year"`
	SizeBytes   int64             `json:"size_bytes"`
	Categories  []int             `json:"categories"`
	PublishDate *time.Time        `json:"publish_date,omitempty"`
	Protocol    string            `json:"protocol"`
	InfoURL     string            `json:"info_url"`
	InfoHash    string            `json:"infohash"`
	MD5         string            `json:"md5"`
	MagnetURL   string            `json:"magnet_url,omitempty"`
	Link        string            `json:"-"`
	Seeders     *int              `json:"seeders,omitempty"`
	Leechers    *int              `json:"leechers,omitempty"`
	Grabs       *int              `json:"grabs,omitempty"`
	Attrs       map[string]string `json:"attrs,omitempty"`
}

// TestResult is the outcome of an indexer test.
type TestResult struct {
	OK        bool           `json:"ok"`
	Message   string         `json:"message"`
	ElapsedMS int64          `json:"elapsed_ms"`
	Details   map[string]any `json:"details"`
}

// Indexer is the common adapter interface.
type Indexer interface {
	Kind() string
	Name() string
	Capabilities(ctx context.Context) (Capabilities, error)
	Search(ctx context.Context, q Query) ([]Release, error)
	Test(ctx context.Context) TestResult
}

// IDer is implemented by adapters that know their DB row id.
type IDer interface {
	IndexerID() int64
}

// IDOf returns the stored row id for an indexer adapter (0 when unknown).
func IDOf(ix Indexer) int64 {
	if id, ok := ix.(IDer); ok {
		return id.IndexerID()
	}
	return 0
}

// GateResult is returned by adapters with usage gates (z-lib phone).
type GateResult struct {
	OK      bool
	Reason  string
	Details map[string]any
}

// Gater is implemented by adapters that can be gated (z-lib phone).
type Gater interface {
	Gate(ctx context.Context) GateResult
}

var apiKeyParamRe = regexp.MustCompile(`(?i)apikey=[^&\s]+`)

// ScrubSecret replaces an indexer key and apikey query values with ••••.
func ScrubSecret(msg, key string) string {
	if key == "" {
		return apiKeyParamRe.ReplaceAllString(msg, "apikey=••••")
	}
	msg = strings.ReplaceAll(msg, key, "••••")
	msg = apiKeyParamRe.ReplaceAllString(msg, "apikey=••••")
	return msg
}

// Build creates the adapter for a stored indexer row.
func Build(stored *store.Indexer, cfg *config.Settings) (Indexer, error) {
	return BuildWithDB(stored, cfg, nil)
}

// BuildWithDB creates the adapter with optional DB access (z-lib quota gate,
// settings-driven timeout/caps cache).
func BuildWithDB(stored *store.Indexer, cfg *config.Settings, db *store.DB) (Indexer, error) {
	if stored == nil {
		return nil, errors.New("nil indexer")
	}
	var ix Indexer
	var err error
	switch stored.Kind {
	case "torznab", "newznab":
		c := torznab.New(stored, cfg)
		if db != nil {
			ctx := context.Background()
			to := db.SettingInt(ctx, "indexer.request_timeout_seconds", 20)
			if to > 0 {
				c.SetRequestTimeout(time.Duration(to) * time.Second)
			}
			ttl := db.SettingInt(ctx, "indexer.caps_cache_seconds", 86400)
			c.SetCapsCacheTTL(time.Duration(ttl) * time.Second)
		}
		ix = &torznabAdapter{c: c, row: stored}
	case "libgen":
		ix = newLibgenIndexer(stored, cfg)
	case "zlib_phone":
		ix = newZlibIndexer(stored, cfg, db)
	default:
		return nil, fmt.Errorf("unknown indexer kind %q", stored.Kind)
	}
	if ix == nil {
		return nil, fmt.Errorf("no adapter for kind %q", stored.Kind)
	}
	return ix, err
}

// Enabled returns enabled rows whose adapter exists, filtered by use
// (nil selects all enabled), sorted libgen first then priority/id ascending.
func Enabled(ctx context.Context, db *store.DB, cfg *config.Settings, use func(*store.Indexer) bool) ([]Indexer, error) {
	rows, err := db.ListIndexers(ctx)
	if err != nil {
		return nil, err
	}
	type pair struct {
		ix  Indexer
		row *store.Indexer
	}
	pairs := []pair{}
	for i := range rows {
		r := rows[i]
		if !r.Enabled {
			continue
		}
		if use != nil && !use(&r) {
			continue
		}
		ix, err := BuildWithDB(&r, cfg, db)
		if err != nil {
			continue
		}
		pairs = append(pairs, pair{ix: ix, row: &r})
	}
	sort.SliceStable(pairs, func(i, j int) bool {
		li := pairs[i].row.Kind == "libgen"
		lj := pairs[j].row.Kind == "libgen"
		if li != lj {
			return li
		}
		if pairs[i].row.Priority != pairs[j].row.Priority {
			return pairs[i].row.Priority < pairs[j].row.Priority
		}
		return pairs[i].row.ID < pairs[j].row.ID
	})
	out := make([]Indexer, 0, len(pairs))
	for _, p := range pairs {
		out = append(out, p.ix)
	}
	return out, nil
}

// ---- torznab adapter ----

type torznabAdapter struct {
	c   *torznab.Client
	row *store.Indexer
}

func (a *torznabAdapter) Kind() string     { return a.row.Kind }
func (a *torznabAdapter) Name() string     { return a.row.Name }
func (a *torznabAdapter) IndexerID() int64 { return a.row.ID }

func (a *torznabAdapter) Capabilities(ctx context.Context) (Capabilities, error) {
	caps, err := a.c.Capabilities(ctx)
	if err != nil {
		return Capabilities{}, err
	}
	out := Capabilities{
		Search:       caps.Search,
		BookSearch:   caps.BookSearch,
		TVSearch:     caps.TVSearch,
		DefaultLimit: caps.DefaultLimit,
		MaxLimit:     caps.MaxLimit,
		Protocol:     caps.Protocol,
	}
	for _, c := range caps.Categories {
		out.Categories = append(out.Categories, convertCategory(c))
	}
	return out, nil
}

func convertCategory(c torznab.Category) Category {
	out := Category{ID: c.ID, Name: c.Name}
	for _, s := range c.SubCategories {
		out.SubCategories = append(out.SubCategories, convertCategory(s))
	}
	return out
}

func (a *torznabAdapter) Search(ctx context.Context, q Query) ([]Release, error) {
	rows, err := a.c.Search(ctx, torznab.Query{
		Query: q.Query, Title: q.Title, Author: q.Author,
		Categories: q.Categories, Limit: q.Limit, Offset: q.Offset, Interactive: q.Interactive,
	})
	if err != nil {
		return nil, errors.New(ScrubSecret(err.Error(), a.row.APIKey))
	}
	out := make([]Release, 0, len(rows))
	for _, r := range rows {
		out = append(out, Release{
			ID: r.ID, Indexer: r.Indexer, IndexerID: r.IndexerID, Kind: r.Kind,
			GUID: r.GUID, Title: r.Title, Author: r.Author, Format: r.Format,
			Language: r.Language, Year: r.Year, SizeBytes: r.SizeBytes,
			Categories: r.Categories, PublishDate: r.PublishDate, Protocol: r.Protocol,
			InfoURL: r.InfoURL, InfoHash: r.InfoHash, MD5: r.MD5, MagnetURL: r.MagnetURL,
			Link: r.Link, Seeders: r.Seeders, Leechers: r.Leechers, Grabs: r.Grabs, Attrs: r.Attrs,
		})
	}
	return out, nil
}

func (a *torznabAdapter) Test(ctx context.Context) TestResult {
	tr := a.c.Test(ctx)
	msg := ScrubSecret(tr.Message, a.row.APIKey)
	details := map[string]any{}
	for k, v := range tr.Details {
		if s, ok := v.(string); ok {
			details[k] = ScrubSecret(s, a.row.APIKey)
		} else {
			details[k] = v
		}
	}
	return TestResult{OK: tr.OK, Message: msg, ElapsedMS: tr.ElapsedMS, Details: details}
}

// GetURL exposes the t=get download URL builder (phase 4 seam).
func (a *torznabAdapter) GetURL(guid string) (string, error) { return a.c.GetURL(guid) }

// ---- helpers ----

func rowExtra(row *store.Indexer) map[string]any {
	out := map[string]any{}
	if row == nil {
		return out
	}
	_ = json.Unmarshal([]byte(row.Extra), &out)
	return out
}

func extraStr(m map[string]any, key string) string {
	if v, ok := m[key].(string); ok {
		return strings.TrimSpace(v)
	}
	return ""
}

func extraBool(m map[string]any, key string) bool {
	switch t := m[key].(type) {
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

// ParseSizeBytes parses human sizes like "1.2 MB" into bytes.
func ParseSizeBytes(size string) int64 {
	s := strings.TrimSpace(strings.ToLower(size))
	if s == "" {
		return 0
	}
	i := 0
	for i < len(s) && (s[i] >= '0' && s[i] <= '9' || s[i] == '.') {
		i++
	}
	num, err := strconv.ParseFloat(strings.TrimSpace(s[:i]), 64)
	if err != nil {
		return 0
	}
	unit := strings.TrimSpace(s[i:])
	mult := float64(1)
	switch unit {
	case "kb", "kib", "k":
		mult = 1 << 10
	case "mb", "mib", "m":
		mult = 1 << 20
	case "gb", "gib", "g":
		mult = 1 << 30
	}
	return int64(num * mult)
}
