package api

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Cameron356/librarry/internal/store"
)

func srvHostPort(t *testing.T, srv *httptest.Server) (string, int) {
	t.Helper()
	u, err := url.Parse(srv.URL)
	if err != nil {
		t.Fatal(err)
	}
	port, _ := strconv.Atoi(u.Port())
	return u.Hostname(), port
}

type qbMock struct {
	mu         sync.Mutex
	srv        *httptest.Server
	adds       []map[string]string
	deleteCall []url.Values
	deleteFail bool
	status     map[string]map[string]any
}

func newQBMock(t *testing.T) *qbMock {
	t.Helper()
	m := &qbMock{status: map[string]map[string]any{}}
	m.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v2/auth/login":
			_ = r.ParseForm()
			if r.FormValue("username") != "qbuser" || r.FormValue("password") != "qbsecretpass" {
				fmt.Fprint(w, "Fails.")
				return
			}
			http.SetCookie(w, &http.Cookie{Name: "SID", Value: "sid", Path: "/"})
			fmt.Fprint(w, "Ok.")
		case "/api/v2/app/version":
			fmt.Fprint(w, "v4.6.0")
		case "/api/v2/torrents/categories":
			fmt.Fprint(w, `{"books":{"name":"books","savePath":"/books"}}`)
		case "/api/v2/torrents/createCategory":
			w.WriteHeader(http.StatusConflict)
		case "/api/v2/torrents/add":
			_ = r.ParseMultipartForm(1 << 20)
			fields := map[string]string{}
			for k, v := range r.MultipartForm.Value {
				fields[k] = v[0]
			}
			m.mu.Lock()
			m.adds = append(m.adds, fields)
			m.mu.Unlock()
			fmt.Fprint(w, "")
		case "/api/v2/torrents/info":
			hashes := r.URL.Query().Get("hashes")
			list := []map[string]any{}
			m.mu.Lock()
			for h, st := range m.status {
				if hashes == "" || strings.Contains(hashes, h) {
					list = append(list, st)
				}
			}
			m.mu.Unlock()
			_ = json.NewEncoder(w).Encode(list)
		case "/api/v2/torrents/delete":
			_ = r.ParseForm()
			m.mu.Lock()
			m.deleteCall = append(m.deleteCall, r.Form)
			fail := m.deleteFail
			m.mu.Unlock()
			if fail {
				w.WriteHeader(http.StatusInternalServerError)
				return
			}
			fmt.Fprint(w, "")
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(m.srv.Close)
	return m
}

func sabMockHandler(t *testing.T) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		_ = r.ParseForm()
		switch r.FormValue("mode") {
		case "version":
			fmt.Fprint(w, `{"version":"4.3.4","status":true}`)
		case "get_cats":
			fmt.Fprint(w, `{"categories":[{"category":"books","name":"books"}]}`)
		case "add_cat":
			fmt.Fprint(w, `{"status":true}`)
		case "addurl":
			fmt.Fprint(w, `{"status":true,"nzo_ids":["SABnzbd_nzo_api"]}`)
		case "queue":
			if r.FormValue("name") == "delete" {
				fmt.Fprint(w, `{"status":true}`)
				return
			}
			fmt.Fprint(w, `{"queue":{"slots":[]}}`)
		case "history":
			if r.FormValue("name") == "delete" {
				fmt.Fprint(w, `{"status":true}`)
				return
			}
			fmt.Fprint(w, `{"history":{"slots":[]}}`)
		default:
			t.Logf("unexpected sab mode %q", r.FormValue("mode"))
			http.NotFound(w, r)
		}
	}
}

func (e *testEnv) createDC(t *testing.T, body map[string]any) int64 {
	t.Helper()
	resp, raw := e.do(t, "POST", "/api/v1/downloadclient", body, e.admin())
	if resp.StatusCode != 201 {
		t.Fatalf("create dc status=%d body=%s", resp.StatusCode, raw)
	}
	return int64(decodeMap(t, raw)["id"].(float64))
}

