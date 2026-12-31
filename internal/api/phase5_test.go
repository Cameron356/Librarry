package api

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Cameron356/librarry/internal/store"
)

func hardcoverAPIFixture(t *testing.T, completed bool) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer hc_test_token" {
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = w.Write([]byte(`{"errors":[{"message":"unauthorized"}]}`))
			return
		}
		raw, _ := io.ReadAll(r.Body)
		var req struct {
			Query string `json:"query"`
		}
		_ = json.Unmarshal(raw, &req)
		w.Header().Set("Content-Type", "application/json")
		if strings.Contains(req.Query, "series(") {
			_ = json.NewEncoder(w).Encode(map[string]any{"data": map[string]any{
				"series": []any{map[string]any{
					"name": "Levon Cade", "books_count": 12, "primary_books_count": 12,
					"is_completed": completed,
					"book_series": []any{
						map[string]any{"position": 1, "book": map[string]any{"title": "Trade"}},
						map[string]any{"position": 3, "book": map[string]any{"title": "Run"}},
						map[string]any{"position": 0, "book": map[string]any{"title": "Complete Series"}},
					},
				}},
			}})
			return
		}
		results := `{"hits":[{"document":{"id":148039,"name":"Levon Cade","is_completed":false}}]}`
		_ = json.NewEncoder(w).Encode(map[string]any{"data": map[string]any{
			"search": map[string]any{"results": results},
		}})
	}))
	t.Cleanup(srv.Close)
	return srv
}

