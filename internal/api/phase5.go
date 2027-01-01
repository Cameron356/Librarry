package api

import (
	"encoding/json"
	"net/http"
	"net/url"
	"strconv"
	"strings"

	"github.com/Cameron356/librarry/internal/hardcover"
	"github.com/Cameron356/librarry/internal/store"
)

// ---- GET /series/{id}/releases ----

func (s *Server) seriesHardcoverClient() *hardcover.Client {
	c := hardcover.New(s.Cfg)
	if s.HTTPClient != nil && c != nil {
		c.HTTPClient = s.HTTPClient
	}
	return c
}

func (s *Server) handleSeriesReleases(w http.ResponseWriter, r *http.Request) {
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
	books, _, _ := s.DB.ListBooks(r.Context(), store.BookFilter{SeriesID: &id, Limit: 100000})
	ownedTitles := make([]string, 0, len(books))
	for _, b := range books {
		ownedTitles = append(ownedTitles, b.Title)
	}
	resp := map[string]any{
		"series_id":    ser.ID,
		"series":       ser.Name,
		"provider":     "none",
		"is_completed": ser.IsCompleted,
		"page":         1,
		"page_size":    50,
		"total":        0,
		"items":        []any{},
	}
	client := s.seriesHardcoverClient()
	if !client.Enabled() {
		resp["note"] = "hardcover not configured"
		writeJSON(w, http.StatusOK, resp)
		return
	}
	hid := int64(0)
	if ser.HardcoverID != nil && *ser.HardcoverID > 0 {
		hid = *ser.HardcoverID
	} else if hits, herr := client.SearchSeries(r.Context(), ser.Name); herr == nil {
		want := store.NormName(ser.Name)
		for i := range hits {
			if store.NormName(hits[i].Name) == want {
				hid = hits[i].ID
				break
			}
		}
	}
	if hid <= 0 {
		resp["note"] = "no hardcover series match"
		writeJSON(w, http.StatusOK, resp)
		return
	}
	fetched, ferr := client.GetSeries(r.Context(), hid)
	if ferr != nil {
		resp["note"] = "hardcover unavailable: " + ferr.Error()
		writeJSON(w, http.StatusOK, resp)
		return
	}
	diff := hardcover.DiffVolumes(fetched.Volumes, ownedTitles, ser.Name)
	bundleSet := map[string]bool{}
	for _, v := range diff.Bundles {
		bundleSet[hardcover.NormalizeTitle(v.Title)] = true
	}
	ownedSet := map[string]bool{}
	for _, v := range diff.Owned {
		ownedSet[hardcover.NormalizeTitle(v.Title)] = true
	}
	newSet := map[string]bool{}
	for _, v := range diff.New {
		newSet[hardcover.NormalizeTitle(v.Title)] = true
	}
	items := make([]map[string]any, 0, len(fetched.Volumes))
	for _, v := range fetched.Volumes {
		norm := hardcover.NormalizeTitle(v.Title)
		items = append(items, map[string]any{
			"position":   v.Position,
			"title":      v.Title,
			"title_norm": norm,
			"bundle":     bundleSet[norm] || hardcover.IsBundleTitle(v.Title, ser.Name),
			"owned":      ownedSet[norm],
			"new":        newSet[norm],
			"status":     releaseItemStatus(newSet[norm], bundleSet[norm] || hardcover.IsBundleTitle(v.Title, ser.Name), ownedSet[norm], fetched.IsCompleted),
		})
	}
	resp["provider"] = "hardcover"
	resp["hardcover_id"] = hid
	resp["is_completed"] = fetched.IsCompleted
	resp["books_count"] = fetched.BooksCount
	resp["items"] = items
	resp["total"] = len(items)
	writeJSON(w, http.StatusOK, resp)
}

func releaseItemStatus(isNew, bundle, owned, completed bool) string {
	switch {
	case bundle:
		return "bundle"
	case owned:
		return "owned"
	case completed:
		return "completed_series"
	case isNew:
		return "new"
	}
	return "unknown"
}

// ---- GET /calendar ----

func (s *Server) handleCalendar(w http.ResponseWriter, r *http.Request) {
	page, pageSize, offset, err := parsePage(r)
	if err != nil {
		writeError(w, r, http.StatusBadRequest, "bad_request", err.Error(), nil)
		return
	}
	q := r.URL.Query()
	f := store.CalendarFilter{Limit: pageSize, Offset: offset}
	if raw := strings.TrimSpace(q.Get("series")); raw != "" {
		if id, perr := strconv.ParseInt(raw, 10, 64); perr == nil && id > 0 {
			f.SeriesID = &id
		} else {
			f.Query = raw
		}
	}
	if qid := strings.TrimSpace(q.Get("series_id")); qid != "" {
		if id, perr := strconv.ParseInt(qid, 10, 64); perr == nil && id > 0 {
			f.SeriesID = &id
		}
	}
	items, total, err := s.DB.ListCalendar(r.Context(), f)
	if err != nil {
		s.internalError(w, r, err)
		return
	}
	out := make([]map[string]any, 0, len(items))
	for i := range items {
		m := structToMap(&items[i])
		m["kind"] = "new"
		out = append(out, m)
	}
	writeCollection(w, page, pageSize, total, out)
}

