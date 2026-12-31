package api

import (
	"encoding/json"
	"math"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/Cameron356/librarry/internal/queue"
	"github.com/Cameron356/librarry/internal/sources/libgen"
	"github.com/Cameron356/librarry/internal/store"
	"github.com/Cameron356/librarry/internal/watch"
)

func parseRFC3339(s string) (time.Time, error) {
	if t, err := time.Parse(time.RFC3339Nano, s); err == nil {
		return t, nil
	}
	return time.Parse(time.RFC3339, s)
}

func isAllDigits(s string) bool {
	if s == "" {
		return false
	}
	for _, r := range s {
		if r < '0' || r > '9' {
			return false
		}
	}
	return true
}

func parsePositiveInt(s string) (int64, error) {
	v, err := strconv.ParseInt(s, 10, 64)
	if err != nil || v <= 0 {
		return 0, err
	}
	return v, nil
}

func parseSizeBytes(size string) int64 {
	s := strings.TrimSpace(strings.ToLower(size))
	if s == "" {
		return 0
	}
	// Split numeric prefix from unit.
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

func (s *Server) searchBase(r *http.Request) (base string, indexerID *int64, err error) {
	base = "https://libgen.gl"
	if s.Cfg != nil && s.Cfg.LibgenBase != "" {
		base = s.Cfg.LibgenBase
	}
	if idx, ierr := s.DB.IndexerByName(r.Context(), "libgen"); ierr == nil && idx != nil && idx.Enabled {
		id := idx.ID
		indexerID = &id
		var extra map[string]any
		if json.Unmarshal([]byte(idx.Extra), &extra) == nil {
			if v, ok := extra["base_url"].(string); ok && v != "" {
				base = v
			}
		}
	}
	return base, indexerID, nil
}

type ownedIndex struct {
	sets    []map[string]bool
	blocked map[string]bool
}

func (s *Server) loadOwnedIndex(r *http.Request) *ownedIndex {
	idx := &ownedIndex{blocked: map[string]bool{}}
	if hashes, err := s.DB.BlocklistedHashes(r.Context()); err == nil {
		idx.blocked = hashes
	}
	items, _, err := s.DB.ListQueue(r.Context(), store.QueueFilter{Limit: 100000})
	if err == nil {
		for _, q := range items {
			if q.Status != "cancelled" {
				idx.sets = append(idx.sets, queue.Tokens(q.Title))
			}
		}
	}
	books, _, err := s.DB.ListBooks(r.Context(), store.BookFilter{HasFile: boolPtr(true), Limit: 100000})
	if err == nil {
		for _, b := range books {
			idx.sets = append(idx.sets, queue.Tokens(b.Title))
		}
	}
	return idx
}

func (idx *ownedIndex) isOwned(title string) bool {
	tt := queue.Tokens(title)
	if len(tt) == 0 {
		return false
	}
	for _, o := range idx.sets {
		if len(o) == 0 {
			continue
		}
		subset := func(a, b map[string]bool) bool {
			for k := range a {
				if !b[k] {
					return false
				}
			}
			return true
		}
		if subset(o, tt) || subset(tt, o) {
			return true
		}
	}
	return false
}

func (s *Server) handleSearch(w http.ResponseWriter, r *http.Request) {
	q := strings.TrimSpace(r.URL.Query().Get("q"))
	if q == "" {
		writeError(w, r, http.StatusUnprocessableEntity, "validation_failed", "q is required", map[string]any{"field": "q"})
		return
	}
	author := strings.TrimSpace(r.URL.Query().Get("author"))
	limit := 25
	if raw := r.URL.Query().Get("limit"); raw != "" {
		v, err := strconv.Atoi(raw)
		if err != nil || v < 1 || v > 250 {
			writeError(w, r, http.StatusBadRequest, "bad_request", "invalid limit (want 1..250)", nil)
			return
		}
		limit = v
	}
	query := q
	if author != "" && !strings.Contains(strings.ToLower(q), strings.ToLower(author)) {
		query = q + " " + author
	}
	base, indexerID, _ := s.searchBase(r)
	op := libgen.Opener()
	rows, err := libgen.SearchWithBase(op, base, query, 40)
	errorsOut := []string{}
	if err != nil {
		errorsOut = append(errorsOut, err.Error())
		rows = []map[string]any{}
	}
	scored := scoreSearchRows(rows, q, author)
	owned := s.loadOwnedIndex(r)
	results := []map[string]any{}
	for _, c := range scored {
		if len(results) >= limit {
			break
		}
		md5 := getStrAny(c, "md5")
		title := getStrAny(c, "title")
		results = append(results, map[string]any{
			"id":          "libgen:" + md5,
			"title":       title,
			"author":      getStrAny(c, "author"),
			"year":        getStrAny(c, "year"),
			"ext":         getStrAny(c, "ext"),
			"lang":        getStrAny(c, "lang"),
			"size":        getStrAny(c, "size"),
			"size_bytes":  parseSizeBytes(getStrAny(c, "size")),
			"source":      "libgen",
			"indexer_id":  indexerID,
			"md5":         md5,
			"score":       c["score"],
			"recall":      c["recall"],
			"precision":   c["precision"],
			"blocklisted": owned.blocked[md5],
			"owned":       owned.isOwned(title),
		})
	}
	sourcesUsed := []string{"libgen"}
	writeJSON(w, http.StatusOK, map[string]any{
		"query":        query,
		"results":      results,
		"sources_used": sourcesUsed,
		"errors":       errorsOut,
	})
}

func getStrAny(m map[string]any, k string) string {
	if m == nil {
		return ""
	}
	v, ok := m[k]
	if !ok || v == nil {
		return ""
	}
	if s, ok := v.(string); ok {
		return s
	}
	return strings.TrimSpace(strings.Trim(strconv.FormatFloat(toFloat(v), 'f', -1, 64), "[]"))
}

func toFloat(v any) float64 {
	switch t := v.(type) {
	case float64:
		return t
	case int:
		return float64(t)
	case int64:
		return float64(t)
	}
	return 0
}

func (s *Server) handleInteractiveSearch(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Query      string  `json:"query"`
		Author     string  `json:"author"`
		SeriesID   *int64  `json:"series_id"`
		BookID     *int64  `json:"book_id"`
		IndexerIDs []int64 `json:"indexer_ids"`
		Limit      int     `json:"limit"`
	}
	if err := decodeJSON(r, &body); err != nil {
		s.badBody(w, r, err)
		return
	}
	query := strings.TrimSpace(body.Query)
	author := strings.TrimSpace(body.Author)
	if query == "" && body.SeriesID == nil && body.BookID == nil {
		writeError(w, r, http.StatusUnprocessableEntity, "validation_failed", "query is required", map[string]any{"field": "query"})
		return
	}
	if body.BookID != nil {
		b, err := s.DB.GetBook(r.Context(), *body.BookID)
		if err != nil {
			if isNotExist(err) {
				writeError(w, r, http.StatusNotFound, "not_found", "book not found", nil)
				return
			}
			s.internalError(w, r, err)
			return
		}
		if query == "" {
			query = b.Title
		}
		if author == "" {
			author = b.Author
		}
	}
	if body.SeriesID != nil {
		ser, err := s.DB.GetSeries(r.Context(), *body.SeriesID)
		if err != nil {
			if isNotExist(err) {
				writeError(w, r, http.StatusNotFound, "not_found", "series not found", nil)
				return
			}
			s.internalError(w, r, err)
			return
		}
		if query == "" {
			query = ser.Name
		}
		if author == "" {
			author = ser.Author
		}
	}
	if query == "" {
		writeError(w, r, http.StatusUnprocessableEntity, "validation_failed", "query is required", map[string]any{"field": "query"})
		return
	}
	limit := body.Limit
	if limit <= 0 {
		limit = 25
	}
	base, _, _ := s.searchBase(r)
	searchQuery := query
	if author != "" && !strings.Contains(strings.ToLower(query), strings.ToLower(author)) {
		searchQuery = query + " " + author
	}
	op := libgen.Opener()
	rows, err := libgen.SearchWithBase(op, base, searchQuery, 40)
	if err != nil {
		rows = []map[string]any{}
	}
	scored := scoreSearchRows(rows, query, author)
	owned := s.loadOwnedIndex(r)
	results := []map[string]any{}
	for _, c := range scored {
		if len(results) >= limit {
			break
		}
		md5 := getStrAny(c, "md5")
		title := getStrAny(c, "title")
		reasons := []string{}
		if owned.blocked[md5] {
			reasons = append(reasons, "blocklisted")
		}
		if owned.isOwned(title) {
			reasons = append(reasons, "owned")
		}
		if watch.JUNK.MatchString(title) || libgen.BAD.MatchString(title) {
			reasons = append(reasons, "junk")
		}
		results = append(results, map[string]any{
			"id":             "libgen:" + md5,
			"title":          title,
			"author":         getStrAny(c, "author"),
			"year":           getStrAny(c, "year"),
			"ext":            getStrAny(c, "ext"),
			"lang":           getStrAny(c, "lang"),
			"size":           getStrAny(c, "size"),
			"size_bytes":     parseSizeBytes(getStrAny(c, "size")),
			"score":          c["score"],
			"recall":         c["recall"],
			"precision":      c["precision"],
			"blocklisted":    owned.blocked[md5],
			"owned":          owned.isOwned(title),
			"canGrab":        len(reasons) == 0,
			"download_id":    md5,
			"info_url":       strings.TrimRight(base, "/") + "/ads.php?md5=" + md5,
			"reject_reasons": reasons,
		})
	}
	resp := map[string]any{
		"query":   query,
		"results": map[string]any{"libgen": results},
	}
	if body.BookID != nil {
		resp["book_id"] = *body.BookID
	}
	writeJSON(w, http.StatusOK, resp)
}

