package api

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/Cameron356/librarry/internal/indexers"
	"github.com/Cameron356/librarry/internal/store"
)

func indexerJSON(x *store.Indexer) map[string]any {
	cats := []int{7000}
	if x.Categories != "" {
		var c []int
		if json.Unmarshal([]byte(x.Categories), &c) == nil && c != nil {
			cats = c
		}
	}
	return map[string]any{
		"id":                        x.ID,
		"name":                      x.Name,
		"kind":                      x.Kind,
		"url":                       x.URL,
		"api_key":                   maskOrEmpty(x.APIKey),
		"api_path":                  x.APIPath,
		"categories":                cats,
		"priority":                  x.Priority,
		"enabled":                   x.Enabled,
		"enable_automatic_search":   x.EnableAutomaticSearch,
		"enable_interactive_search": x.EnableInteractiveSearch,
		"extra":                     jsonValueOr(x.Extra, "{}"),
		"last_test_at":              x.LastTestAt,
		"last_test_ok":              x.LastTestOK,
		"last_test_message":         x.LastTestMessage,
	}
}

func validIndexerKind(k string) bool {
	switch k {
	case "torznab", "newznab", "libgen", "zlib_phone":
		return true
	}
	return false
}

type indexerBody struct {
	Name                    *string        `json:"name"`
	Kind                    *string        `json:"kind"`
	URL                     *string        `json:"url"`
	APIKey                  *string        `json:"api_key"`
	APIPath                 *string        `json:"api_path"`
	Categories              *[]int         `json:"categories"`
	Priority                *int           `json:"priority"`
	Enabled                 *bool          `json:"enabled"`
	EnableAutomaticSearch   *bool          `json:"enable_automatic_search"`
	EnableInteractiveSearch *bool          `json:"enable_interactive_search"`
	Extra                   map[string]any `json:"extra"`
}

func (b *indexerBody) apply(x *store.Indexer, isCreate bool) { //nolint
	if b.Name != nil {
		x.Name = strings.TrimSpace(*b.Name)
	}
	if b.Kind != nil {
		x.Kind = *b.Kind
	}
	if b.URL != nil {
		x.URL = *b.URL
	}
	if b.APIKey != nil && !strings.HasPrefix(*b.APIKey, "••••") {
		x.APIKey = *b.APIKey
	}
	if b.APIPath != nil {
		x.APIPath = *b.APIPath
	}
	if b.Categories != nil {
		raw, _ := json.Marshal(*b.Categories)
		x.Categories = string(raw)
	}
	if b.Priority != nil {
		x.Priority = *b.Priority
	}
	if b.Enabled != nil {
		x.Enabled = *b.Enabled
	}
	if b.EnableAutomaticSearch != nil {
		x.EnableAutomaticSearch = *b.EnableAutomaticSearch
	}
	if b.EnableInteractiveSearch != nil {
		x.EnableInteractiveSearch = *b.EnableInteractiveSearch
	}
	if b.Extra != nil {
		raw, _ := json.Marshal(b.Extra)
		x.Extra = string(raw)
	}
	if isCreate {
		if x.APIPath == "" {
			x.APIPath = "/api"
		}
		if x.Categories == "" {
			x.Categories = "[7000]"
		}
		if x.Extra == "" {
			x.Extra = "{}"
		}
	}
}

