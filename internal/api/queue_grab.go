package api

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"strings"

	"github.com/Cameron356/librarry/internal/downloadclients"
	"github.com/Cameron356/librarry/internal/grab"
	"github.com/Cameron356/librarry/internal/store"
)

func (s *Server) grabEnv() *grab.Env {
	e := &grab.Env{
		DB:  s.DB,
		Cfg: s.Cfg,
		Box: s.Box,
		Log: s.Log,
		Now: s.now,
	}
	if s.Jobs != nil {
		e.EnqueueQueueSync = func(ctx context.Context) {
			_, _, _ = s.Jobs.Enqueue(ctx, store.JobInput{Name: "QueueSync", TriggerSrc: "scheduler"})
		}
	}
	return e
}

func queryBoolDefault(r *http.Request, name string, def bool) (bool, error) {
	v, err := parseBoolQuery(r, name)
	if err != nil {
		return false, err
	}
	if v == nil {
		return def, nil
	}
	return *v, nil
}

func mustJSONBytes(v any) []byte {
	b, _ := json.Marshal(v)
	return b
}

func pathUnder(path, dir string) bool {
	if strings.TrimSpace(path) == "" || strings.TrimSpace(dir) == "" {
		return false
	}
	d := strings.TrimRight(dir, "/")
	return path == d || strings.HasPrefix(path, d+"/")
}

func (s *Server) handleSearchGrab(w http.ResponseWriter, r *http.Request) {
	var body struct {
		IndexerID int64  `json:"indexer_id"`
		GUID      string `json:"guid"`
		Title     string `json:"title"`
		Author    string `json:"author"`
		Format    string `json:"format"`
		InfoHash  string `json:"info_hash"`
		MagnetURL string `json:"magnet_url"`
		SizeBytes int64  `json:"size_bytes"`
		Protocol  string `json:"protocol"`
		Series    string `json:"series"`
		Num       string `json:"num"`
		SeriesID  *int64 `json:"series_id"`
		BookID    *int64 `json:"book_id"`
		Query     string `json:"query"`
		Force     bool   `json:"force"`
	}
	if err := decodeJSON(r, &body); err != nil {
		s.badBody(w, r, err)
		return
	}
	if body.IndexerID <= 0 {
		writeError(w, r, http.StatusUnprocessableEntity, "validation_failed", "indexer_id is required",
			map[string]any{"field": "indexer_id"})
		return
	}
	if strings.TrimSpace(body.GUID) == "" {
		writeError(w, r, http.StatusUnprocessableEntity, "validation_failed", "guid is required",
			map[string]any{"field": "guid"})
		return
	}
	row, err := s.DB.GetIndexer(r.Context(), body.IndexerID)
	if err != nil {
		if isNotExist(err) {
			writeError(w, r, http.StatusNotFound, "not_found", "indexer not found", nil)
			return
		}
		s.internalError(w, r, err)
		return
	}
	if !row.Enabled {
		writeError(w, r, http.StatusUnprocessableEntity, "validation_failed", "indexer is disabled",
			map[string]any{"field": "indexer_id"})
		return
	}
	allowed := grab.DefaultProtocol(row)
	protocol := strings.ToLower(strings.TrimSpace(body.Protocol))
	if protocol != "" {
		switch protocol {
		case "http", "nzb", "torrent":
		default:
			writeError(w, r, http.StatusUnprocessableEntity, "validation_failed", "invalid protocol",
				map[string]any{"field": "protocol"})
			return
		}
		if allowed != "" && protocol != allowed {
			writeError(w, r, http.StatusUnprocessableEntity, "validation_failed",
				"protocol does not match indexer kind", map[string]any{"field": "protocol"})
			return
		}
	} else {
		protocol = allowed
	}
	qi, dedup, gerr := s.grabEnv().Grab(r.Context(), grab.GrabRequest{
		IndexerID: row.ID,
		GUID:      body.GUID,
		Title:     body.Title,
		Author:    body.Author,
		Format:    body.Format,
		Protocol:  protocol,
		InfoHash:  body.InfoHash,
		MagnetURL: body.MagnetURL,
		Series:    body.Series,
		Num:       body.Num,
		Query:     body.Query,
		SizeBytes: body.SizeBytes,
		SeriesID:  body.SeriesID,
		BookID:    body.BookID,
		Force:     body.Force,
		Origin:    "api",
	})
	if gerr != nil {
		switch {
		case errors.Is(gerr, grab.ErrIndexer):
			writeError(w, r, http.StatusNotFound, "not_found", "indexer not found", nil)
		case errors.Is(gerr, grab.ErrBlocklisted):
			writeError(w, r, http.StatusConflict, "conflict", "release is blocklisted",
				map[string]any{"code": "blocklisted"})
		case errors.Is(gerr, grab.ErrOwned):
			writeError(w, r, http.StatusConflict, "conflict", "release is already owned",
				map[string]any{"code": "owned"})
		default:
			writeError(w, r, http.StatusUnprocessableEntity, "validation_failed", gerr.Error(), nil)
		}
		return
	}
	resp := s.queueItemJSON(r, qi, false)
	if dedup {
		resp["deduplicated"] = true
		writeJSON(w, http.StatusOK, resp)
		return
	}
	w.Header().Set("Location", "/api/v1/queue/"+itoa(qi.ID))
	writeJSON(w, http.StatusAccepted, resp)
}