func TestPhase4SearchGrabEndpoints(t *testing.T) {
	e := newTestEnv(t)
	ctx := context.Background()
	idxID := e.createTorznab(t, "prowlarr-1", "http://127.0.0.1:1/1/api", "idxkey12345", 10)
	qb := newQBMock(t)
	host, port := srvHostPort(t, qb.srv)
	dcID := e.createDC(t, map[string]any{
		"name": "qb", "kind": "qbittorrent", "protocol": "torrent", "host": host, "port": port,
		"username": "qbuser", "password": "qbsecretpass", "category": "books", "priority": 1,
	})

	// Validation errors.
	resp, raw := e.do(t, "POST", "/api/v1/search/grab", map[string]any{"guid": "g"}, e.admin())
	if resp.StatusCode != 422 {
		t.Fatalf("missing indexer status=%d body=%s", resp.StatusCode, raw)
	}
	resp, raw = e.do(t, "POST", "/api/v1/search/grab", map[string]any{"indexer_id": idxID}, e.admin())
	if resp.StatusCode != 422 {
		t.Fatalf("missing guid status=%d body=%s", resp.StatusCode, raw)
	}
	resp, raw = e.do(t, "POST", "/api/v1/search/grab", map[string]any{"indexer_id": idxID, "guid": "g", "protocol": "nzb"}, e.admin())
	if resp.StatusCode != 422 {
		t.Fatalf("protocol mismatch status=%d body=%s", resp.StatusCode, raw)
	}
	resp, raw = e.do(t, "POST", "/api/v1/search/grab", map[string]any{"indexer_id": 99999, "guid": "g"}, e.admin())
	if resp.StatusCode != 404 {
		t.Fatalf("unknown indexer status=%d body=%s", resp.StatusCode, raw)
	}

	// Successful torrent grab -> 202 downloading.
	hash := strings.Repeat("a", 40)
	grabBody := map[string]any{
		"indexer_id": idxID, "guid": hash, "title": "Levon Cade Run", "author": "Chuck Dixon",
		"format": "epub", "info_hash": hash, "magnet_url": "magnet:?xt=urn:btih:" + hash + "&dn=Run",
		"series": "Levon Cade", "num": "3", "size_bytes": 12000,
	}
	resp, raw = e.do(t, "POST", "/api/v1/search/grab", grabBody, e.admin())
	if resp.StatusCode != 202 {
		t.Fatalf("grab status=%d body=%s", resp.StatusCode, raw)
	}
	qm := decodeMap(t, raw)
	if qm["status"] != "downloading" || qm["download_id"] != hash || qm["download_client"] != "qb" {
		t.Fatalf("grab response=%s", raw)
	}
	qid := int64(qm["id"].(float64))
	if len(qb.adds) != 1 || qb.adds[0]["category"] != "books" ||
		!strings.HasPrefix(qb.adds[0]["urls"], "magnet:?xt=urn:btih:"+hash) {
		t.Fatalf("qb adds=%v", qb.adds)
	}
	if strings.Contains(string(raw), "qbsecretpass") {
		t.Fatal("grab leaked password")
	}

	// Same release again -> 200 deduplicated.
	resp, raw = e.do(t, "POST", "/api/v1/search/grab", grabBody, e.admin())
	if resp.StatusCode != 200 || decodeMap(t, raw)["deduplicated"] != true {
		t.Fatalf("dedupe status=%d body=%s", resp.StatusCode, raw)
	}
	if len(qb.adds) != 1 {
		t.Fatalf("dedupe called Add again: %d", len(qb.adds))
	}

	// Blocklisted -> 409 blocklisted unless force.
	blockedHash := strings.Repeat("b", 40)
	resp, raw = e.do(t, "POST", "/api/v1/blocklist", map[string]any{
		"hash": blockedHash, "title": "Blocked Book", "reason": "manual",
	}, e.admin())
	if resp.StatusCode != 201 {
		t.Fatalf("create blocklist status=%d body=%s", resp.StatusCode, raw)
	}
	blkBody := map[string]any{
		"indexer_id": idxID, "guid": blockedHash, "title": "Blocked Book", "author": "Chuck Dixon",
		"format": "epub", "info_hash": blockedHash, "series": "Levon Cade", "num": "4",
	}
	resp, raw = e.do(t, "POST", "/api/v1/search/grab", blkBody, e.admin())
	if resp.StatusCode != 409 {
		t.Fatalf("blocklisted status=%d body=%s", resp.StatusCode, raw)
	}
	if code, env := errCode(t, raw); code != "conflict" || env["details"].(map[string]any)["code"] != "blocklisted" {
		t.Fatalf("blocklisted code=%s env=%v body=%s", code, env, raw)
	}
	blkBody["force"] = true
	resp, raw = e.do(t, "POST", "/api/v1/search/grab", blkBody, e.admin())
	if resp.StatusCode != 202 {
		t.Fatalf("force blocklisted status=%d body=%s", resp.StatusCode, raw)
	}

	// Owned -> 409 owned unless force.
	s := &store.Series{Name: "Owned Series", Author: "Chuck Dixon", Monitored: true, Status: "continuing", Sources: []string{"api"}}
	if err := e.DB.CreateSeries(ctx, s); err != nil {
		t.Fatal(err)
	}
	bk := &store.Book{SeriesID: &s.ID, Title: "Owned Book", Author: "Chuck Dixon", Monitored: true, Status: "imported"}
	if err := e.DB.CreateBook(ctx, bk); err != nil {
		t.Fatal(err)
	}
	f := &store.File{BookID: bk.ID, Path: "/lib/owned.epub", Format: "epub", Verified: true, ExistsFlag: true}
	if err := e.DB.CreateFile(ctx, f); err != nil {
		t.Fatal(err)
	}
	ownedHash := strings.Repeat("c", 40)
	ownedBody := map[string]any{
		"indexer_id": idxID, "guid": ownedHash, "title": "Owned Book", "author": "Chuck Dixon",
		"format": "epub", "info_hash": ownedHash, "series": "Owned Series", "num": "1",
	}
	resp, raw = e.do(t, "POST", "/api/v1/search/grab", ownedBody, e.admin())
	if resp.StatusCode != 409 {
		t.Fatalf("owned status=%d body=%s", resp.StatusCode, raw)
	}
	if _, env := errCode(t, raw); env["details"].(map[string]any)["code"] != "owned" {
		t.Fatalf("owned details=%s", raw)
	}
	ownedBody["force"] = true
	resp, raw = e.do(t, "POST", "/api/v1/search/grab", ownedBody, e.admin())
	if resp.StatusCode != 202 {
		t.Fatalf("force owned status=%d body=%s", resp.StatusCode, raw)
	}

	// DELETE with remove_from_client=true&delete_files=false -> 204 and Remove called with false.
	resp, raw = e.do(t, "DELETE", "/api/v1/queue/"+itoa(qid)+"?remove_from_client=true&delete_files=false", nil, e.admin())
	if resp.StatusCode != 204 {
		t.Fatalf("delete queue status=%d body=%s", resp.StatusCode, raw)
	}
	if len(qb.deleteCall) != 1 || qb.deleteCall[0].Get("deleteFiles") != "false" || qb.deleteCall[0].Get("hashes") != hash {
		t.Fatalf("qb delete form=%v", qb.deleteCall)
	}
	got, _ := e.DB.GetQueueItem(ctx, qid)
	if got.Status != "cancelled" {
		t.Fatalf("queue status=%s", got.Status)
	}
	// Cancel idempotent -> 204.
	resp, _ = e.do(t, "DELETE", "/api/v1/queue/"+itoa(qid), nil, e.admin())
	if resp.StatusCode != 204 {
		t.Fatalf("idempotent delete status=%d", resp.StatusCode)
	}

	// Manual queue row with client id + download id; client error -> 500 and row unchanged.
	dlID := "manual-dl-id"
	q2 := &store.QueueItem{Series: "Levon Cade", Title: "Manual Book", Num: "7", Status: "downloading",
		DownloadClientID: &dcID, DownloadID: dlID, CandidateMD5: "deadbeef01", Source: "prowlarr-1"}
	if err := e.DB.CreateQueueItem(ctx, q2); err != nil {
		t.Fatal(err)
	}
	qb.mu.Lock()
	qb.deleteFail = true
	qb.mu.Unlock()
	resp, raw = e.do(t, "DELETE", "/api/v1/queue/"+itoa(q2.ID)+"?remove_from_client=true&delete_files=true", nil, e.admin())
	if resp.StatusCode != 500 {
		t.Fatalf("client error delete status=%d body=%s", resp.StatusCode, raw)
	}
	got2, _ := e.DB.GetQueueItem(ctx, q2.ID)
	if got2.Status != "downloading" {
		t.Fatalf("row changed on client error: %s", got2.Status)
	}
	if strings.Contains(string(raw), "qbsecretpass") {
		t.Fatalf("500 leaked password: %s", raw)
	}
	qb.mu.Lock()
	qb.deleteFail = false
	qb.mu.Unlock()

	// ?blocklist=true stores title_norm.
	resp, raw = e.do(t, "DELETE", "/api/v1/queue/"+itoa(q2.ID)+"?blocklist=true&delete_files=false", nil, e.admin())
	if resp.StatusCode != 204 {
		t.Fatalf("blocklist delete status=%d body=%s", resp.StatusCode, raw)
	}
	entries, _, _ := e.DB.BlocklistList(ctx, store.BlocklistFilter{Hash: "deadbeef01", Limit: 5})
	if len(entries) != 1 || entries[0].TitleNorm != store.TitleNorm("Manual Book") || entries[0].Reason != "manual" {
		t.Fatalf("blocklist entries=%+v", entries)
	}

	// Retry endpoint.
	q3 := &store.QueueItem{Series: "Levon Cade", Title: "Retry Me", Num: "8", Status: "failed", Attempts: 3, Reason: "boom"}
	if err := e.DB.CreateQueueItem(ctx, q3); err != nil {
		t.Fatal(err)
	}
	resp, raw = e.do(t, "POST", "/api/v1/queue/"+itoa(q3.ID)+"/retry", nil, e.admin())
	if resp.StatusCode != 202 {
		t.Fatalf("retry status=%d body=%s", resp.StatusCode, raw)
	}
	rm := decodeMap(t, raw)
	if rm["status"] != "queued" || rm["attempts"].(float64) != 0 {
		t.Fatalf("retry body=%s", raw)
	}
	resp, raw = e.do(t, "POST", "/api/v1/queue/"+itoa(q3.ID)+"/retry", nil, e.admin())
	if resp.StatusCode != 409 {
		t.Fatalf("retry non-failed status=%d body=%s", resp.StatusCode, raw)
	}
	if _, env := errCode(t, raw); env["details"].(map[string]any)["code"] != "not_failed" {
		t.Fatalf("retry non-failed details=%s", raw)
	}
	resp, _ = e.do(t, "POST", "/api/v1/queue/999999/retry", nil, e.admin())
	if resp.StatusCode != 404 {
		t.Fatalf("retry missing status=%d", resp.StatusCode)
	}

	// QueueSync alias endpoint -> 202 job named QueueSync.
	resp, raw = e.do(t, "POST", "/api/v1/queue/sync", nil, e.admin())
	if resp.StatusCode != 202 && resp.StatusCode != 200 {
		t.Fatalf("queue sync status=%d body=%s", resp.StatusCode, raw)
	}
	jm := decodeMap(t, raw)
	if jm["name"] != "QueueSync" {
		t.Fatalf("queue sync job=%s", raw)
	}
}

