package api

import (
	"encoding/json"
	"net/http"
	"strings"

	"github.com/Cameron356/librarry/internal/store"
)

func structToMap(v any) map[string]any {
	raw, _ := json.Marshal(v)
	out := map[string]any{}
	_ = json.Unmarshal(raw, &out)
	return out
}

func seriesMap(s *store.Series) map[string]any {
	return structToMap(s)
}

func (s *Server) handleListSeries(w http.ResponseWriter, r *http.Request) {
	page, pageSize, offset, err := parsePage(r)
	if err != nil {
		writeError(w, r, http.StatusBadRequest, "bad_request", err.Error(), nil)
		return
	}
	mon, err := parseBoolQuery(r, "monitored")
	if err != nil {
		writeError(w, r, http.StatusBadRequest, "bad_request", err.Error(), nil)
		return
	}
	authorID, err := parseInt64Query(r, "author_id")
	if err != nil {
		writeError(w, r, http.StatusBadRequest, "bad_request", err.Error(), nil)
		return
	}
	q := r.URL.Query()
	status := q.Get("status")
	if status != "" && status != "continuing" && status != "ended" && status != "unknown" {
		writeError(w, r, http.StatusBadRequest, "bad_request", "invalid status filter", nil)
		return
	}
	sortBy := q.Get("sort")
	if sortBy == "" {
		sortBy = "name"
	}
	if sortBy != "name" && sortBy != "added_at" && sortBy != "last_num" {
		writeError(w, r, http.StatusBadRequest, "bad_request", "invalid sort", nil)
		return
	}
	order := q.Get("order")
	if order != "" && order != "asc" && order != "desc" {
		writeError(w, r, http.StatusBadRequest, "bad_request", "invalid order", nil)
		return
	}
	items, total, err := s.DB.ListSeries(r.Context(), store.SeriesFilter{
		Monitored: mon, Query: q.Get("q"), AuthorID: authorID, Status: status,
		Sort: sortBy, Order: order, Limit: pageSize, Offset: offset,
	})
	if err != nil {
		s.internalError(w, r, err)
		return
	}
	out := make([]map[string]any, 0, len(items))
	for i := range items {
		out = append(out, seriesMap(&items[i]))
	}
	writeCollection(w, page, pageSize, total, out)
}

func (s *Server) handleGetSeries(w http.ResponseWriter, r *http.Request) {
	id, ok := parsePathID(r, "id")
	if !ok {
		writeError(w, r, http.StatusBadRequest, "bad_request", "invalid series id", nil)
		return
	}
	ser, err := s.DB.GetSeries(r.Context(), id)
	if err != nil {
		if isNotExist(err) {
			writeError(w, r, http.StatusNotFound, "not_found", "series not found", nil)
			return
		}
		s.internalError(w, r, err)
		return
	}
	books, _, err := s.DB.ListBooks(r.Context(), store.BookFilter{SeriesID: &id, Limit: 100000})
	if err != nil {
		s.internalError(w, r, err)
		return
	}
	bookItems := make([]map[string]any, 0, len(books))
	for i := range books {
		bookItems = append(bookItems, structToMap(&books[i]))
	}
	out := seriesMap(ser)
	out["books"] = bookItems
	writeJSON(w, http.StatusOK, out)
}

type seriesBody struct {
	Name           *string   `json:"name"`
	Author         *string   `json:"author"`
	Monitored      *bool     `json:"monitored"`
	LastNum        *int64    `json:"last_num"`
	Match          *[]string `json:"match"`
	Query          *string   `json:"query"`
	Status         *string   `json:"status"`
	LibraryRelpath *string   `json:"library_relpath"`
}

func validateSeriesStatus(st string) bool {
	return st == "continuing" || st == "ended" || st == "unknown"
}

