package api

import (
	"encoding/json"
	"net/http"
	"strings"

	"github.com/Cameron356/librarry/internal/store"
)

func blocklistJSON(b *store.BlocklistEntry) map[string]any {
	return map[string]any{
		"id":         b.ID,
		"book_id":    b.BookID,
		"series_id":  b.SeriesID,
		"title":      b.Title,
		"title_norm": b.TitleNorm,
		"hash":       b.Hash,
		"source":     b.Source,
		"indexer_id": b.IndexerID,
		"reason":     b.Reason,
		"message":    b.Message,
		"created_at": b.CreatedAt,
	}
}

func (s *Server) handleListBlocklist(w http.ResponseWriter, r *http.Request) {
	page, pageSize, offset, err := parsePage(r)
	if err != nil {
		writeError(w, r, http.StatusBadRequest, "bad_request", err.Error(), nil)
		return
	}
	q := r.URL.Query()
	bookID, err := parseInt64Query(r, "book_id")
	if err != nil {
		writeError(w, r, http.StatusBadRequest, "bad_request", err.Error(), nil)
		return
	}
	filter := store.BlocklistFilter{
		BookID:    bookID,
		Hash:      strings.TrimSpace(q.Get("hash")),
		TitleNorm: strings.TrimSpace(q.Get("title_norm")),
		Limit:     pageSize,
		Offset:    offset,
	}
	items, total, err := s.DB.BlocklistList(r.Context(), filter)
	if err != nil {
		s.internalError(w, r, err)
		return
	}
	out := make([]map[string]any, 0, len(items))
	for i := range items {
		out = append(out, blocklistJSON(&items[i]))
	}
	writeCollection(w, page, pageSize, total, out)
}

func (s *Server) handleCreateBlocklist(w http.ResponseWriter, r *http.Request) {
	var body struct {
		BookID *int64 `json:"book_id"`
		Hash   string `json:"hash"`
		Title  string `json:"title"`
		Source string `json:"source"`
		Reason string `json:"reason"`
	}
	if err := decodeJSON(r, &body); err != nil {
		s.badBody(w, r, err)
		return
	}
	hash := strings.TrimSpace(body.Hash)
	title := strings.TrimSpace(body.Title)
	if hash == "" && title == "" {
		writeError(w, r, http.StatusUnprocessableEntity, "validation_failed", "hash or title is required",
			map[string]any{"field": "hash"})
		return
	}
	entry := &store.BlocklistEntry{
		BookID: body.BookID,
		Title:  title,
		Hash:   hash,
		Source: body.Source,
		Reason: body.Reason,
	}
	if body.BookID != nil {
		b, berr := s.DB.GetBook(r.Context(), *body.BookID)
		if berr != nil {
			if isNotExist(berr) {
				writeError(w, r, http.StatusNotFound, "not_found", "book not found", nil)
				return
			}
			s.internalError(w, r, berr)
			return
		}
		entry.SeriesID = b.SeriesID
		if entry.Title == "" {
			entry.Title = b.Title
		}
	}
	entry.TitleNorm = store.TitleNorm(entry.Title)
	if err := s.DB.BlocklistAddEntry(r.Context(), entry); err != nil {
		s.internalError(w, r, err)
		return
	}
	if entry.ID == 0 && entry.Hash != "" {
		// Duplicate hash: return the existing row.
		rows, _, lerr := s.DB.BlocklistList(r.Context(), store.BlocklistFilter{Hash: entry.Hash, Limit: 1})
		if lerr == nil && len(rows) > 0 {
			entry = &rows[0]
		}
	}
	w.Header().Set("Location", "/api/v1/blocklist/"+itoa(entry.ID))
	writeJSON(w, http.StatusCreated, blocklistJSON(entry))
}

func (s *Server) handleDeleteBlocklist(w http.ResponseWriter, r *http.Request) {
	id, ok := parsePathID(r, "id")
	if !ok {
		writeError(w, r, http.StatusBadRequest, "bad_request", "invalid blocklist id", nil)
		return
	}
	if err := s.DB.BlocklistDelete(r.Context(), id); err != nil {
		if isNotExist(err) {
			writeError(w, r, http.StatusNotFound, "not_found", "blocklist entry not found", nil)
			return
		}
		s.internalError(w, r, err)
		return
	}
	writeNoContent(w)
}

var _ = json.Valid
