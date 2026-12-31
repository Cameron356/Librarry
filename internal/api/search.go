package api

import (
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/Cameron356/librarry/internal/lending"
	"github.com/Cameron356/librarry/internal/search"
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

func humanSize(n int64) string {
	if n <= 0 {
		return ""
	}
	switch {
	case n >= 1<<30:
		return fmt.Sprintf("%.1f GB", float64(n)/(1<<30))
	case n >= 1<<20:
		return fmt.Sprintf("%.1f MB", float64(n)/(1<<20))
	case n >= 1<<10:
		return fmt.Sprintf("%.1f KB", float64(n)/(1<<10))
	default:
		return fmt.Sprintf("%d B", n)
	}
}

func hitJSON(h search.Hit, interactive bool) map[string]any {
	rel := h.Release
	sizeStr := ""
	if rel.Attrs != nil {
		sizeStr = rel.Attrs["size"]
	}
	if sizeStr == "" && rel.SizeBytes > 0 {
		sizeStr = humanSize(rel.SizeBytes)
	}
	cats := rel.Categories
	if cats == nil {
		cats = []int{}
	}
	alsoOn := h.AlsoOn
	if alsoOn == nil {
		alsoOn = []string{}
	}
	reasons := h.Decision.RejectReasons
	if reasons == nil {
		reasons = []string{}
	}
	var pub any
	if rel.PublishDate != nil {
		pub = rel.PublishDate.UTC().Format(storeTimeFormat)
	}
	out := map[string]any{
		"id":             rel.ID,
		"indexer_id":     rel.IndexerID,
		"indexer":        rel.Indexer,
		"kind":           rel.Kind,
		"protocol":       rel.Protocol,
		"title":          rel.Title,
		"author":         rel.Author,
		"year":           rel.Year,
		"format":         rel.Format,
		"ext":            rel.Format,
		"lang":           rel.Language,
		"size":           sizeStr,
		"size_bytes":     rel.SizeBytes,
		"source":         rel.Indexer,
		"md5":            rel.MD5,
		"infohash":       rel.InfoHash,
		"categories":     cats,
		"publish_date":   pub,
		"info_url":       rel.InfoURL,
		"guid":           rel.GUID,
		"score":          h.Score,
		"recall":         h.Recall,
		"precision":      h.Precision,
		"blocklisted":    h.Decision.Blocklisted,
		"owned":          h.Decision.Owned,
		"canGrab":        h.Decision.CanGrab,
		"reject_reasons": reasons,
		"also_on":        alsoOn,
	}
	if interactive {
		if strings.HasPrefix(strings.TrimSpace(rel.MagnetURL), "magnet:") {
			out["magnet_url"] = rel.MagnetURL
		}
		out["info_hash"] = rel.InfoHash
		out["download_id"] = firstNonEmpty(rel.MD5, rel.InfoHash, rel.GUID)
	}
	return out
}

const storeTimeFormat = "2006-01-02T15:04:05.000Z"

func (s *Server) handleSearch(w http.ResponseWriter, r *http.Request) {
	q := strings.TrimSpace(r.URL.Query().Get("q"))
	author := strings.TrimSpace(r.URL.Query().Get("author"))
	seriesID, err := parseInt64Query(r, "series_id")
	if err != nil {
		writeError(w, r, http.StatusBadRequest, "bad_request", err.Error(), nil)
		return
	}
	bookID, err := parseInt64Query(r, "book_id")
	if err != nil {
		writeError(w, r, http.StatusBadRequest, "bad_request", err.Error(), nil)
		return
	}
	if q == "" && seriesID == nil && bookID == nil {
		writeError(w, r, http.StatusUnprocessableEntity, "validation_failed", "q is required", map[string]any{"field": "q"})
		return
	}
	limit := 25
	if raw := r.URL.Query().Get("limit"); raw != "" {
		v, perr := strconv.Atoi(raw)
		if perr != nil || v < 1 || v > 250 {
			writeError(w, r, http.StatusBadRequest, "bad_request", "invalid limit (want 1..250)", nil)
			return
		}
		limit = v
	}
	mode := search.ModeInteractive
	if raw := strings.TrimSpace(r.URL.Query().Get("mode")); raw != "" {
		switch raw {
		case "automatic":
			mode = search.ModeAutomatic
		case "interactive":
			mode = search.ModeInteractive
		default:
			writeError(w, r, http.StatusBadRequest, "bad_request", "invalid mode (want automatic|interactive)", nil)
			return
		}
	}
	var indexerIDs []int64
	if raw := strings.TrimSpace(r.URL.Query().Get("indexers")); raw != "" {
		for _, part := range strings.Split(raw, ",") {
			part = strings.TrimSpace(part)
			if part == "" {
				continue
			}
			id, perr := strconv.ParseInt(part, 10, 64)
			if perr != nil || id <= 0 {
				writeError(w, r, http.StatusBadRequest, "bad_request", "invalid indexers filter", nil)
				return
			}
			indexerIDs = append(indexerIDs, id)
		}
	}
	query := q
	var resolvedSeries []string
	if bookID != nil {
		b, berr := s.DB.GetBook(r.Context(), *bookID)
		if berr != nil {
			if isNotExist(berr) {
				writeError(w, r, http.StatusNotFound, "not_found", "book not found", nil)
				return
			}
			s.internalError(w, r, berr)
			return
		}
		if query == "" {
			query = b.Title
		}
		if author == "" {
			author = b.Author
		}
		if b.Series != "" {
			resolvedSeries = append(resolvedSeries, b.Series)
		}
	}
	if seriesID != nil {
		ser, serr := s.DB.GetSeries(r.Context(), *seriesID)
		if serr != nil {
			if isNotExist(serr) {
				writeError(w, r, http.StatusNotFound, "not_found", "series not found", nil)
				return
			}
			s.internalError(w, r, serr)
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
		writeError(w, r, http.StatusUnprocessableEntity, "validation_failed", "q is required", map[string]any{"field": "q"})
		return
	}
	eng := search.NewEngine(s.DB, s.Cfg)
	res, err := eng.Search(r.Context(), search.Request{
		Query: query, Author: author, SeriesID: seriesID, BookID: bookID,
		IndexerIDs: indexerIDs, Limit: limit, Mode: mode,
	})
	if err != nil {
		if isNotExist(err) {
			writeError(w, r, http.StatusNotFound, "not_found", "not found", nil)
			return
		}
		s.internalError(w, r, err)
		return
	}
	results := make([]map[string]any, 0, len(res.Releases))
	for _, h := range res.Releases {
		results = append(results, hitJSON(h, false))
	}
	errorsOut := res.Errors
	if errorsOut == nil {
		errorsOut = []search.SearchError{}
	}
	sources := res.SourcesUsed
	if sources == nil {
		sources = []string{}
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"query":        query,
		"results":      results,
		"sources_used": sources,
		"errors":       errorsOut,
		"elapsed_ms":   res.ElapsedMS,
	})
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
	eng := search.NewEngine(s.DB, s.Cfg)
	res, err := eng.Search(r.Context(), search.Request{
		Query: query, Author: author, SeriesID: body.SeriesID, BookID: body.BookID,
		IndexerIDs: body.IndexerIDs, Limit: limit, Mode: search.ModeInteractive,
	})
	if err != nil {
		if isNotExist(err) {
			writeError(w, r, http.StatusNotFound, "not_found", "not found", nil)
			return
		}
		s.internalError(w, r, err)
		return
	}
	grouped := map[string][]map[string]any{}
	for _, src := range res.SourcesUsed {
		if _, ok := grouped[src]; !ok {
			grouped[src] = []map[string]any{}
		}
	}
	for _, h := range res.Releases {
		key := h.Release.Indexer
		grouped[key] = append(grouped[key], hitJSON(h, true))
	}
	resp := map[string]any{
		"query":   query,
		"results": grouped,
	}
	searchErrors := res.Errors
	if searchErrors == nil {
		searchErrors = []search.SearchError{}
	}
	resp["errors"] = searchErrors
	resp["elapsed_ms"] = res.ElapsedMS
	// Lending chain results (no borrow): interactive search shows holdings.
	lendingItems := []lending.Holding{}
	lendingErrs := []string{}
	if chain, cerr := lending.BuildChainInteractive(r.Context(), s.lendingEnv()); cerr == nil {
		if hits, errs := chain.Search(r.Context(), lending.Query{Title: query, Author: author, Limit: 10}); len(hits) > 0 || len(errs) > 0 {
			lendingItems = append(lendingItems, hits...)
			lendingErrs = append(lendingErrs, errs...)
		}
	}
	lendingPayload := map[string]any{"items": lendingItems, "errors": lendingErrs}
	resp["lending"] = lendingPayload
	if body.BookID != nil {
		resp["book_id"] = *body.BookID
	}
	writeJSON(w, http.StatusOK, resp)
}