func (s *Server) handleCreateSeries(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Name           string   `json:"name"`
		Author         string   `json:"author"`
		Monitored      bool     `json:"monitored"`
		LastNum        *int64   `json:"last_num"`
		Match          []string `json:"match"`
		Query          string   `json:"query"`
		Status         string   `json:"status"`
		LibraryRelpath string   `json:"library_relpath"`
	}
	if err := decodeJSON(r, &body); err != nil {
		s.badBody(w, r, err)
		return
	}
	name := strings.TrimSpace(body.Name)
	if name == "" {
		writeError(w, r, http.StatusUnprocessableEntity, "validation_failed", "name is required", map[string]any{"field": "name"})
		return
	}
	status := body.Status
	if status == "" {
		status = "continuing"
	}
	if !validateSeriesStatus(status) {
		writeError(w, r, http.StatusUnprocessableEntity, "validation_failed", "invalid status", map[string]any{"field": "status"})
		return
	}
	if existing, err := s.DB.SeriesByNorm(r.Context(), store.NormName(name)); err == nil && existing != nil {
		writeError(w, r, http.StatusConflict, "conflict", "series already exists",
			map[string]any{"code": "series_exists", "existing_id": existing.ID})
		return
	}
	ser := &store.Series{
		Name: name, NameNorm: store.NormName(name), Author: body.Author,
		Monitored: body.Monitored, LastNum: body.LastNum, Match: body.Match,
		Query: body.Query, Status: status, LibraryRelpath: body.LibraryRelpath,
		Sources: []string{"api"},
	}
	if ser.Author != "" {
		if id, name, err := s.DB.EnsureAuthor(r.Context(), ser.Author); err == nil {
			ser.AuthorID = &id
			ser.Author = name
		}
	}
	if err := s.DB.CreateSeries(r.Context(), ser); err != nil {
		s.internalError(w, r, err)
		return
	}
	w.Header().Set("Location", "/api/v1/series/"+itoa(ser.ID))
	writeJSON(w, http.StatusCreated, seriesMap(ser))
}

func (s *Server) handlePatchSeries(w http.ResponseWriter, r *http.Request) {
	id, ok := parsePathID(r, "id")
	if !ok {
		writeError(w, r, http.StatusBadRequest, "bad_request", "invalid series id", nil)
		return
	}
	ser, err := s.DB.GetSeries(r.Context(), id)
	if err != nil {
		if isNotExist(err) {
			writeError(w, r, http.StatusNotFound, "not_found", "series not found", nil)
			return
		}
		s.internalError(w, r, err)
		return
	}
	var body seriesBody
	if err := decodeJSON(r, &body); err != nil {
		s.badBody(w, r, err)
		return
	}
	if body.Name != nil {
		name := strings.TrimSpace(*body.Name)
		if name == "" {
			writeError(w, r, http.StatusUnprocessableEntity, "validation_failed", "name cannot be empty", map[string]any{"field": "name"})
			return
		}
		nn := store.NormName(name)
		if nn != ser.NameNorm {
			if existing, err := s.DB.SeriesByNorm(r.Context(), nn); err == nil && existing != nil && existing.ID != ser.ID {
				writeError(w, r, http.StatusConflict, "conflict", "series name clashes with an existing series",
					map[string]any{"code": "series_exists", "existing_id": existing.ID})
				return
			}
		}
		ser.Name = name
		ser.NameNorm = nn
	}
	if body.Author != nil {
		ser.Author = *body.Author
		if ser.Author != "" {
			if aid, aname, err := s.DB.EnsureAuthor(r.Context(), ser.Author); err == nil {
				ser.AuthorID = &aid
				ser.Author = aname
			}
		} else {
			ser.AuthorID = nil
		}
	}
	if body.Monitored != nil {
		ser.Monitored = *body.Monitored
	}
	if body.LastNum != nil {
		ser.LastNum = body.LastNum
	}
	if body.Match != nil {
		ser.Match = *body.Match
		ser.MatchTokens = store.EncodeStrings(*body.Match)
	}
	if body.Query != nil {
		ser.Query = *body.Query
	}
	if body.Status != nil {
		if !validateSeriesStatus(*body.Status) {
			writeError(w, r, http.StatusUnprocessableEntity, "validation_failed", "invalid status", map[string]any{"field": "status"})
			return
		}
		ser.Status = *body.Status
	}
	if body.LibraryRelpath != nil {
		ser.LibraryRelpath = *body.LibraryRelpath
	}
	if err := s.DB.UpdateSeries(r.Context(), ser); err != nil {
		s.internalError(w, r, err)
		return
	}
	// Re-read counts.
	if fresh, err := s.DB.GetSeries(r.Context(), id); err == nil {
		ser = fresh
	}
	writeJSON(w, http.StatusOK, seriesMap(ser))
}

