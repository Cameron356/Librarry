package api

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"

	"github.com/Cameron356/librarry/internal/auth"
	"github.com/Cameron356/librarry/internal/jobs"
	"github.com/Cameron356/librarry/internal/store"
)

var commandNames = []string{
	"RefreshSeries", "SearchMissing", "SearchSeries", "RSSSync", "ImportScan", "Backup", "HealthCheck", "QueueSync", "NewReleases",
	"LoanSync", "ReturnDueLoans", "HoldSync",
}

func (s *Server) jobJSON(j *store.Job, includeLog bool) map[string]any {
	out := map[string]any{
		"id":            j.ID,
		"name":          j.Name,
		"status":        j.Status,
		"series_id":     j.SeriesID,
		"book_id":       j.BookID,
		"args":          jsonValueOr(j.Args, "{}"),
		"priority":      j.Priority,
		"attempts":      j.Attempts,
		"max_attempts":  j.MaxAttempts,
		"scheduled_for": j.ScheduledFor,
		"started_at":    j.StartedAt,
		"finished_at":   j.FinishedAt,
		"duration_ms":   j.DurationMs,
		"trigger":       j.TriggerSrc,
		"message":       j.Message,
		"result":        jsonValueOr(j.Result, "{}"),
		"created_at":    j.CreatedAt,
		"updated_at":    j.UpdatedAt,
	}
	if includeLog {
		out["log"] = j.Log
	}
	return out
}

func schedulerJobs(ctx context.Context, s *Server) ([]jobs.JobSchedule, error) {
	return jobs.Schedules(ctx, s.DB, s.StartedAt, s.now())
}

func boolPtr(b bool) *bool { return &b }

func (s *Server) handlePostCommand(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Name     string         `json:"name"`
		SeriesID *int64         `json:"seriesId"`
		BookID   *int64         `json:"bookId"`
		Args     map[string]any `json:"args"`
	}
	if err := decodeJSON(r, &body); err != nil {
		s.badBody(w, r, err)
		return
	}
	id := auth.FromContext(r.Context())
	if id == nil {
		writeError(w, r, http.StatusUnauthorized, "unauthorized", "authentication required", nil)
		return
	}
	name := body.Name
	if name == "" {
		writeError(w, r, http.StatusUnprocessableEntity, "validation_failed", "name is required",
			map[string]any{"field": "name", "allowed": commandNames})
		return
	}
	canonical := name
	if name == "SearchSeries" {
		canonical = "SearchMissing"
	}
	if !store.ValidJobName(name) {
		writeError(w, r, http.StatusUnprocessableEntity, "validation_failed", "unknown command "+name,
			map[string]any{"field": "name", "allowed": commandNames})
		return
	}
	// Role rules.
	if id.Role != "admin" {
		switch name {
		case "RefreshSeries", "Backup", "HealthCheck", "NewReleases", "LoanSync", "ReturnDueLoans", "HoldSync":
			writeError(w, r, http.StatusForbidden, "forbidden", "admin role required for "+name, nil)
			return
		}
	}
	// Alert: job rows have a CHECK on name; SearchSeries is an alias of SearchMissing,
	// so always store the canonical name.
	if name == "SearchMissing" {
		canonical = "SearchMissing"
	}
	if name == "SearchSeries" {
		canonical = "SearchMissing"
	}
	if name == "SearchSeries" && body.SeriesID == nil {
		writeError(w, r, http.StatusUnprocessableEntity, "validation_failed", "SearchSeries requires seriesId",
			map[string]any{"field": "seriesId"})
		return
	}
	// Args whitelist.
	if body.Args == nil {
		body.Args = map[string]any{}
	}
	if err := validateCommandArgs(name, body.Args); err != nil {
		writeError(w, r, http.StatusUnprocessableEntity, "validation_failed", err.Error(), map[string]any{"field": "args"})
		return
	}
	if body.SeriesID != nil {
		if _, err := s.DB.GetSeries(r.Context(), *body.SeriesID); err != nil {
			if isNotExist(err) {
				writeError(w, r, http.StatusNotFound, "not_found", "series "+itoa(*body.SeriesID)+" not found", nil)
				return
			}
			s.internalError(w, r, err)
			return
		}
	}
	if body.BookID != nil {
		if _, err := s.DB.GetBook(r.Context(), *body.BookID); err != nil {
			if isNotExist(err) {
				writeError(w, r, http.StatusNotFound, "not_found", "book "+itoa(*body.BookID)+" not found", nil)
				return
			}
			s.internalError(w, r, err)
			return
		}
	}
	if s.Jobs == nil {
		writeError(w, r, http.StatusServiceUnavailable, "internal", "job manager unavailable", nil)
		return
	}
	argsJSON, _ := json.Marshal(body.Args)
	j, dedup, err := s.Jobs.Enqueue(r.Context(), store.JobInput{
		Name:        canonical,
		SeriesID:    body.SeriesID,
		BookID:      body.BookID,
		Args:        string(argsJSON),
		TriggerSrc:  "api",
		MaxAttempts: store.DefaultMaxAttempts(canonical),
	})
	if err != nil {
		s.internalError(w, r, err)
		return
	}
	resp := s.jobJSON(j, true)
	if dedup {
		resp["deduplicated"] = true
		writeJSON(w, http.StatusOK, resp)
		return
	}
	w.Header().Set("Location", "/api/v1/command/"+itoa(j.ID))
	writeJSON(w, http.StatusAccepted, resp)
}