func TestSeriesReleasesAndCalendar(t *testing.T) {
	t.Setenv("HARDCOVER_TOKEN", "")
	t.Setenv("BOOK_ACQUIRE_HARDCOVER_TOKEN", "")
	e := newTestEnv(t)
	ctx := context.Background()
	hc := hardcoverAPIFixture(t, false)
	tokenPath := filepath.Join(e.Cfg.Home, "hardcover.token")
	if err := os.WriteFile(tokenPath, []byte("hc_test_token\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	e.Cfg.HardcoverAPIURL = hc.URL
	e.Cfg.HardcoverTokenPath = tokenPath
	e.Server.Cfg = e.Cfg
	e.Server.HTTPClient = hc.Client()

	hid := int64(148039)
	ser := &store.Series{Name: "Levon Cade", Author: "Chuck Dixon", Monitored: true,
		Status: "continuing", HardcoverID: &hid, Sources: []string{"api"}}
	if err := e.DB.CreateSeries(ctx, ser); err != nil {
		t.Fatal(err)
	}
	for _, b := range []*store.Book{
		{SeriesID: &ser.ID, Title: "Run", Author: "Chuck Dixon", Monitored: true, Status: "imported"},
		{SeriesID: &ser.ID, Title: "Night", Author: "Chuck Dixon", Monitored: true, Status: "wanted", SeriesIndexRaw: "2"},
	} {
		if err := e.DB.CreateBook(ctx, b); err != nil {
			t.Fatal(err)
		}
	}

	// GET /series/{id}/releases
	resp, raw := e.do(t, "GET", "/api/v1/series/"+itoa(ser.ID)+"/releases", nil, e.admin())
	if resp.StatusCode != 200 {
		t.Fatalf("releases status=%d body=%s", resp.StatusCode, raw)
	}
	m := decodeMap(t, raw)
	if m["provider"] != "hardcover" || m["is_completed"] != false {
		t.Fatalf("releases meta=%v", m)
	}
	items, _ := m["items"].([]any)
	if len(items) != 3 {
		t.Fatalf("releases items=%v", items)
	}
	byTitle := map[string]map[string]any{}
	for _, it := range items {
		im := it.(map[string]any)
		byTitle[im["title"].(string)] = im
	}
	if byTitle["Trade"]["new"] != true || byTitle["Trade"]["bundle"] != false || byTitle["Trade"]["owned"] != false {
		t.Fatalf("Trade item=%v", byTitle["Trade"])
	}
	if byTitle["Run"]["owned"] != true || byTitle["Run"]["new"] != false {
		t.Fatalf("Run item=%v", byTitle["Run"])
	}
	if byTitle["Complete Series"]["bundle"] != true || byTitle["Complete Series"]["new"] != false {
		t.Fatalf("bundle item=%v", byTitle["Complete Series"])
	}

	// GET /calendar lists wanted/missing volumes of monitored series.
	resp, raw = e.do(t, "GET", "/api/v1/calendar", nil, e.admin())
	if resp.StatusCode != 200 {
		t.Fatalf("calendar status=%d body=%s", resp.StatusCode, raw)
	}
	cal := decodeMap(t, raw)
	if cal["total"].(float64) != 1 {
		t.Fatalf("calendar=%v", cal)
	}
	calItem := cal["items"].([]any)[0].(map[string]any)
	if calItem["title"] != "Night" || calItem["series"] != "Levon Cade" {
		t.Fatalf("calendar item=%v", calItem)
	}
	// Filter by series name / id.
	resp, raw = e.do(t, "GET", "/api/v1/calendar?series=Levon%20Cade", nil, e.admin())
	if resp.StatusCode != 200 || decodeMap(t, raw)["total"].(float64) != 1 {
		t.Fatalf("calendar filter body=%s", raw)
	}

	// Without Hardcover configured the endpoint degrades cleanly.
	e.Cfg.HardcoverTokenPath = ""
	e.Cfg.HardcoverToken = ""
	resp, raw = e.do(t, "GET", "/api/v1/series/"+itoa(ser.ID)+"/releases", nil, e.admin())
	if resp.StatusCode != 200 {
		t.Fatalf("releases disabled status=%d body=%s", resp.StatusCode, raw)
	}
	if m2 := decodeMap(t, raw); m2["provider"] != "none" || m2["note"] == "" {
		t.Fatalf("releases disabled=%v", m2)
	}
}

func TestNotificationSettingsEventLogAndCommand(t *testing.T) {
	e := newTestEnv(t)
	ctx := context.Background()
	resp, raw := e.do(t, "GET", "/api/v1/notifications/settings", nil, e.admin())
	if resp.StatusCode != 200 {
		t.Fatalf("get settings status=%d body=%s", resp.StatusCode, raw)
	}
	m := decodeMap(t, raw)
	if m["enabled"] != true || m["webhook_set"] != false || m["webhook_url"] != "" {
		t.Fatalf("default notification settings=%v", m)
	}
	resp, raw = e.do(t, "PUT", "/api/v1/notifications/settings",
		map[string]any{"webhook_url": "https://hooks.example.test/path/secret1234", "on_health": false}, e.admin())
	if resp.StatusCode != 200 {
		t.Fatalf("put settings status=%d body=%s", resp.StatusCode, raw)
	}
	m = decodeMap(t, raw)
	if m["webhook_set"] != true || m["webhook_url"] != "••••1234" || m["on_health"] != false {
		t.Fatalf("put settings response=%v", m)
	}
	if strings.Contains(string(raw), "hooks.example.test") {
		t.Fatalf("webhook URL leaked: %s", raw)
	}
	// Omitted fields keep their values; masked value keeps the stored URL.
	resp, raw = e.do(t, "PUT", "/api/v1/notifications/settings",
		map[string]any{"webhook_url": "••••1234", "on_import": false}, e.admin())
	if resp.StatusCode != 200 {
		t.Fatalf("put masked status=%d body=%s", resp.StatusCode, raw)
	}
	if st := e.DB.SettingString(ctx, "notifications.webhook_url", ""); st != "https://hooks.example.test/path/secret1234" {
		t.Fatalf("stored webhook=%q", st)
	}
	// Invalid URL -> 422.
	resp, raw = e.do(t, "PUT", "/api/v1/notifications/settings",
		map[string]any{"webhook_url": "ftp://bad"}, e.admin())
	if resp.StatusCode != 422 {
		t.Fatalf("invalid webhook status=%d body=%s", resp.StatusCode, raw)
	}
	// User role cannot PUT.
	resp, raw = e.do(t, "POST", "/api/v1/apikey", map[string]any{"name": "u", "role": "user"}, e.admin())
	if resp.StatusCode != 201 {
		t.Fatalf("create key status=%d body=%s", resp.StatusCode, raw)
	}
	userKey := decodeMap(t, raw)["key"].(string)
	resp, raw = e.do(t, "PUT", "/api/v1/notifications/settings",
		map[string]any{"enabled": false}, map[string]string{"x-api-key": userKey})
	if resp.StatusCode != 403 {
		t.Fatalf("user PUT status=%d body=%s", resp.StatusCode, raw)
	}

	// Event log endpoint.
	if err := e.DB.CreateNotificationEvent(ctx, &store.NotificationEvent{
		Event: "grab", Title: "Levon Cade #11", Message: "grabbed Scourge",
		Data: `{"series":"Levon Cade"}`, Status: "sent", Channel: "webhook",
	}); err != nil {
		t.Fatal(err)
	}
	resp, raw = e.do(t, "GET", "/api/v1/notifications", nil, e.admin())
	if resp.StatusCode != 200 {
		t.Fatalf("notifications status=%d body=%s", resp.StatusCode, raw)
	}
	nl := decodeMap(t, raw)
	if nl["total"].(float64) != 1 {
		t.Fatalf("notifications=%v", nl)
	}
	it := nl["items"].([]any)[0].(map[string]any)
	if it["event"] != "grab" || it["status"] != "sent" || it["title"] != "Levon Cade #11" {
		t.Fatalf("notification item=%v", it)
	}
	data, _ := it["data"].(map[string]any)
	if data["series"] != "Levon Cade" {
		t.Fatalf("notification data=%v", it["data"])
	}

	// NewReleases command is accepted (admin) and rejected for user keys.
	resp, raw = e.do(t, "POST", "/api/v1/command", map[string]any{"name": "NewReleases"}, e.admin())
	if resp.StatusCode != 202 && resp.StatusCode != 200 {
		t.Fatalf("NewReleases command status=%d body=%s", resp.StatusCode, raw)
	}
	resp, raw = e.do(t, "POST", "/api/v1/command", map[string]any{"name": "NewReleases"},
		map[string]string{"x-api-key": userKey})
	if resp.StatusCode != 403 {
		t.Fatalf("user NewReleases status=%d body=%s", resp.StatusCode, raw)
	}
}
