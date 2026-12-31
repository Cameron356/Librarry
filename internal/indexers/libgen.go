package indexers

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/Cameron356/librarry/internal/config"
	"github.com/Cameron356/librarry/internal/sources/libgen"
	"github.com/Cameron356/librarry/internal/store"
)

type libgenIndexer struct {
	row      *store.Indexer
	cfg      *config.Settings
	extra    map[string]any
	base     string
	fallback string
}

func newLibgenIndexer(row *store.Indexer, cfg *config.Settings) *libgenIndexer {
	ex := rowExtra(row)
	base := extraStr(ex, "base_url")
	if base == "" && cfg != nil && cfg.LibgenBase != "" {
		base = cfg.LibgenBase
	}
	if base == "" {
		base = "https://libgen.gl"
	}
	fallback := extraStr(ex, "fallback_url")
	if fallback == "" && cfg != nil && cfg.LibgenFallback != "" {
		fallback = cfg.LibgenFallback
	}
	if fallback == "" {
		fallback = "https://libgen.bz"
	}
	return &libgenIndexer{
		row: row, cfg: cfg, extra: ex,
		base: strings.TrimRight(base, "/"), fallback: strings.TrimRight(fallback, "/"),
	}
}

func (l *libgenIndexer) Kind() string     { return "libgen" }
func (l *libgenIndexer) Name() string     { return l.row.Name }
func (l *libgenIndexer) IndexerID() int64 { return l.row.ID }

func (l *libgenIndexer) Capabilities(ctx context.Context) (Capabilities, error) {
	return Capabilities{
		Search:       true,
		BookSearch:   true,
		Categories:   []Category{{ID: 7000, Name: "Books"}, {ID: 7020, Name: "EBook"}},
		DefaultLimit: 25,
		MaxLimit:     100,
		Protocol:     "http",
	}, nil
}

func (l *libgenIndexer) queriesFor(q Query) []string {
	queries := []string{}
	seen := map[string]bool{}
	add := func(s string) {
		s = strings.TrimSpace(spaceRe.ReplaceAllString(s, " "))
		if s != "" && !seen[strings.ToLower(s)] {
			seen[strings.ToLower(s)] = true
			queries = append(queries, s)
		}
	}
	if q.Query != "" {
		add(q.Query)
	}
	title := strings.TrimSpace(q.Title)
	author := strings.TrimSpace(q.Author)
	if title != "" {
		if author != "" {
			add(title + " " + author)
		}
		add(title)
	}
	if len(queries) == 0 && author != "" {
		add(author)
	}
	return queries
}

func (l *libgenIndexer) Search(ctx context.Context, q Query) ([]Release, error) {
	queries := l.queriesFor(q)
	if len(queries) == 0 {
		return []Release{}, nil
	}
	op := libgen.Opener()
	seenMd5 := map[string]bool{}
	out := []Release{}
	var lastErr error
	okCount := 0
	for _, query := range queries {
		if ctx.Err() != nil {
			return out, ctx.Err()
		}
		rows, err := libgen.SearchWithBase(op, l.base, query, 20)
		if err != nil {
			lastErr = err
			continue
		}
		okCount++
		for _, r := range rows {
			md5 := strings.ToLower(getRowStr(r, "md5"))
			if md5 != "" && seenMd5[md5] {
				continue
			}
			if md5 != "" {
				seenMd5[md5] = true
			}
			title := getRowStr(r, "title")
			author := getRowStr(r, "author")
			ext := strings.ToLower(strings.TrimSpace(getRowStr(r, "ext")))
			lang := strings.TrimSpace(getRowStr(r, "lang"))
			sizeStr := getRowStr(r, "size")
			year := 0
			if y, err := strconv.Atoi(strings.TrimSpace(getRowStr(r, "year"))); err == nil {
				year = y
			}
			id := l.row.Name + ":" + md5
			rel := Release{
				ID:         id,
				Indexer:    l.row.Name,
				IndexerID:  l.row.ID,
				Kind:       "libgen",
				GUID:       md5,
				Title:      title,
				Author:     author,
				Format:     ext,
				Language:   lang,
				Year:       year,
				SizeBytes:  ParseSizeBytes(sizeStr),
				Categories: []int{7020},
				Protocol:   "http",
				InfoURL:    l.base + "/ads.php?md5=" + md5,
				MD5:        md5,
				Attrs:      map[string]string{"size": sizeStr},
			}
			out = append(out, rel)
		}
	}
	if okCount == 0 && lastErr != nil {
		return nil, lastErr
	}
	return out, nil
}

func getRowStr(m map[string]any, key string) string {
	if m == nil {
		return ""
	}
	v, ok := m[key]
	if !ok || v == nil {
		return ""
	}
	if s, ok := v.(string); ok {
		return s
	}
	return fmt.Sprintf("%v", v)
}

func (l *libgenIndexer) Test(ctx context.Context) TestResult {
	start := time.Now()
	res := TestResult{OK: false, Details: map[string]any{}}
	defer func() { res.ElapsedMS = time.Since(start).Milliseconds() }()
	client := &http.Client{Timeout: 8 * time.Second}
	probe := func(target string) (int, error) {
		req, err := http.NewRequestWithContext(ctx, "GET", target, nil)
		if err != nil {
			return 0, err
		}
		req.Header.Set("User-Agent", "librarry-indexer-test")
		resp, err := client.Do(req)
		if err != nil {
			return 0, err
		}
		defer resp.Body.Close()
		return resp.StatusCode, nil
	}
	status, err := probe(l.base)
	if err != nil {
		res.Details["base_url"] = l.base
		res.Message = err.Error()
		if fbURL := l.fallback; fbURL != "" && fbURL != l.base {
			fbStatus, fbErr := probe(fbURL)
			if fbErr == nil {
				res.Details["fallback_status"] = fbStatus
				if fbStatus < 400 {
					res.OK = true
					res.Details["status"] = fbStatus
					res.Message = fmt.Sprintf("HTTP %d", fbStatus)
					return res
				}
				res.Details["status"] = fbStatus
				res.Message = fmt.Sprintf("HTTP %d", fbStatus)
				return res
			}
			res.Details["fallback_status"] = 0
		}
		return res
	}
	res.Details["status"] = status
	res.Details["base_url"] = l.base
	if status < 400 {
		res.OK = true
		res.Message = fmt.Sprintf("HTTP %d", status)
		return res
	}
	res.Message = fmt.Sprintf("HTTP %d", status)
	if fbURL := l.fallback; fbURL != "" && fbURL != l.base {
		fbStatus, fbErr := probe(fbURL)
		if fbErr == nil {
			res.Details["fallback_status"] = fbStatus
			if fbStatus < 400 {
				res.OK = true
				res.Details["status"] = fbStatus
				res.Message = fmt.Sprintf("HTTP %d", fbStatus)
			}
		} else {
			res.Details["fallback_status"] = 0
		}
	}
	return res
}

var _ = errors.New
