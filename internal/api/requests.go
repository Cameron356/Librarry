package api

import (
	"context"
	"net/http"
	"strings"

	"github.com/Cameron356/librarry/internal/auth"
	"github.com/Cameron356/librarry/internal/store"
)

// ---- request portal: /request ----

// ownerUserID resolves the users.id for the current identity. Session users
// carry a real UserID; API keys do not, so a disabled-for-login local user row
// is created on demand (create=true) or looked up (create=false).
func (s *Server) ownerUserID(ctx context.Context, id *auth.Identity, create bool) (int64, error) {
	if id == nil {
		return 0, store.ErrNotExist
	}
	if id.UserID > 0 {
		return id.UserID, nil
	}
	if create {
		u, err := s.DB.EnsureUserForIdentity(ctx, id.Username, id.Role)
		if err != nil {
			return 0, err
		}
		return u.ID, nil
	}
	u, err := s.DB.GetUserByName(ctx, id.Username)
	if err != nil {
		return 0, nil
	}
	return u.ID, nil
}

// requestOut adds derived book status and lazily reconciles 'ready' states.
func (s *Server) requestOut(ctx context.Context, req *store.Request) map[string]any {
	bookStatus := ""
	hasFile := false
	if req.BookID != nil {
		if b, err := s.DB.GetBook(ctx, *req.BookID); err == nil {
			bookStatus = b.Status
		}
		if hf, err := s.DB.BookHasVerifiedFile(ctx, *req.BookID); err == nil {
			hasFile = hf
		}
		if req.Status == "approved" || req.Status == "searching" {
			eff := req.Status
			if hasFile || bookStatus == "imported" {
				eff = "available"
			} else if bookStatus == "searching" || bookStatus == "grabbed" {
				eff = "searching"
			} else if active, _ := s.DB.BookHasActiveQueue(ctx, *req.BookID); active {
				eff = "searching"
			}
			if eff != req.Status {
				req.Status = eff
				_ = s.DB.SetRequestStatus(ctx, req.ID, eff)
			}
		}
	}
	out := structToMap(req)
	out["book_status"] = bookStatus
	out["has_file"] = hasFile
	return out
}

func (s *Server) handleCreateRequest(w http.ResponseWriter, r *http.Request) {
	id := auth.FromContext(r.Context())
	if id == nil {
		writeError(w, r, http.StatusUnauthorized, "unauthorized", "authentication required", nil)
		return
	}
	var body struct {
		Title  string `json:"title"`
		Author string `json:"author"`
		ISBN   string `json:"isbn"`
		Year   *int64 `json:"year"`
		Note   string `json:"note"`
	}
	if err := decodeJSON(r, &body); err != nil {
		s.badBody(w, r, err)
		return
	}
	title := strings.TrimSpace(body.Title)
	if title == "" {
		writeError(w, r, http.StatusUnprocessableEntity, "validation_failed", "title is required",
			map[string]any{"field": "title"})
		return
	}
	if body.Year != nil && (*body.Year < 0 || *body.Year > 9999) {
		writeError(w, r, http.StatusUnprocessableEntity, "validation_failed", "invalid year",
			map[string]any{"field": "year"})
		return
	}
	ownerID, err := s.ownerUserID(r.Context(), id, true)
	if err != nil {
		s.internalError(w, r, err)
		return
	}
	if dup, derr := s.DB.ActiveRequestByUserTitle(r.Context(), ownerID, store.TitleNorm(title)); derr == nil && dup != nil {
		writeError(w, r, http.StatusConflict, "conflict", "you already requested this book",
			map[string]any{"code": "already_requested", "request_id": dup.ID})
		return
	}
	auto := s.DB.SettingBool(r.Context(), "requests.auto_approve", true)
	req := &store.Request{
		UserID: ownerID,
		Title:  title,
		Author: strings.TrimSpace(body.Author),
		ISBN:   strings.TrimSpace(body.ISBN),
		Year:   body.Year,
		Note:   strings.TrimSpace(body.Note),
		Status: "pending",
	}
	if auto {
		req.Status = "approved"
	}
	if err := s.DB.CreateRequest(r.Context(), req); err != nil {
		s.internalError(w, r, err)
		return
	}
	if auto {
		if err := s.approveFlow(r.Context(), req, nil); err != nil {
			s.internalError(w, r, err)
			return
		}
	}
	fresh, err := s.DB.GetRequest(r.Context(), req.ID)
	if err != nil {
		s.internalError(w, r, err)
		return
	}
	w.Header().Set("Location", "/api/v1/request/"+itoa(fresh.ID))
	writeJSON(w, http.StatusCreated, s.requestOut(r.Context(), fresh))
}

