package api

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"

	"github.com/go-chi/chi/v5"

	"github.com/Cameron356/librarry/internal/store"
)

// apiError is the structured error envelope.
type apiError struct {
	Code      string `json:"code"`
	Message   string `json:"message"`
	Status    int    `json:"status"`
	Details   any    `json:"details,omitempty"`
	RequestID string `json:"request_id,omitempty"`
}

type errorEnvelope struct {
	Error apiError `json:"error"`
}

func requestIDFrom(r *http.Request) string {
	if v, ok := r.Context().Value(ctxRequestID).(string); ok {
		return v
	}
	return ""
}

// writeError writes the standard error envelope.
func writeError(w http.ResponseWriter, r *http.Request, status int, code, msg string, details any) {
	env := errorEnvelope{Error: apiError{
		Code: code, Message: msg, Status: status, Details: details, RequestID: requestIDFrom(r),
	}}
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(env)
}

func codeForStatus(status int) string {
	switch status {
	case 400:
		return "bad_request"
	case 401:
		return "unauthorized"
	case 403:
		return "forbidden"
	case 404:
		return "not_found"
	case 405:
		return "method_not_allowed"
	case 409:
		return "conflict"
	case 422:
		return "validation_failed"
	case 429:
		return "rate_limited"
	case 501:
		return "unsupported"
	default:
		return "internal"
	}
}

func (s *Server) internalError(w http.ResponseWriter, r *http.Request, err error) {
	s.logError("internal error", "err", err, "path", r.URL.Path, "request_id", requestIDFrom(r))
	writeError(w, r, http.StatusInternalServerError, "internal", "internal server error", nil)
}

func (s *Server) notFound(w http.ResponseWriter, r *http.Request) {
	writeError(w, r, http.StatusNotFound, "not_found", "route not found", nil)
}

func (s *Server) methodNotAllowed(w http.ResponseWriter, r *http.Request) {
	writeError(w, r, http.StatusMethodNotAllowed, "method_not_allowed", "method not allowed", nil)
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func writeNoContent(w http.ResponseWriter) {
	w.WriteHeader(http.StatusNoContent)
}

// decodeJSON decodes a JSON body rejecting unknown fields.
func decodeJSON(r *http.Request, dst any) error {
	if r.Body == nil {
		return errors.New("request body required")
	}
	defer r.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(r.Body, 8<<20))
	if err != nil {
		return err
	}
	if len(strings.TrimSpace(string(raw))) == 0 {
		return errors.New("request body required")
	}
	dec := json.NewDecoder(strings.NewReader(string(raw)))
	dec.DisallowUnknownFields()
	if err := dec.Decode(dst); err != nil {
		return err
	}
	// Reject trailing data.
	if dec.More() {
		return errors.New("unexpected trailing JSON")
	}
	return nil
}

// badBody maps a JSON decode error to 400 validation_failed.
func (s *Server) badBody(w http.ResponseWriter, r *http.Request, err error) {
	writeError(w, r, http.StatusBadRequest, "validation_failed", err.Error(), nil)
}

func parsePathID(r *http.Request, name string) (int64, bool) {
	raw := chi.URLParam(r, name)
	id, err := strconv.ParseInt(raw, 10, 64)
	if err != nil || id <= 0 {
		return 0, false
	}
	return id, true
}

// parsePage parses page/page_size query params.
func parsePage(r *http.Request) (page, pageSize, offset int, err error) {
	page, pageSize = 1, 50
	q := r.URL.Query()
	if raw := q.Get("page"); raw != "" {
		v, e := strconv.Atoi(raw)
		if e != nil || v < 1 {
			return 0, 0, 0, fmt.Errorf("invalid page %q", raw)
		}
		page = v
	}
	if raw := q.Get("page_size"); raw != "" {
		v, e := strconv.Atoi(raw)
		if e != nil || v < 1 || v > 250 {
			return 0, 0, 0, fmt.Errorf("invalid page_size %q (want 1..250)", raw)
		}
		pageSize = v
	}
	offset = (page - 1) * pageSize
	return page, pageSize, offset, nil
}

func parseBoolQuery(r *http.Request, name string) (*bool, error) {
	raw := r.URL.Query().Get(name)
	if raw == "" {
		return nil, nil
	}
	switch raw {
	case "true", "1":
		v := true
		return &v, nil
	case "false", "0":
		v := false
		return &v, nil
	}
	return nil, fmt.Errorf("invalid %s %q (want true|false)", name, raw)
}

func parseInt64Query(r *http.Request, name string) (*int64, error) {
	raw := r.URL.Query().Get(name)
	if raw == "" {
		return nil, nil
	}
	v, err := strconv.ParseInt(raw, 10, 64)
	if err != nil {
		return nil, fmt.Errorf("invalid %s %q", name, raw)
	}
	return &v, nil
}

func writeCollection(w http.ResponseWriter, page, pageSize int, total int64, items any) {
	writeJSON(w, http.StatusOK, map[string]any{
		"page":      page,
		"page_size": pageSize,
		"total":     total,
		"items":     items,
	})
}

func isNotExist(err error) bool { return errors.Is(err, store.ErrNotExist) }

// maskSecret masks a secret as •••• + last 4 chars.
func maskSecret(s string) string {
	if s == "" {
		return ""
	}
	if len(s) <= 4 {
		return "••••"
	}
	return "••••" + s[len(s)-4:]
}

// maskAlways returns "••••" for empty values too (used where spec shows a mask).
func maskOrEmpty(s string) string {
	if s == "" {
		return ""
	}
	return maskSecret(s)
}

// maskAlways returns "••••" when a secret is set (config surface style).
func maskAlways(s string) string {
	if s == "" {
		return ""
	}
	return "••••"
}