// scoreSearchRows ranks free-text libgen rows by query token overlap over
// title+author, without the strict recall gate used for exact-title picks.
func scoreSearchRows(rows []map[string]any, query, author string) []map[string]any {
	want := queue.Tokens(query)
	authorWant := queue.Tokens(author)
	allowed := map[string]bool{"epub": true, "pdf": true, "mobi": true, "azw3": true, "azw": true}
	out := []map[string]any{}
	for _, r := range rows {
		ext := strings.ToLower(getStrAny(r, "ext"))
		if !allowed[ext] {
			continue
		}
		title := getStrAny(r, "title")
		if libgen.BAD.MatchString(title) {
			continue
		}
		lang := strings.ToLower(getStrAny(r, "lang"))
		if lang != "" && !strings.HasPrefix(lang, "en") {
			continue
		}
		ct := queue.Tokens(title)
		at := queue.Tokens(getStrAny(r, "author"))
		hay := map[string]bool{}
		for k := range ct {
			hay[k] = true
		}
		for k := range at {
			hay[k] = true
		}
		for k := range queue.Tokens(strings.TrimSpace(title + " " + getStrAny(r, "author"))) {
			hay[k] = true
		}
		inter := 0
		for k := range want {
			if hay[k] {
				inter++
			}
		}
		rec := 0.0
		if len(want) > 0 {
			rec = float64(inter) / float64(len(want))
		} else if len(authorWant) == 0 {
			rec = 1
		}
		prec := 0.0
		if len(ct) > 0 && len(want) > 0 {
			inTitle := 0
			for k := range want {
				if ct[k] {
					inTitle++
				}
			}
			prec = float64(inTitle) / float64(len(ct))
		}
		score := 0.0
		if rec+prec > 0 {
			score = 2 * rec * prec / (rec + prec)
		}
		matched := inter > 0
		if len(authorWant) > 0 {
			ai := 0
			for k := range authorWant {
				if at[k] {
					ai++
				}
			}
			if ai > 0 {
				matched = true
				score += 0.3 * float64(ai) / float64(len(authorWant))
			}
		}
		if len(want) == 0 && len(authorWant) == 0 {
			matched = true
		}
		if !matched {
			continue
		}
		row := map[string]any{}
		for k, v := range r {
			row[k] = v
		}
		row["score"] = math.Round(score*1000) / 1000
		row["recall"] = math.Round(rec*1000) / 1000
		row["precision"] = math.Round(prec*1000) / 1000
		out = append(out, row)
	}
	sort.SliceStable(out, func(i, j int) bool {
		si, _ := out[i]["score"].(float64)
		sj, _ := out[j]["score"].(float64)
		if si != sj {
			return si > sj
		}
		return getStrAny(out[i], "md5") < getStrAny(out[j], "md5")
	})
	return out
}

var _ = sort.Strings