// ensureRequestBook links an existing book by normalised title (in any series)
// or creates a monitored standalone wanted book sourced from the request.
func (s *Server) ensureRequestBook(ctx context.Context, req *store.Request) (*store.Book, error) {
	if req.BookID != nil {
		if b, err := s.DB.GetBook(ctx, *req.BookID); err == nil && b != nil {
			return b, nil
		}
	}
	tn := store.TitleNorm(req.Title)
	if b, err := s.DB.BookByTitleNormAnySeries(ctx, tn); err == nil && b != nil {
		hasFile, _ := s.DB.BookHasVerifiedFile(ctx, b.ID)
		if !hasFile && (!b.Monitored || b.Status == "unmonitored") {
			b.Monitored = true
			b.Status = "wanted"
			b.Sources = store.UnionSources(b.Sources, []string{"request"})
			if err := s.DB.UpdateBook(ctx, b); err != nil {
				return nil, err
			}
		}
		return b, nil
	} else if err != nil && !isNotExist(err) {
		return nil, err
	}
	nb := &store.Book{
		Title:     req.Title,
		TitleNorm: tn,
		Author:    req.Author,
		Year:      req.Year,
		ISBN:      req.ISBN,
		Language:  "en",
		Monitored: true,
		Status:    "wanted",
		Sources:   []string{"request"},
	}
	if err := s.DB.CreateBook(ctx, nb); err != nil {
		return nil, err
	}
	return s.DB.GetBook(ctx, nb.ID)
}

// approveFlow links/creates the book for an approved request and enqueues the
// targeted SearchMissing job (which grabs + imports via the normal pipeline).
func (s *Server) approveFlow(ctx context.Context, req *store.Request, decidedBy *int64) error {
	b, err := s.ensureRequestBook(ctx, req)
	if err != nil {
		return err
	}
	req.BookID = &b.ID
	req.SeriesID = b.SeriesID
	req.Status = "approved"
	req.DecidedBy = decidedBy
	now := store.Now()
	req.DecidedAt = &now
	if err := s.DB.UpdateRequest(ctx, req); err != nil {
		return err
	}
	_ = s.DB.ReconcileRequestsForBook(ctx, b.ID)
	if fresh, ferr := s.DB.GetRequest(ctx, req.ID); ferr == nil {
		*req = *fresh
	}
	hasFile, _ := s.DB.BookHasVerifiedFile(ctx, b.ID)
	if req.Status == "available" || hasFile {
		return nil
	}
	bookID := b.ID
	in := store.JobInput{
		Name:        "SearchMissing",
		BookID:      &bookID,
		Args:        `{"grab":true}`,
		TriggerSrc:  "api",
		MaxAttempts: store.DefaultMaxAttempts("SearchMissing"),
	}
	if s.Jobs != nil {
		_, _, err = s.Jobs.Enqueue(ctx, in)
	} else {
		_, _, err = s.DB.EnqueueJob(ctx, in)
	}
	return err
}

func (s *Server) handleListRequests(w http.ResponseWriter, r *http.Request) {
	id := auth.FromContext(r.Context())
	if id == nil {
		writeError(w, r, http.StatusUnauthorized, "unauthorized", "authentication required", nil)
		return
	}
	page, pageSize, offset, err := parsePage(r)
	if err != nil {
		writeError(w, r, http.StatusBadRequest, "bad_request", err.Error(), nil)
		return
	}
	status := strings.TrimSpace(r.URL.Query().Get("status"))
	if status != "" && !store.ValidRequestStatus(status) {
		writeError(w, r, http.StatusBadRequest, "bad_request", "invalid status filter", nil)
		return
	}
	filter := store.RequestFilter{Status: status, Limit: pageSize, Offset: offset}
	if id.Role != "admin" {
		ownerID, oerr := s.ownerUserID(r.Context(), id, false)
		if oerr != nil {
			s.internalError(w, r, oerr)
			return
		}
		if ownerID == 0 {
			writeCollection(w, page, pageSize, 0, []map[string]any{})
			return
		}
		filter.UserID = &ownerID
	} else if uid, uerr := parseInt64Query(r, "user_id"); uerr != nil {
		writeError(w, r, http.StatusBadRequest, "bad_request", uerr.Error(), nil)
		return
	} else if uid != nil {
		filter.UserID = uid
	}
	items, total, err := s.DB.ListRequests(r.Context(), filter)
	if err != nil {
		s.internalError(w, r, err)
		return
	}
	out := make([]map[string]any, 0, len(items))
	for i := range items {
		out = append(out, s.requestOut(r.Context(), &items[i]))
	}
	writeCollection(w, page, pageSize, total, out)
}

func (s *Server) loadRequestForCaller(w http.ResponseWriter, r *http.Request) (*store.Request, *auth.Identity, bool) {
	id, ok := parsePathID(r, "id")
	if !ok {
		writeError(w, r, http.StatusBadRequest, "bad_request", "invalid request id", nil)
		return nil, nil, false
	}
	ident := auth.FromContext(r.Context())
	if ident == nil {
		writeError(w, r, http.StatusUnauthorized, "unauthorized", "authentication required", nil)
		return nil, nil, false
	}
	req, err := s.DB.GetRequest(r.Context(), id)
	if err != nil {
		if isNotExist(err) {
			writeError(w, r, http.StatusNotFound, "not_found", "request not found", nil)
			return nil, nil, false
		}
		s.internalError(w, r, err)
		return nil, nil, false
	}
	return req, ident, true
}

