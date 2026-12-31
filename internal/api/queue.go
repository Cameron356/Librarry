package api

import (
	"encoding/json"
	"net/http"
	"strings"

	"github.com/Cameron356/librarry/internal/store"
)

func (s *Server) queueItemJSON(r *http.Request, q *store.QueueItem, detail bool) map[string]any {
	out := map[string]any{
		"id":            q.ID,
		"book_id":       q.BookID,
		"series":        q.Series,
		"num":           q.Num,
		"title":         q.Title,
		"author":        q.Author,
		"status":        q.Status,
		"stage":         q.Stage,
		"verified":      q.Verified,
		"progress":      q.Progress,
		"size":          q.Size,
		"size_left":     q.SizeLeft,
		"source":        q.Source,
		"download_id":   q.DownloadID,
		"candidate_md5": q.CandidateMD5,
		"attempts":      q.Attempts,
		"reason":        q.Reason,
		"retry_after":   q.RetryAfter,
		"added_at":      q.AddedAt,
		"updated_at":    q.UpdatedAt,
	}
	if q.BookID != nil {
		if b, err := s.DB.GetBook(r.Context(), *q.BookID); err == nil && b != nil {
			out["book"] = map[string]any{
				"id": b.ID, "series": b.Series, "series_index": b.SeriesIndex,
				"title": b.Title, "author": b.Author,
			}
		}
	}
	clientName := ""
	if q.DownloadClientID != nil {
		if dc, err := s.DB.GetDownloadClient(r.Context(), *q.DownloadClientID); err == nil && dc != nil {
			clientName = dc.Name
		}
	}
	out["download_client"] = clientName
	if detail {
		out["candidates"] = jsonValueOr(q.Candidates, "[]")
		out["pick"] = jsonValueOr(q.Pick, "{}")
		out["queries"] = jsonValueOr(q.Queries, "[]")
		out["metadata_enrichment"] = jsonValueOr(q.MetadataEnrichment, "{}")
		out["library_path"] = q.LibraryPath
		out["local_path"] = q.LocalPath
		out["file"] = q.File
		out["ext"] = q.Ext
		out["query"] = q.Query
		out["failed_stage"] = q.FailedStage
		out["pages"] = q.Pages
		out["mediaerrors"] = q.MediaErrors
	}
	return out
}

var activeQueueStatuses = []string{"pending", "queued", "searching", "downloading", "importing"}

func (s *Server) handleListQueue(w http.ResponseWriter, r *http.Request) {
	page, pageSize, offset, err := parsePage(r)
	if err != nil {
		writeError(w, r, http.StatusBadRequest, "bad_request", err.Error(), nil)
		return
	}
	q := r.URL.Query()
	status := q.Get("status")
	if status == "" {
		status = "active"
	}
	var statuses []string
	switch status {
	case "active":
		statuses = activeQueueStatuses
	case "all":
		statuses = nil
	default:
		if !validQueueStatus(status) {
			writeError(w, r, http.StatusBadRequest, "bad_request", "invalid status filter", nil)
			return
		}
		statuses = []string{status}
	}
	seriesID, err := parseInt64Query(r, "series_id")
	if err != nil {
		writeError(w, r, http.StatusBadRequest, "bad_request", err.Error(), nil)
		return
	}
	items, total, err := s.DB.ListQueue(r.Context(), store.QueueFilter{
		Statuses: statuses, SeriesID: seriesID, Limit: pageSize, Offset: offset,
	})
	if err != nil {
		s.internalError(w, r, err)
		return
	}
	out := make([]map[string]any, 0, len(items))
	for i := range items {
		out = append(out, s.queueItemJSON(r, &items[i], false))
	}
	writeCollection(w, page, pageSize, total, out)
}

func validQueueStatus(st string) bool {
	switch st {
	case "pending", "queued", "searching", "downloading", "importing", "completed",
		"failed", "missing", "nopick", "cancelled", "paused":
		return true
	}
	return false
}

func (s *Server) handleGetQueue(w http.ResponseWriter, r *http.Request) {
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
	writeJSON(w, http.StatusOK, s.queueItemJSON(r, q, true))
}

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
	q.Status = "cancelled"
	if err := s.DB.UpdateQueueItem(r.Context(), q); err != nil {
		s.internalError(w, r, err)
		return
	}
	if r.URL.Query().Get("blocklist") == "true" && q.CandidateMD5 != "" {
		if err := s.DB.BlocklistAdd(r.Context(), q.BookID, q.SeriesID, q.Title, q.CandidateMD5,
			q.Source, "manual", "manual blocklist"); err != nil {
			s.internalError(w, r, err)
			return
		}
	}
	writeNoContent(w)
}

// ---- history ----

