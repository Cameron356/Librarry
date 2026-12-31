package notify

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"

	"github.com/Cameron356/librarry/internal/config"
	"github.com/Cameron356/librarry/internal/store"
)

func newNotifyEnv(t *testing.T) *store.DB {
	t.Helper()
	home := t.TempDir()
	cfg := &config.Settings{Home: home, DatabasePath: home + "/librarry.db"}
	config.SetActive(cfg)
	db, err := store.Open(context.Background(), cfg.DatabasePath)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	return db
}

func TestWebhookDispatchAndEventLog(t *testing.T) {
	db := newNotifyEnv(t)
	ctx := context.Background()
	var mu sync.Mutex
	var got []Payload
	var headers []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		var p Payload
		_ = json.Unmarshal(raw, &p)
		mu.Lock()
		got = append(got, p)
		headers = append(headers, r.Header.Get("X-Librarry-Event"))
		mu.Unlock()
		w.WriteHeader(http.StatusOK)
	}))
	t.Cleanup(srv.Close)
	if err := db.SetSetting(ctx, "notifications.webhook_url", `"`+srv.URL+`"`); err != nil {
		t.Fatal(err)
	}
	d := New(db, srv.Client())
	if err := d.Dispatch(ctx, EventGrab, "Levon Cade #11", "grabbed Scourge", map[string]any{"series": "Levon Cade", "num": "11"}); err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(got) != 1 {
		t.Fatalf("webhook calls=%d want 1", len(got))
	}
	if got[0].Event != EventGrab || got[0].Title != "Levon Cade #11" || got[0].Data["series"] != "Levon Cade" {
		t.Fatalf("payload=%+v", got[0])
	}
	if headers[0] != EventGrab {
		t.Fatalf("event header=%q", headers[0])
	}
	events, total, err := db.ListNotificationEvents(ctx, store.NotificationEventFilter{Limit: 10})
	if err != nil || total != 1 {
		t.Fatalf("events=%+v total=%d err=%v", events, total, err)
	}
	if events[0].Event != EventGrab || events[0].Status != "sent" || events[0].Title != "Levon Cade #11" {
		t.Fatalf("event row=%+v", events[0])
	}
	// Disabled event flag suppresses delivery and logging.
	_ = db.SetSetting(ctx, "notifications.on_grab", "false")
	if err := d.Dispatch(ctx, EventGrab, "x", "y", nil); err != nil {
		t.Fatal(err)
	}
	_, total2, _ := db.ListNotificationEvents(ctx, store.NotificationEventFilter{Limit: 10})
	if total2 != 1 {
		t.Fatalf("disabled event should not deliver/log, total=%d", total2)
	}
	// Failure is logged and does not crash.
	_ = db.SetSetting(ctx, "notifications.on_grab", "true")
	_ = db.SetSetting(ctx, "notifications.webhook_url", `"http://127.0.0.1:1/unreachable"`)
	if err := d.Dispatch(ctx, EventGrab, "x", "y", nil); err == nil {
		t.Fatal("expected delivery error for unreachable webhook")
	}
	events3, total3, _ := db.ListNotificationEvents(ctx, store.NotificationEventFilter{Event: EventGrab, Limit: 10})
	if total3 != 2 || events3[0].Status != "failed" {
		t.Fatalf("events after failure total=%d first=%+v", total3, events3[0])
	}
}

func TestSkippedWithoutChannelAndNotificationRows(t *testing.T) {
	db := newNotifyEnv(t)
	ctx := context.Background()
	d := New(db, nil)
	if err := d.Dispatch(ctx, EventHealth, "health", "ok", nil); err != nil {
		t.Fatal(err)
	}
	events, total, _ := db.ListNotificationEvents(ctx, store.NotificationEventFilter{Limit: 10})
	if total != 1 || events[0].Status != "skipped" {
		t.Fatalf("skipped event=%+v total=%d", events, total)
	}
	// Configured channel row of kind webhook is also used.
	var calls int
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		w.WriteHeader(http.StatusNoContent)
	}))
	t.Cleanup(srv.Close)
	n := &store.Notification{Kind: "webhook", Name: "discord", Settings: `{"url":"` + srv.URL + `/hook"}`, Enabled: true,
		OnGrab: true, OnImport: true, OnFailure: true, OnHealth: false}
	if err := db.CreateNotification(ctx, n); err != nil {
		t.Fatal(err)
	}
	if err := d.Dispatch(ctx, EventImport, "Levon Cade", "imported", nil); err != nil {
		t.Fatal(err)
	}
	if calls != 1 {
		t.Fatalf("channel row calls=%d want 1", calls)
	}
	got, err := db.GetNotification(ctx, n.ID)
	if err != nil || got.LastSentAt == nil || got.LastStatus != "ok" {
		t.Fatalf("channel row after send=%+v err=%v", got, err)
	}
}