func (s *Server) callerOwnsRequest(r *http.Request, ident *auth.Identity, req *store.Request) bool {
	if ident.Role == "admin" {
		return true
	}
	ownerID, err := s.ownerUserID(r.Context(), ident, false)
	if err != nil || ownerID == 0 {
		return false
	}
	return req.UserID == ownerID
}

func (s *Server) handleGetRequest(w http.ResponseWriter, r *http.Request) {
	req, ident, ok := s.loadRequestForCaller(w, r)
	if !ok {
		return
	}
	if !s.callerOwnsRequest(r, ident, req) {
		writeError(w, r, http.StatusForbidden, "forbidden", "you cannot view this request", nil)
		return
	}
	writeJSON(w, http.StatusOK, s.requestOut(r.Context(), req))
}

func (s *Server) handleDeleteRequest(w http.ResponseWriter, r *http.Request) {
	req, ident, ok := s.loadRequestForCaller(w, r)
	if !ok {
		return
	}
	if ident.Role != "admin" {
		if !s.callerOwnsRequest(r, ident, req) {
			writeError(w, r, http.StatusForbidden, "forbidden", "you cannot delete this request", nil)
			return
		}
		// Derive the effective status first so searching/available requests
		// cannot be cancelled by their owner.
		_ = s.requestOut(r.Context(), req)
		if req.Status != "pending" && req.Status != "approved" {
			writeError(w, r, http.StatusConflict, "conflict", "request can no longer be cancelled",
				map[string]any{"code": "request_not_cancellable", "status": req.Status})
			return
		}
	}
	if err := s.DB.DeleteRequest(r.Context(), req.ID); err != nil {
		if isNotExist(err) {
			writeError(w, r, http.StatusNotFound, "not_found", "request not found", nil)
			return
		}
		s.internalError(w, r, err)
		return
	}
	writeNoContent(w)
}

func (s *Server) handleApproveRequest(w http.ResponseWriter, r *http.Request) {
	req, ident, ok := s.loadRequestForCaller(w, r)
	if !ok {
		return
	}
	_ = s.requestOut(r.Context(), req)
	if req.Status == "denied" {
		writeError(w, r, http.StatusConflict, "conflict", "request was denied", map[string]any{"code": "request_denied"})
		return
	}
	if req.Status != "available" {
		actor, err := s.ownerUserID(r.Context(), ident, true)
		if err != nil {
			s.internalError(w, r, err)
			return
		}
		if err := s.approveFlow(r.Context(), req, &actor); err != nil {
			s.internalError(w, r, err)
			return
		}
	}
	fresh, err := s.DB.GetRequest(r.Context(), req.ID)
	if err != nil {
		s.internalError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, s.requestOut(r.Context(), fresh))
}

func (s *Server) handleDenyRequest(w http.ResponseWriter, r *http.Request) {
	req, ident, ok := s.loadRequestForCaller(w, r)
	if !ok {
		return
	}
	actor, err := s.ownerUserID(r.Context(), ident, true)
	if err != nil {
		s.internalError(w, r, err)
		return
	}
	now := store.Now()
	req.Status = "denied"
	req.DecidedBy = &actor
	req.DecidedAt = &now
	if err := s.DB.UpdateRequest(r.Context(), req); err != nil {
		s.internalError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, s.requestOut(r.Context(), req))
}

func (s *Server) handlePatchRequest(w http.ResponseWriter, r *http.Request) {
	req, ident, ok := s.loadRequestForCaller(w, r)
	if !ok {
		return
	}
	var body struct {
		Status string `json:"status"`
	}
	if err := decodeJSON(r, &body); err != nil {
		s.badBody(w, r, err)
		return
	}
	status := strings.TrimSpace(body.Status)
	if !store.ValidRequestStatus(status) {
		writeError(w, r, http.StatusUnprocessableEntity, "validation_failed", "invalid status",
			map[string]any{"field": "status", "allowed": []string{"pending", "approved", "searching", "available", "failed", "denied"}})
		return
	}
	switch status {
	case "approved":
		actor, err := s.ownerUserID(r.Context(), ident, true)
		if err != nil {
			s.internalError(w, r, err)
			return
		}
		if err := s.approveFlow(r.Context(), req, &actor); err != nil {
			s.internalError(w, r, err)
			return
		}
	case "denied":
		actor, err := s.ownerUserID(r.Context(), ident, true)
		if err != nil {
			s.internalError(w, r, err)
			return
		}
		now := store.Now()
		req.Status = "denied"
		req.DecidedBy = &actor
		req.DecidedAt = &now
		if err := s.DB.UpdateRequest(r.Context(), req); err != nil {
			s.internalError(w, r, err)
			return
		}
	default:
		if err := s.DB.SetRequestStatus(r.Context(), req.ID, status); err != nil {
			s.internalError(w, r, err)
			return
		}
	}
	fresh, err := s.DB.GetRequest(r.Context(), req.ID)
	if err != nil {
		s.internalError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, s.requestOut(r.Context(), fresh))
}