var validHistoryTypes = map[string]bool{
	"grabbed": true, "download_failed": true, "imported": true, "import_failed": true,
	"verify_failed": true, "deleted": true, "renamed": true, "blocked": true, "search": true,
}

func (s *Server) handleListHistory(w http.ResponseWriter, r *http.Request) {
	page, pageSize, offset, err := parsePage(r)
	if err != nil {
		writeError(w, r, http.StatusBadRequest, "bad_request", err.Error(), nil)
		return
	}
	q := r.URL.Query()
	et := q.Get("event_type")
	if et != "" && !validHistoryTypes[et] {
		writeError(w, r, http.StatusBadRequest, "bad_request", "invalid event_type", nil)
		return
	}
	bookID, err := parseInt64Query(r, "book_id")
	if err != nil {
		writeError(w, r, http.StatusBadRequest, "bad_request", err.Error(), nil)
		return
	}
	seriesID, err := parseInt64Query(r, "series_id")
	if err != nil {
		writeError(w, r, http.StatusBadRequest, "bad_request", err.Error(), nil)
		return
	}
	since := q.Get("since")
	if since != "" {
		if _, perr := parseRFC3339(since); perr != nil {
			writeError(w, r, http.StatusBadRequest, "bad_request", "since must be RFC3339", nil)
			return
		}
	}
	items, total, err := s.DB.ListHistory(r.Context(), store.HistoryFilter{
		EventType: et, BookID: bookID, SeriesID: seriesID, Since: since, Limit: pageSize, Offset: offset,
	})
	if err != nil {
		s.internalError(w, r, err)
		return
	}
	out := make([]map[string]any, 0, len(items))
	for i := range items {
		out = append(out, s.historyJSON(&items[i]))
	}
	writeCollection(w, page, pageSize, total, out)
}

func (s *Server) handleGetHistory(w http.ResponseWriter, r *http.Request) {
	id, ok := parsePathID(r, "id")
	if !ok {
		writeError(w, r, http.StatusBadRequest, "bad_request", "invalid history id", nil)
		return
	}
	h, err := s.DB.GetHistory(r.Context(), id)
	if err != nil {
		if isNotExist(err) {
			writeError(w, r, http.StatusNotFound, "not_found", "history not found", nil)
			return
		}
		s.internalError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, s.historyJSON(h))
}

func (s *Server) handleDeleteHistory(w http.ResponseWriter, r *http.Request) {
	id, ok := parsePathID(r, "id")
	if !ok {
		writeError(w, r, http.StatusBadRequest, "bad_request", "invalid history id", nil)
		return
	}
	if err := s.DB.DeleteHistory(r.Context(), id); err != nil {
		if isNotExist(err) {
			writeError(w, r, http.StatusNotFound, "not_found", "history not found", nil)
			return
		}
		s.internalError(w, r, err)
		return
	}
	writeNoContent(w)
}

// ---- wanted ----

func (s *Server) resolveSeriesFilter(r *http.Request) (seriesID *int64, seriesNorm string, err error) {
	raw := strings.TrimSpace(r.URL.Query().Get("series"))
	if raw == "" {
		return nil, "", nil
	}
	// Numeric -> id
	if isAllDigits(raw) {
		if id, e := parsePositiveInt(raw); e == nil {
			return &id, "", nil
		}
	}
	return nil, store.NormName(raw), nil
}

func (s *Server) handleWantedMissing(w http.ResponseWriter, r *http.Request) {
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
	seriesMonitored := true
	if mon != nil {
		seriesMonitored = *mon
	}
	seriesID, seriesNorm, err := s.resolveSeriesFilter(r)
	if err != nil {
		writeError(w, r, http.StatusBadRequest, "bad_request", err.Error(), nil)
		return
	}
	where := []string{
		"b.monitored = 1",
		"b.status <> 'unmonitored'",
		"NOT EXISTS (SELECT 1 FROM files f WHERE f.book_id = b.id AND f.verified = 1)",
	}
	args := []any{}
	if seriesMonitored {
		where = append(where, "(b.series_id IS NULL OR s.monitored = 1)")
	}
	if seriesID != nil {
		where = append(where, "b.series_id = ?")
		args = append(args, *seriesID)
	}
	if seriesNorm != "" {
		where = append(where, "s.name_norm = ?")
		args = append(args, seriesNorm)
	}
	whereSQL := strings.Join(where, " AND ")
	base := ` FROM books b LEFT JOIN series s ON s.id = b.series_id
		LEFT JOIN queue q ON q.id = (SELECT q2.id FROM queue q2 WHERE q2.book_id = b.id ORDER BY q2.updated_at DESC, q2.id DESC LIMIT 1)
		WHERE ` + whereSQL
	var total int64
	if err := s.DB.QueryRowContext(r.Context(), "SELECT COUNT(*)"+base, args...).Scan(&total); err != nil {
		s.internalError(w, r, err)
		return
	}
	rows, err := s.DB.QueryContext(r.Context(),
		`SELECT b.id, b.series_id, COALESCE(s.name,''), b.series_index, b.title, b.author, b.status,
		 COALESCE(q.reason,''), b.added_at`+base+
			` ORDER BY COALESCE(s.name,''), b.series_index IS NULL, b.series_index, b.title COLLATE NOCASE LIMIT ? OFFSET ?`,
		append(args, pageSize, offset)...)
	if err != nil {
		s.internalError(w, r, err)
		return
	}
	defer rows.Close()
	items := []map[string]any{}
	for rows.Next() {
		var id int64
		var sid *int64
		var series, title, author, status, reason, addedAt string
		var idx *float64
		if err := rows.Scan(&id, &sid, &series, &idx, &title, &author, &status, &reason, &addedAt); err != nil {
			s.internalError(w, r, err)
			return
		}
		items = append(items, map[string]any{
			"book_id": id, "series_id": sid, "series": series, "series_index": idx,
			"title": title, "author": author, "status": status, "reason": reason, "added_at": addedAt,
		})
	}
	if err := rows.Err(); err != nil {
		s.internalError(w, r, err)
		return
	}
	writeCollection(w, page, pageSize, total, items)
}