func validateCommandArgs(name string, args map[string]any) error {
	allowed := map[string]string{}
	switch name {
	case "SearchMissing", "SearchSeries", "RSSSync", "NewReleases":
		allowed = map[string]string{"grab": "bool", "limit": "int", "query": "string"}
	case "RefreshSeries":
		allowed = map[string]string{"force": "bool"}
	case "ImportScan":
		allowed = map[string]string{"path": "string"}
	case "LoanSync", "HoldSync":
		allowed = map[string]string{"credentialId": "int", "dryRun": "bool"}
	case "ReturnDueLoans":
		allowed = map[string]string{"loanId": "int", "dryRun": "bool"}
	}
	for k, v := range args {
		typ, ok := allowed[k]
		if !ok {
			return errors.New("unknown arg " + k)
		}
		switch typ {
		case "bool":
			if _, ok := v.(bool); !ok {
				return errors.New("arg " + k + " must be a boolean")
			}
		case "int":
			f, ok := v.(float64)
			if !ok || f != float64(int64(f)) || f < 0 {
				return errors.New("arg " + k + " must be a non-negative integer")
			}
		case "string":
			if _, ok := v.(string); !ok {
				return errors.New("arg " + k + " must be a string")
			}
		}
	}
	return nil
}

func (s *Server) handleListCommands(w http.ResponseWriter, r *http.Request) {
	page, pageSize, offset, err := parsePage(r)
	if err != nil {
		writeError(w, r, http.StatusBadRequest, "bad_request", err.Error(), nil)
		return
	}
	q := r.URL.Query()
	name := q.Get("name")
	if name != "" && !store.ValidJobName(name) {
		writeError(w, r, http.StatusBadRequest, "bad_request", "invalid name filter", nil)
		return
	}
	status := q.Get("status")
	if status != "" {
		switch status {
		case "queued", "running", "succeeded", "failed", "cancelled":
		default:
			writeError(w, r, http.StatusBadRequest, "bad_request", "invalid status filter", nil)
			return
		}
	}
	items, total, err := s.DB.ListJobs(r.Context(), store.JobFilter{
		Name: name, Status: status, Limit: pageSize, Offset: offset,
	})
	if err != nil {
		s.internalError(w, r, err)
		return
	}
	out := make([]map[string]any, 0, len(items))
	for i := range items {
		out = append(out, s.jobJSON(&items[i], false))
	}
	writeCollection(w, page, pageSize, total, out)
}

func (s *Server) handleGetCommand(w http.ResponseWriter, r *http.Request) {
	id, ok := parsePathID(r, "id")
	if !ok {
		writeError(w, r, http.StatusBadRequest, "bad_request", "invalid job id", nil)
		return
	}
	j, err := s.DB.GetJob(r.Context(), id)
	if err != nil {
		if isNotExist(err) {
			writeError(w, r, http.StatusNotFound, "not_found", "job not found", nil)
			return
		}
		s.internalError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, s.jobJSON(j, true))
}

func (s *Server) handleDeleteCommand(w http.ResponseWriter, r *http.Request) {
	id, ok := parsePathID(r, "id")
	if !ok {
		writeError(w, r, http.StatusBadRequest, "bad_request", "invalid job id", nil)
		return
	}
	if s.Jobs == nil {
		writeError(w, r, http.StatusServiceUnavailable, "internal", "job manager unavailable", nil)
		return
	}
	j, err := s.Jobs.Cancel(r.Context(), id)
	if err != nil {
		if isNotExist(err) {
			writeError(w, r, http.StatusNotFound, "not_found", "job not found", nil)
			return
		}
		if errors.Is(err, jobs.ErrJobNotCancellable) {
			writeError(w, r, http.StatusConflict, "conflict", "job is already finished",
				map[string]any{"code": "job_not_active"})
			return
		}
		s.internalError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, s.jobJSON(j, true))
}

var _ = strings.TrimSpace