// ---- notifications ----

func (s *Server) handleListNotifications(w http.ResponseWriter, r *http.Request) {
	page, pageSize, offset, err := parsePage(r)
	if err != nil {
		writeError(w, r, http.StatusBadRequest, "bad_request", err.Error(), nil)
		return
	}
	event := strings.TrimSpace(r.URL.Query().Get("event"))
	rows, total, err := s.DB.ListNotificationEvents(r.Context(), store.NotificationEventFilter{
		Event: event, Limit: pageSize, Offset: offset,
	})
	if err != nil {
		s.internalError(w, r, err)
		return
	}
	out := make([]map[string]any, 0, len(rows))
	for i := range rows {
		out = append(out, notificationEventJSON(&rows[i]))
	}
	writeCollection(w, page, pageSize, total, out)
}

// notificationEventJSON maps a notification event without losing Data.
func notificationEventJSON(e *store.NotificationEvent) map[string]any {
	return map[string]any{
		"id":         e.ID,
		"event":      e.Event,
		"title":      e.Title,
		"message":    e.Message,
		"data":       jsonValueOr(e.Data, "{}"),
		"status":     e.Status,
		"channel":    e.Channel,
		"created_at": e.CreatedAt,
	}
}

func (s *Server) notificationSettingsPayload(r *http.Request) map[string]any {
	ctx := r.Context()
	url := s.DB.SettingString(ctx, "notifications.webhook_url", "")
	return map[string]any{
		"enabled":     s.DB.SettingBool(ctx, "notifications.enabled", true),
		"webhook_url": maskOrEmpty(url),
		"webhook_set": url != "",
		"on_grab":     s.DB.SettingBool(ctx, "notifications.on_grab", true),
		"on_import":   s.DB.SettingBool(ctx, "notifications.on_import", true),
		"on_failure":  s.DB.SettingBool(ctx, "notifications.on_failure", true),
		"on_health":   s.DB.SettingBool(ctx, "notifications.on_health", true),
	}
}

func (s *Server) handleGetNotificationSettings(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, s.notificationSettingsPayload(r))
}

func (s *Server) handlePutNotificationSettings(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Enabled    *bool   `json:"enabled"`
		WebhookURL *string `json:"webhook_url"`
		OnGrab     *bool   `json:"on_grab"`
		OnImport   *bool   `json:"on_import"`
		OnFailure  *bool   `json:"on_failure"`
		OnHealth   *bool   `json:"on_health"`
	}
	if err := decodeJSON(r, &body); err != nil {
		s.badBody(w, r, err)
		return
	}
	ctx := r.Context()
	updated := false
	setBool := func(key string, v *bool) error {
		if v == nil {
			return nil
		}
		updated = true
		raw, _ := json.Marshal(*v)
		return s.DB.SetSetting(ctx, key, string(raw))
	}
	if err := setBool("notifications.enabled", body.Enabled); err != nil {
		s.internalError(w, r, err)
		return
	}
	if err := setBool("notifications.on_grab", body.OnGrab); err != nil {
		s.internalError(w, r, err)
		return
	}
	if err := setBool("notifications.on_import", body.OnImport); err != nil {
		s.internalError(w, r, err)
		return
	}
	if err := setBool("notifications.on_failure", body.OnFailure); err != nil {
		s.internalError(w, r, err)
		return
	}
	if err := setBool("notifications.on_health", body.OnHealth); err != nil {
		s.internalError(w, r, err)
		return
	}
	if body.WebhookURL != nil {
		v := strings.TrimSpace(*body.WebhookURL)
		if v != "" && !strings.HasPrefix(v, "••••") {
			u, perr := url.Parse(v)
			if perr != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
				writeError(w, r, http.StatusUnprocessableEntity, "validation_failed",
					"webhook_url must be an http(s) URL", map[string]any{"field": "webhook_url"})
				return
			}
		}
		if !strings.HasPrefix(v, "••••") {
			updated = true
			raw, _ := json.Marshal(v)
			if err := s.DB.SetSetting(ctx, "notifications.webhook_url", string(raw)); err != nil {
				s.internalError(w, r, err)
				return
			}
		}
	}
	if !updated {
		writeError(w, r, http.StatusUnprocessableEntity, "validation_failed", "no settings provided", nil)
		return
	}
	writeJSON(w, http.StatusOK, s.notificationSettingsPayload(r))
}

// notificationEventList helper kept for callers that want per-row JSON.
var _ = notificationEventJSON