func (s *Server) handleWantedCutoff(w http.ResponseWriter, r *http.Request) {
	page, pageSize, offset, err := parsePage(r)
	if err != nil {
		writeError(w, r, http.StatusBadRequest, "bad_request", err.Error(), nil)
		return
	}
	seriesID, seriesNorm, err := s.resolveSeriesFilter(r)
	if err != nil {
		writeError(w, r, http.StatusBadRequest, "bad_request", err.Error(), nil)
		return
	}
	preferred := "epub"
	if raw, err := s.DB.GetSetting(r.Context(), "import.preferred_format"); err == nil {
		var v string
		if json.Unmarshal([]byte(raw), &v) == nil && v != "" {
			preferred = v
		}
	}
	minPages := 1
	if raw, err := s.DB.GetSetting(r.Context(), "import.min_pages"); err == nil {
		var v float64
		if json.Unmarshal([]byte(raw), &v) == nil {
			minPages = int(v)
		}
	}
	where := []string{"f.verified = 1"}
	args := []any{}
	if seriesID != nil {
		where = append(where, "b.series_id = ?")
		args = append(args, *seriesID)
	}
	if seriesNorm != "" {
		where = append(where, "s.name_norm = ?")
		args = append(args, seriesNorm)
	}
	rows, err := s.DB.QueryContext(r.Context(),
		`SELECT b.id, COALESCE(s.name,''), b.series_index, b.title, f.format, f.page_count,
		 COALESCE(q.mediaerrors, 0)
		 FROM books b
		 JOIN files f ON f.book_id = b.id AND f.verified = 1
		   AND f.id = (SELECT MIN(f2.id) FROM files f2 WHERE f2.book_id = b.id AND f2.verified = 1)
		 LEFT JOIN series s ON s.id = b.series_id
		 LEFT JOIN queue q ON q.id = (SELECT q2.id FROM queue q2 WHERE q2.book_id = b.id ORDER BY q2.updated_at DESC, q2.id DESC LIMIT 1)
		 WHERE `+strings.Join(where, " AND ")+`
		 ORDER BY COALESCE(s.name,''), b.series_index IS NULL, b.series_index, b.title COLLATE NOCASE`, args...)
	if err != nil {
		s.internalError(w, r, err)
		return
	}
	defer rows.Close()
	all := []map[string]any{}
	for rows.Next() {
		var id, mediaerrors int64
		var series, title, format string
		var idx *float64
		var pages *int64
		if err := rows.Scan(&id, &series, &idx, &title, &format, &pages, &mediaerrors); err != nil {
			s.internalError(w, r, err)
			return
		}
		reason := ""
		if !strings.EqualFold(format, preferred) {
			reason = "non-epub"
		} else if pages == nil || int(*pages) < minPages {
			reason = "low_pages"
		} else if mediaerrors > 0 {
			reason = "media_errors"
		}
		if reason == "" {
			continue
		}
		all = append(all, map[string]any{
			"book_id": id, "series": series, "series_index": idx, "title": title,
			"current": map[string]any{"format": format, "pages": pages, "mediaerrors": mediaerrors},
			"reason":  reason,
		})
	}
	if err := rows.Err(); err != nil {
		s.internalError(w, r, err)
		return
	}
	total := int64(len(all))
	start := offset
	if start > len(all) {
		start = len(all)
	}
	end := start + pageSize
	if end > len(all) {
		end = len(all)
	}
	writeCollection(w, page, pageSize, total, all[start:end])
}