func (s *Server) handlePutSeries(w http.ResponseWriter, r *http.Request) {
	id, ok := parsePathID(r, "id")
	if !ok {
		writeError(w, r, http.StatusBadRequest, "bad_request", "invalid series id", nil)
		return
	}
	ser, err := s.DB.GetSeries(r.Context(), id)
	if err != nil {
		if isNotExist(err) {
			writeError(w, r, http.StatusNotFound, "not_found", "series not found", nil)
			return
		}
		s.internalError(w, r, err)
		return
	}
	var body struct {
		Name           string   `json:"name"`
		Author         string   `json:"author"`
		Monitored      bool     `json:"monitored"`
		LastNum        *int64   `json:"last_num"`
		Match          []string `json:"match"`
		Query          string   `json:"query"`
		Status         string   `json:"status"`
		LibraryRelpath string   `json:"library_relpath"`
	}
	if err := decodeJSON(r, &body); err != nil {
		s.badBody(w, r, err)
		return
	}
	name := strings.TrimSpace(body.Name)
	if name == "" {
		writeError(w, r, http.StatusUnprocessableEntity, "validation_failed", "name is required", map[string]any{"field": "name"})
		return
	}
	nn := store.NormName(name)
	if nn != ser.NameNorm {
		if existing, err := s.DB.SeriesByNorm(r.Context(), nn); err == nil && existing != nil && existing.ID != ser.ID {
			writeError(w, r, http.StatusConflict, "conflict", "series name clashes with an existing series",
				map[string]any{"code": "series_exists", "existing_id": existing.ID})
			return
		}
	}
	status := body.Status
	if status == "" {
		status = "continuing"
	}
	if !validateSeriesStatus(status) {
		writeError(w, r, http.StatusUnprocessableEntity, "validation_failed", "invalid status", map[string]any{"field": "status"})
		return
	}
	ser.Name = name
	ser.NameNorm = nn
	ser.Author = body.Author
	ser.AuthorID = nil
	if ser.Author != "" {
		if aid, aname, err := s.DB.EnsureAuthor(r.Context(), ser.Author); err == nil {
			ser.AuthorID = &aid
			ser.Author = aname
		}
	}
	ser.Monitored = body.Monitored
	ser.LastNum = body.LastNum
	ser.Match = body.Match
	ser.MatchTokens = store.EncodeStrings(body.Match)
	ser.Query = body.Query
	ser.Status = status
	ser.LibraryRelpath = body.LibraryRelpath
	if err := s.DB.UpdateSeries(r.Context(), ser); err != nil {
		s.internalError(w, r, err)
		return
	}
	if fresh, err := s.DB.GetSeries(r.Context(), id); err == nil {
		ser = fresh
	}
	writeJSON(w, http.StatusOK, seriesMap(ser))
}

func (s *Server) handleDeleteSeries(w http.ResponseWriter, r *http.Request) {
	id, ok := parsePathID(r, "id")
	if !ok {
		writeError(w, r, http.StatusBadRequest, "bad_request", "invalid series id", nil)
		return
	}
	force := r.URL.Query().Get("force") == "true"
	if _, err := s.DB.GetSeries(r.Context(), id); err != nil {
		if isNotExist(err) {
			writeError(w, r, http.StatusNotFound, "not_found", "series not found", nil)
			return
		}
		s.internalError(w, r, err)
		return
	}
	qN, hN, err := s.DB.SeriesTrackedCounts(r.Context(), id)
	if err != nil {
		s.internalError(w, r, err)
		return
	}
	if (qN > 0 || hN > 0) && !force {
		writeError(w, r, http.StatusConflict, "conflict", "series has tracked items",
			map[string]any{"code": "series_has_tracked_items", "queue": qN, "history": hN})
		return
	}
	if force {
		err = s.DB.CascadeDeleteSeries(r.Context(), id)
	} else {
		err = s.DB.DeleteSeries(r.Context(), id)
	}
	if err != nil {
		if isNotExist(err) {
			writeError(w, r, http.StatusNotFound, "not_found", "series not found", nil)
			return
		}
		s.internalError(w, r, err)
		return
	}
	writeNoContent(w)
}