func TestPhase4DownloadClientTestsStatusAndConfig(t *testing.T) {
	e := newTestEnv(t)
	ctx := context.Background()
	sab := httptest.NewServer(sabMockHandler(t))
	defer sab.Close()
	sabHost, sabPort := srvHostPort(t, sab)
	resp, raw := e.do(t, "POST", "/api/v1/downloadclient/test", map[string]any{
		"name": "sab", "kind": "sabnzbd", "protocol": "nzb", "host": sabHost, "port": sabPort,
		"api_key": "sabsecretkey", "category": "books",
	}, e.admin())
	if resp.StatusCode != 200 {
		t.Fatalf("sab test status=%d body=%s", resp.StatusCode, raw)
	}
	if strings.Contains(string(raw), "sabsecretkey") {
		t.Fatalf("sab test leaked key: %s", raw)
	}
	sm := decodeMap(t, raw)
	details := sm["details"].(map[string]any)
	if sm["ok"] != true || sm["message"] != "sabnzbd 4.3.4" || details["version"] != "4.3.4" {
		t.Fatalf("sab test=%s", raw)
	}
	if _, ok := details["categories"]; !ok {
		t.Fatalf("sab details missing categories: %s", raw)
	}

	qb := newQBMock(t)
	qbHost, qbPort := srvHostPort(t, qb.srv)
	resp, raw = e.do(t, "POST", "/api/v1/downloadclient/test", map[string]any{
		"name": "qb", "kind": "qbittorrent", "protocol": "torrent", "host": qbHost, "port": qbPort,
		"username": "qbuser", "password": "qbsecretpass",
	}, e.admin())
	if resp.StatusCode != 200 {
		t.Fatalf("qb test status=%d body=%s", resp.StatusCode, raw)
	}
	if strings.Contains(string(raw), "qbsecretpass") {
		t.Fatalf("qb test leaked password: %s", raw)
	}
	qm := decodeMap(t, raw)
	qd := qm["details"].(map[string]any)
	if qm["ok"] != true || qm["message"] != "qbittorrent v4.6.0" || qd["version"] != "v4.6.0" ||
		qd["login_status"].(float64) != 200 {
		t.Fatalf("qb test=%s", raw)
	}
	if _, ok := qd["categories"]; !ok {
		t.Fatalf("qb details missing categories: %s", raw)
	}

	// Status counts gain blocklist and scheduler gains QueueSync.
	_ = e.DB.BlocklistAdd(ctx, nil, nil, "X", "abc123", "test", "manual", "")
	resp, raw = e.do(t, "GET", "/api/v1/system/status", nil, e.admin())
	if resp.StatusCode != 200 {
		t.Fatalf("status=%d body=%s", resp.StatusCode, raw)
	}
	st := decodeMap(t, raw)
	counts := st["counts"].(map[string]any)
	if counts["blocklist"].(float64) < 1 {
		t.Fatalf("blocklist count=%v", counts["blocklist"])
	}
	sched := st["scheduler"].(map[string]any)["jobs"].([]any)
	found := false
	for _, j := range sched {
		if j.(map[string]any)["name"] == "QueueSync" {
			found = true
			if j.(map[string]any)["interval_seconds"].(float64) != 30 {
				t.Fatalf("QueueSync schedule=%v", j)
			}
		}
	}
	if !found {
		t.Fatalf("QueueSync missing from scheduler: %v", sched)
	}

	// Config exposes ssh.downloads.
	resp, raw = e.do(t, "GET", "/api/v1/config", nil, e.admin())
	if resp.StatusCode != 200 {
		t.Fatalf("config status=%d body=%s", resp.StatusCode, raw)
	}
	ssh := decodeMap(t, raw)["ssh"].(map[string]any)
	if _, ok := ssh["downloads"]; !ok {
		t.Fatalf("config ssh missing downloads: %s", raw)
	}
}

func TestPhase4GrabWithNoClientFailsRow(t *testing.T) {
	e := newTestEnv(t)
	idxID := e.createTorznab(t, "prowlarr-2", "http://127.0.0.1:1/2/api", "idxkey22222", 10)
	hash := strings.Repeat("d", 40)
	resp, raw := e.do(t, "POST", "/api/v1/search/grab", map[string]any{
		"indexer_id": idxID, "guid": hash, "title": "No Client", "format": "epub",
		"info_hash": hash, "series": "Levon Cade", "num": "1",
	}, e.admin())
	if resp.StatusCode != 202 {
		t.Fatalf("grab status=%d body=%s", resp.StatusCode, raw)
	}
	m := decodeMap(t, raw)
	if m["status"] != "failed" || !strings.Contains(fmt.Sprint(m["reason"]), "no download client for torrent") {
		t.Fatalf("grab no client=%s", raw)
	}
	_ = time.Now()
}