func (s *Server) handleListIndexers(w http.ResponseWriter, r *http.Request) {
	items, err := s.DB.ListIndexers(r.Context())
	if err != nil {
		s.internalError(w, r, err)
		return
	}
	out := make([]map[string]any, 0, len(items))
	for i := range items {
		out = append(out, indexerJSON(&items[i]))
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": out})
}

func (s *Server) handleGetIndexer(w http.ResponseWriter, r *http.Request) {
	id, ok := parsePathID(r, "id")
	if !ok {
		writeError(w, r, http.StatusBadRequest, "bad_request", "invalid indexer id", nil)
		return
	}
	x, err := s.DB.GetIndexer(r.Context(), id)
	if err != nil {
		if isNotExist(err) {
			writeError(w, r, http.StatusNotFound, "not_found", "indexer not found", nil)
			return
		}
		s.internalError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, indexerJSON(x))
}

func (s *Server) handleCreateIndexer(w http.ResponseWriter, r *http.Request) {
	var body indexerBody
	if err := decodeJSON(r, &body); err != nil {
		s.badBody(w, r, err)
		return
	}
	if body.Name == nil || strings.TrimSpace(*body.Name) == "" {
		writeError(w, r, http.StatusUnprocessableEntity, "validation_failed", "name is required", map[string]any{"field": "name"})
		return
	}
	if body.Kind == nil || !validIndexerKind(*body.Kind) {
		writeError(w, r, http.StatusUnprocessableEntity, "validation_failed", "unknown kind", map[string]any{"field": "kind"})
		return
	}
	x := &store.Indexer{Name: strings.TrimSpace(*body.Name), Kind: *body.Kind,
		Priority: 25, Enabled: true, EnableAutomaticSearch: true, EnableInteractiveSearch: true}
	body.apply(x, true)
	if _, err := s.DB.IndexerByName(r.Context(), x.Name); err == nil {
		writeError(w, r, http.StatusConflict, "conflict", "indexer name already exists", map[string]any{"code": "indexer_exists"})
		return
	}
	if err := s.DB.CreateIndexer(r.Context(), x); err != nil {
		s.internalError(w, r, err)
		return
	}
	w.Header().Set("Location", "/api/v1/indexer/"+itoa(x.ID))
	writeJSON(w, http.StatusCreated, indexerJSON(x))
}

func (s *Server) updateIndexer(w http.ResponseWriter, r *http.Request, full bool) {
	id, ok := parsePathID(r, "id")
	if !ok {
		writeError(w, r, http.StatusBadRequest, "bad_request", "invalid indexer id", nil)
		return
	}
	x, err := s.DB.GetIndexer(r.Context(), id)
	if err != nil {
		if isNotExist(err) {
			writeError(w, r, http.StatusNotFound, "not_found", "indexer not found", nil)
			return
		}
		s.internalError(w, r, err)
		return
	}
	var body indexerBody
	if err := decodeJSON(r, &body); err != nil {
		s.badBody(w, r, err)
		return
	}
	if body.Kind != nil && !validIndexerKind(*body.Kind) {
		writeError(w, r, http.StatusUnprocessableEntity, "validation_failed", "unknown kind", map[string]any{"field": "kind"})
		return
	}
	newName := x.Name
	if body.Name != nil {
		newName = strings.TrimSpace(*body.Name)
		if newName == "" {
			writeError(w, r, http.StatusUnprocessableEntity, "validation_failed", "name cannot be empty", map[string]any{"field": "name"})
			return
		}
	}
	if newName != x.Name {
		if other, err := s.DB.IndexerByName(r.Context(), newName); err == nil && other != nil && other.ID != x.ID {
			writeError(w, r, http.StatusConflict, "conflict", "indexer name already exists", map[string]any{"code": "indexer_exists"})
			return
		}
	}
	body.apply(x, false)
	if err := s.DB.UpdateIndexer(r.Context(), x); err != nil {
		s.internalError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, indexerJSON(x))
}

func (s *Server) handlePutIndexer(w http.ResponseWriter, r *http.Request) {
	s.updateIndexer(w, r, true)
}

func (s *Server) handlePatchIndexer(w http.ResponseWriter, r *http.Request) {
	s.updateIndexer(w, r, false)
}

func (s *Server) handleDeleteIndexer(w http.ResponseWriter, r *http.Request) {
	id, ok := parsePathID(r, "id")
	if !ok {
		writeError(w, r, http.StatusBadRequest, "bad_request", "invalid indexer id", nil)
		return
	}
	if err := s.DB.DeleteIndexer(r.Context(), id); err != nil {
		if isNotExist(err) {
			writeError(w, r, http.StatusNotFound, "not_found", "indexer not found", nil)
			return
		}
		s.internalError(w, r, err)
		return
	}
	writeNoContent(w)
}

func (s *Server) handleTestIndexerUnsaved(w http.ResponseWriter, r *http.Request) {
	var body indexerBody
	if err := decodeJSON(r, &body); err != nil {
		s.badBody(w, r, err)
		return
	}
	if body.Kind == nil || !validIndexerKind(*body.Kind) {
		writeError(w, r, http.StatusUnprocessableEntity, "validation_failed", "unknown kind", map[string]any{"field": "kind"})
		return
	}
	x := &store.Indexer{Kind: *body.Kind, Extra: "{}", Categories: "[7000]"}
	body.apply(x, true)
	res := s.testIndexer(r.Context(), x)
	writeJSON(w, http.StatusOK, res)
}

func (s *Server) handleTestIndexerSaved(w http.ResponseWriter, r *http.Request) {
	id, ok := parsePathID(r, "id")
	if !ok {
		writeError(w, r, http.StatusBadRequest, "bad_request", "invalid indexer id", nil)
		return
	}
	x, err := s.DB.GetIndexer(r.Context(), id)
	if err != nil {
		if isNotExist(err) {
			writeError(w, r, http.StatusNotFound, "not_found", "indexer not found", nil)
			return
		}
		s.internalError(w, r, err)
		return
	}
	res := s.testIndexer(r.Context(), x)
	_ = s.DB.SetIndexerTest(r.Context(), x.ID, res["ok"].(bool), res["message"].(string))
	writeJSON(w, http.StatusOK, res)
}

func (s *Server) testIndexer(ctx context.Context, x *store.Indexer) map[string]any {
	start := time.Now()
	ix, err := indexers.BuildWithDB(x, s.Cfg, s.DB)
	if err != nil {
		return map[string]any{
			"ok": false, "message": err.Error(), "elapsed_ms": time.Since(start).Milliseconds(),
			"details": map[string]any{},
		}
	}
	res := ix.Test(ctx)
	details := res.Details
	if details == nil {
		details = map[string]any{}
	}
	return map[string]any{
		"ok":         res.OK,
		"message":    res.Message,
		"elapsed_ms": res.ElapsedMS,
		"details":    details,
	}
}

func (s *Server) handleIndexerCaps(w http.ResponseWriter, r *http.Request) {
	id, ok := parsePathID(r, "id")
	if !ok {
		writeError(w, r, http.StatusBadRequest, "bad_request", "invalid indexer id", nil)
		return
	}
	x, err := s.DB.GetIndexer(r.Context(), id)
	if err != nil {
		if isNotExist(err) {
			writeError(w, r, http.StatusNotFound, "not_found", "indexer not found", nil)
			return
		}
		s.internalError(w, r, err)
		return
	}
	ix, err := indexers.BuildWithDB(x, s.Cfg, s.DB)
	if err != nil {
		writeError(w, r, http.StatusUnprocessableEntity, "validation_failed", err.Error(), nil)
		return
	}
	caps, err := ix.Capabilities(r.Context())
	if err != nil {
		writeError(w, r, http.StatusInternalServerError, "internal", "failed to fetch caps",
			map[string]any{"message": indexers.ScrubSecret(err.Error(), x.APIKey)})
		return
	}
	cats := caps.Categories
	if cats == nil {
		cats = []indexers.Category{}
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"search":     caps.Search,
		"booksearch": caps.BookSearch,
		"tvsearch":   caps.TVSearch,
		"searching": map[string]any{
			"search": caps.Search, "booksearch": caps.BookSearch, "tvsearch": caps.TVSearch,
		},
		"categories":    cats,
		"default_limit": caps.DefaultLimit,
		"max_limit":     caps.MaxLimit,
		"limits":        map[string]any{"default": caps.DefaultLimit, "max": caps.MaxLimit},
		"protocol":      caps.Protocol,
	})
}

