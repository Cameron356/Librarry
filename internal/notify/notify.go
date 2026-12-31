// Package notify delivers Librarry notifications (grab/import/failure/health)
// to the configured generic webhook channel and records an event log row for
// every delivery attempt. It is intentionally minimal and never blocks jobs.
package notify

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"github.com/Cameron356/librarry/internal/store"
)

// Event names used by the notification settings flags and event log.
const (
	EventGrab    = "grab"
	EventImport  = "import"
	EventFailure = "failure"
	EventHealth  = "health"
)

// Payload is the JSON body POSTed to webhook channels.
type Payload struct {
	Event     string         `json:"event"`
	Title     string         `json:"title"`
	Message   string         `json:"message"`
	Data      map[string]any `json:"data"`
	Timestamp string         `json:"timestamp"`
}

// Dispatcher sends notifications and logs them.
type Dispatcher struct {
	DB     *store.DB
	HTTP   *http.Client
	Now     func() time.Time
	Log     *slog.Logger
	Version string
}

// New returns a dispatcher with a bounded HTTP client.
func New(db *store.DB, hc *http.Client) *Dispatcher {
	if hc == nil {
		hc = &http.Client{Timeout: 10 * time.Second}
	}
	return &Dispatcher{DB: db, HTTP: hc}
}

func (d *Dispatcher) now() time.Time {
	if d.Now != nil {
		return d.Now().UTC()
	}
	return time.Now().UTC()
}

// EventFlagSetting maps an event name to its settings key.
func EventFlagSetting(event string) string {
	switch event {
	case EventGrab:
		return "notifications.on_grab"
	case EventImport:
		return "notifications.on_import"
	case EventFailure:
		return "notifications.on_failure"
	case EventHealth:
		return "notifications.on_health"
	}
	return ""
}

func eventFlagForRow(n *store.Notification, event string) bool {
	switch event {
	case EventGrab:
		return n.OnGrab
	case EventImport:
		return n.OnImport
	case EventFailure:
		return n.OnFailure
	case EventHealth:
		return n.OnHealth
	}
	return false
}

type target struct {
	name   string
	url    string
	rowID  int64
	hasRow bool
}

// Dispatch sends one event to every configured channel. Delivery errors are
// recorded in the event log and returned (best effort); callers may log them.
func (d *Dispatcher) Dispatch(ctx context.Context, event, title, message string, data map[string]any) error {
	if d == nil || d.DB == nil {
		return nil
	}
	if event == "" {
		event = "info"
	}
	if !d.DB.SettingBool(ctx, "notifications.enabled", true) {
		return nil
	}
	if key := EventFlagSetting(event); key != "" && !d.DB.SettingBool(ctx, key, true) {
		return nil
	}
	if data == nil {
		data = map[string]any{}
	}
	ts := d.now().Format(store.TimeFormat)
	payload := Payload{Event: event, Title: title, Message: message, Data: data, Timestamp: ts}
	body, err := json.Marshal(payload)
	if err != nil {
		return err
	}
	dataJSON, err := json.Marshal(data)
	if err != nil {
		dataJSON = []byte("{}")
	}

	targets := []target{}
	seenURL := map[string]bool{}
	if u := strings.TrimSpace(d.DB.SettingString(ctx, "notifications.webhook_url", "")); u != "" {
		targets = append(targets, target{name: "webhook", url: u})
		seenURL[u] = true
	}
	rows, _ := d.DB.ListNotifications(ctx)
	for i := range rows {
		n := &rows[i]
		if !n.Enabled || n.Kind != "webhook" || !eventFlagForRow(n, event) {
			continue
		}
		var settings map[string]any
		if err := json.Unmarshal([]byte(n.Settings), &settings); err != nil {
			continue
		}
		u, _ := settings["url"].(string)
		u = strings.TrimSpace(u)
		if u == "" || seenURL[u] {
			continue
		}
		seenURL[u] = true
		name := n.Name
		if name == "" {
			name = fmt.Sprintf("webhook-%d", n.ID)
		}
		targets = append(targets, target{name: name, url: u, rowID: n.ID, hasRow: true})
	}

	if len(targets) == 0 {
		_ = d.DB.CreateNotificationEvent(ctx, &store.NotificationEvent{
			Event: event, Title: title, Message: message, Data: string(dataJSON),
			Status: "skipped", Channel: "none",
		})
		return nil
	}

	var firstErr error
	for _, tg := range targets {
		status, msg, err := d.post(ctx, tg.url, event, body)
		if err != nil && firstErr == nil {
			firstErr = err
		}
		if tg.hasRow {
			_ = d.DB.MarkNotificationResult(ctx, tg.rowID, status, msg)
		}
		evStatus := "sent"
		if status != "ok" {
			evStatus = "failed"
		}
		_ = d.DB.CreateNotificationEvent(ctx, &store.NotificationEvent{
			Event: event, Title: title, Message: message, Data: string(dataJSON),
			Status: evStatus, Channel: tg.name,
		})
		if d.Log != nil {
			d.Log.Info("notification", "event", event, "channel", tg.name, "status", evStatus)
		}
	}
	return firstErr
}

func (d *Dispatcher) post(ctx context.Context, url, event string, body []byte) (status, message string, err error) {
	cctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(cctx, http.MethodPost, url, bytes.NewReader(body))
	if err != nil {
		return "failed", "invalid webhook url", err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("User-Agent", "librarry-notify")
	req.Header.Set("X-Librarry-Event", event)
	hc := d.HTTP
	if hc == nil {
		hc = &http.Client{Timeout: 10 * time.Second}
	}
	resp, err := hc.Do(req)
	if err != nil {
		// Never echo the URL (webhook paths often embed secret tokens).
		return "failed", "request failed: " + truncate(err.Error(), 180), err
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 8<<10))
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return "failed", fmt.Sprintf("HTTP %d", resp.StatusCode), fmt.Errorf("webhook HTTP %d", resp.StatusCode)
	}
	return "ok", fmt.Sprintf("HTTP %d", resp.StatusCode), nil
}

func truncate(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n]
}