func (s *Server) handleRetryQueue(w http.ResponseWriter, r *http.Request) {
	id, ok := parsePathID(r, "id")
	if !ok {
		writeError(w, r, http.StatusBadRequest, "bad_request", "invalid queue id", nil)
		return
	}
	q, err := s.DB.GetQueueItem(r.Context(), id)
	if err != nil {
		if isNotExist(err) {
			writeError(w, r, http.StatusNotFound, "not_found", "queue item not found", nil)
			return
		}
		s.internalError(w, r, err)
		return
	}
	if q.Status != "failed" && q.Status != "paused" {
		writeError(w, r, http.StatusConflict, "conflict", "queue item is not failed or paused",
			map[string]any{"code": "not_failed"})
		return
	}
	q.Status = "queued"
	q.Attempts = 0
	q.Reason = ""
	q.RetryAfter = nil
	if err := s.DB.UpdateQueueItem(r.Context(), q); err != nil {
		s.internalError(w, r, err)
		return
	}
	writeJSON(w, http.StatusAccepted, s.queueItemJSON(r, q, false))
}

func (s *Server) handlePostQueueSync(w http.ResponseWriter, r *http.Request) {
	if s.Jobs == nil {
		writeError(w, r, http.StatusServiceUnavailable, "internal", "job manager unavailable", nil)
		return
	}
	j, dedup, err := s.Jobs.Enqueue(r.Context(), store.JobInput{
		Name: "QueueSync", Args: "{}", TriggerSrc: "api",
		MaxAttempts: store.DefaultMaxAttempts("QueueSync"),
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

// handleDeleteQueue removes a queue row, optionally removing the download from
// its client first (500 and unchanged on client error) and optionally
// blocklisting the release.
func (s *Server) handleDeleteQueue(w http.ResponseWriter, r *http.Request) {
	id, ok := parsePathID(r, "id")
	if !ok {
		writeError(w, r, http.StatusBadRequest, "bad_request", "invalid queue id", nil)
		return
	}
	q, err := s.DB.GetQueueItem(r.Context(), id)
	if err != nil {
		if isNotExist(err) {
			writeError(w, r, http.StatusNotFound, "not_found", "queue item not found", nil)
			return
		}
		s.internalError(w, r, err)
		return
	}
	if q.Status == "cancelled" {
		writeNoContent(w)
		return
	}
	removeFromClient, qerr := queryBoolDefault(r, "remove_from_client", false)
	if qerr != nil {
		writeError(w, r, http.StatusBadRequest, "bad_request", qerr.Error(), nil)
		return
	}
	deleteFiles, qerr := queryBoolDefault(r, "delete_files", true)
	if qerr != nil {
		writeError(w, r, http.StatusBadRequest, "bad_request", qerr.Error(), nil)
		return
	}
	blocklist, qerr := queryBoolDefault(r, "blocklist", false)
	if qerr != nil {
		writeError(w, r, http.StatusBadRequest, "bad_request", qerr.Error(), nil)
		return
	}

	if removeFromClient && q.DownloadClientID != nil && q.DownloadID != "" {
		dc, derr := s.DB.GetDownloadClient(r.Context(), *q.DownloadClientID)
		clientName := ""
		if derr == nil && dc != nil {
			clientName = dc.Name
		}
		if derr != nil {
			writeError(w, r, http.StatusInternalServerError, "internal", "failed to build download client",
				map[string]any{"client": clientName, "id": q.DownloadID})
			return
		}
		client, berr := downloadclients.Build(r.Context(), dc, s.Box)
		if berr != nil {
			writeError(w, r, http.StatusInternalServerError, "internal", "failed to build download client",
				map[string]any{"client": clientName, "id": q.DownloadID})
			return
		}
		if rerr := client.Remove(r.Context(), q.DownloadID, deleteFiles); rerr != nil {
			details := map[string]any{"client": clientName, "id": q.DownloadID}
			writeError(w, r, http.StatusInternalServerError, "internal", "failed to remove from download client", details)
			return
		}
	}
	if deleteFiles && q.File != "" {
		workDir := ""
		if s.Cfg != nil {
			workDir = s.Cfg.Work
		}
		if pathUnder(q.File, workDir) {
			_ = os.Remove(q.File)
		}
	}
	q.Status = "cancelled"
	if err := s.DB.UpdateQueueItem(r.Context(), q); err != nil {
		s.internalError(w, r, err)
		return
	}
	dataRaw := map[string]any{
		"queue_id":           q.ID,
		"remove_from_client": removeFromClient,
		"delete_files":       deleteFiles,
		"blocklist":          blocklist,
		"reason":             "manual",
	}
	h := &store.History{
		BookID: q.BookID, SeriesID: q.SeriesID, Series: q.Series, Title: q.Title, Num: q.Num,
		EventType: "deleted", Source: q.Source,
		DownloadID: firstNonEmpty(q.DownloadID, q.CandidateMD5),
		Data:       string(mustJSONBytes(dataRaw)),
	}
	_ = s.DB.CreateHistory(r.Context(), h)
	if blocklist {
		hash := strings.ToLower(firstNonEmpty(q.CandidateMD5, q.DownloadID))
		if err := s.DB.BlocklistAdd(r.Context(), q.BookID, q.SeriesID, q.Title, hash,
			q.Source, "manual", "manual blocklist"); err != nil {
			s.internalError(w, r, err)
			return
		}
	}
	writeNoContent(w)
}