func prowlarrSlug(s string) string {
	s = strings.ToLower(strings.TrimSpace(s))
	var b strings.Builder
	lastDash := false
	for _, r := range s {
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') {
			b.WriteRune(r)
			lastDash = false
		} else if !lastDash {
			b.WriteRune('-')
			lastDash = true
		}
	}
	return strings.Trim(b.String(), "-")
}

func jsonInt(v any) int64 {
	switch t := v.(type) {
	case float64:
		return int64(t)
	case json.Number:
		n, _ := t.Int64()
		return n
	case int64:
		return t
	case int:
		return int64(t)
	case string:
		var n int64
		fmt.Sscanf(strings.TrimSpace(t), "%d", &n)
		return n
	}
	return 0
}

func jsonStr(v any) string {
	if s, ok := v.(string); ok {
		return s
	}
	return ""
}

// handleImportProwlarr upserts one indexers row per Prowlarr indexer using the
// per-indexer Torznab proxy URL.
func (s *Server) handleImportProwlarr(w http.ResponseWriter, r *http.Request) {
	var body struct {
		URL        string   `json:"url"`
		APIKey     string   `json:"api_key"`
		Protocols  []string `json:"protocols"`
		Categories []int    `json:"categories"`
	}
	if err := decodeJSON(r, &body); err != nil {
		s.badBody(w, r, err)
		return
	}
	base := strings.TrimRight(strings.TrimSpace(body.URL), "/")
	if base == "" {
		writeError(w, r, http.StatusUnprocessableEntity, "validation_failed", "url is required",
			map[string]any{"field": "url"})
		return
	}
	client := s.HTTPClient
	if client == nil {
		client = &http.Client{Timeout: 10 * time.Second}
	}
	req, err := http.NewRequestWithContext(r.Context(), "GET", base+"/api/v1/indexer", nil)
	if err != nil {
		writeError(w, r, http.StatusUnprocessableEntity, "validation_failed", "invalid url", map[string]any{"field": "url"})
		return
	}
	if body.APIKey != "" {
		req.Header.Set("X-Api-Key", body.APIKey)
	}
	resp, err := client.Do(req)
	if err != nil {
		writeError(w, r, http.StatusInternalServerError, "internal", "prowlarr request failed",
			map[string]any{"message": indexers.ScrubSecret(err.Error(), body.APIKey)})
		return
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		writeError(w, r, http.StatusInternalServerError, "internal",
			fmt.Sprintf("prowlarr returned HTTP %d", resp.StatusCode),
			map[string]any{"message": indexers.ScrubSecret(strings.TrimSpace(string(raw)), body.APIKey)})
		return
	}
	var list []map[string]any
	dec := json.NewDecoder(strings.NewReader(string(raw)))
	dec.UseNumber()
	if err := dec.Decode(&list); err != nil {
		writeError(w, r, http.StatusInternalServerError, "internal", "invalid prowlarr response", nil)
		return
	}
	protocolFilter := map[string]bool{}
	for _, p := range body.Protocols {
		protocolFilter[strings.ToLower(strings.TrimSpace(p))] = true
	}
	cats := body.Categories
	if len(cats) == 0 {
		cats = []int{7000}
	}
	catsJSON, _ := json.Marshal(cats)
	created, updated, skipped := 0, 0, 0
	items := []map[string]any{}
	for _, it := range list {
		id := jsonInt(it["id"])
		protocol := strings.ToLower(strings.TrimSpace(jsonStr(it["protocol"])))
		if protocol == "" {
			if def, ok := it["definition"].(map[string]any); ok {
				protocol = strings.ToLower(strings.TrimSpace(jsonStr(def["protocol"])))
			}
		}
		if len(protocolFilter) > 0 && !protocolFilter[protocol] {
			skipped++
			continue
		}
		display := ""
		if def, ok := it["definition"].(map[string]any); ok {
			display = jsonStr(def["name"])
		}
		if display == "" {
			display = jsonStr(it["name"])
		}
		if display == "" {
			display = fmt.Sprintf("%d", id)
		}
		slug := prowlarrSlug(display)
		if slug == "" {
			slug = fmt.Sprintf("%d", id)
		}
		name := "prowlarr-" + slug
		kind := "torznab"
		if protocol == "usenet" {
			kind = "newznab"
		}
		extra, _ := json.Marshal(map[string]any{"prowlarr_indexer_id": id, "protocol": protocol})
		url := fmt.Sprintf("%s/%d/api", base, id)
		if existing, gerr := s.DB.IndexerByName(r.Context(), name); gerr == nil && existing != nil {
			existing.Kind = kind
			existing.URL = url
			existing.APIKey = body.APIKey
			existing.Categories = string(catsJSON)
			existing.Priority = 50 + int(id)
			existing.Extra = string(extra)
			if err := s.DB.UpdateIndexer(r.Context(), existing); err != nil {
				s.internalError(w, r, err)
				return
			}
			updated++
			items = append(items, indexerJSON(existing))
			continue
		}
		x := &store.Indexer{
			Name: name, Kind: kind, URL: url, APIKey: body.APIKey, APIPath: "/api",
			Categories: string(catsJSON), Priority: 50 + int(id),
			Enabled: true, EnableAutomaticSearch: true, EnableInteractiveSearch: true,
			Extra: string(extra),
		}
		if err := s.DB.CreateIndexer(r.Context(), x); err != nil {
			s.internalError(w, r, err)
			return
		}
		created++
		items = append(items, indexerJSON(x))
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"created": created, "updated": updated, "skipped": skipped, "items": items,
	})
}
