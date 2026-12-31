package downloadclients

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/Cameron356/librarry/internal/crypto"
	"github.com/Cameron356/librarry/internal/store"
)

func testBox(t *testing.T) *crypto.Box {
	t.Helper()
	key := make([]byte, crypto.KeySize)
	for i := range key {
		key[i] = byte(i + 1)
	}
	box, err := crypto.NewBox(key)
	if err != nil {
		t.Fatal(err)
	}
	return box
}

func encSecret(t *testing.T, box *crypto.Box, v string) []byte {
	t.Helper()
	blob, err := box.EncryptJSON(v)
	if err != nil {
		t.Fatal(err)
	}
	return blob
}

func hostPort(t *testing.T, srv *httptest.Server) (string, int64) {
	t.Helper()
	rest := strings.TrimPrefix(srv.URL, "http://")
	parts := strings.Split(rest, ":")
	var port int64
	fmt.Sscanf(parts[1], "%d", &port)
	return parts[0], port
}

func TestSABnzbdFlow(t *testing.T) {
	var mu sync.Mutex
	calls := []string{}
	cats := map[string]bool{"books": true}
	var addForm map[string][]string
	var deleteForms []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api" && !strings.HasSuffix(r.URL.Path, "/api") {
			http.NotFound(w, r)
			return
		}
		if r.Method != "POST" {
			t.Errorf("expected POST, got %s", r.Method)
		}
		_ = r.ParseForm()
		mode := r.FormValue("mode")
		if r.FormValue("apikey") != "sabkey" {
			t.Errorf("missing apikey param: %v", r.Form)
		}
		if r.FormValue("output") != "json" {
			t.Errorf("missing output=json")
		}
		mu.Lock()
		calls = append(calls, mode)
		mu.Unlock()
		switch mode {
		case "version":
			w.Header().Set("Content-Type", "application/json")
			fmt.Fprint(w, `{"version":"4.3.4","status":true}`)
		case "get_cats":
			// JSONP style response to test prefix trimming.
			list := []map[string]string{}
			for c := range cats {
				list = append(list, map[string]string{"category": c, "name": c})
			}
			raw, _ := json.Marshal(map[string]any{"categories": list})
			fmt.Fprintf(w, ")]}', %s", raw)
		case "add_cat":
			mu.Lock()
			cats[r.FormValue("name")] = true
			mu.Unlock()
			fmt.Fprint(w, `{"status":true}`)
		case "addurl":
			mu.Lock()
			addForm = r.Form
			mu.Unlock()
			fmt.Fprint(w, `{"status":true,"nzo_ids":["SABnzbd_nzo_1","SABnzbd_nzo_2"]}`)
		case "queue":
			if r.FormValue("name") == "delete" {
				mu.Lock()
				deleteForms = append(deleteForms, "queue:"+r.FormValue("value")+":"+r.FormValue("del_files"))
				mu.Unlock()
				fmt.Fprint(w, `{"status":false,"error":"not found"}`)
				return
			}
			fmt.Fprint(w, `)]}'`+`{"queue":{"slots":[
				{"nzo_id":"SABnzbd_nzo_1","filename":"Book One","status":"Downloading","percentage":"42.5","mb":"10","mbleft":"5.75","cat":"books"},
				{"nzo_id":"q2","filename":"Paused Book","status":"Paused","percentage":"10","mb":"2","mbleft":"1.8","cat":"books"}
			]}}`)
		case "history":
			if r.FormValue("name") == "delete" {
				mu.Lock()
				deleteForms = append(deleteForms, "history:"+r.FormValue("value")+":"+r.FormValue("del_files"))
				mu.Unlock()
				fmt.Fprint(w, `{"status":true}`)
				return
			}
			fmt.Fprint(w, `{"history":{"slots":[
				{"nzo_id":"h_ok","name":"Done Book","status":"Completed","storage":"/books/books/Done.epub","category":"books","bytes":2000},
				{"nzo_id":"h_fail","name":"Bad Book","status":"Failed","fail_message":"CRC mismatch","storage":"","category":"books"}
			]}}`)
		default:
			t.Errorf("unexpected mode %q", mode)
		}
	}))
	defer srv.Close()
	host, port := hostPort(t, srv)
	box := testBox(t)
	dc := &store.DownloadClient{
		Name: "sab", Kind: "sabnzbd", Protocol: "nzb", Host: host, Port: &port,
		APIKeyEnc: encSecret(t, box, "sabkey"), Category: "newcat", Extra: `{"priority":1,"category_dir":"/books"}`,
	}
	c, err := Build(context.Background(), dc, box)
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	tr := c.Test(ctx)
	if !tr.OK || tr.Message != "sabnzbd 4.3.4" {
		t.Fatalf("test=%+v", tr)
	}
	if tr.Details["version"] != "4.3.4" {
		t.Fatalf("details=%v", tr.Details)
	}
	// Add auto-creates missing category once, then publishes addurl params.
	id, err := c.Add(ctx, AddRequest{URL: "http://idx/get.nzb", Category: "newcat", Title: "My Book"})
	if err != nil || id != "SABnzbd_nzo_2" {
		t.Fatalf("add id=%q err=%v", id, err)
	}
	if addForm["name"][0] != "http://idx/get.nzb" || addForm["cat"][0] != "newcat" ||
		addForm["nzbname"][0] != "My Book" || addForm["priority"][0] != "1" {
		t.Fatalf("addurl form=%v", addForm)
	}
	// Second add must not call add_cat again.
	if _, err := c.Add(ctx, AddRequest{URL: "http://idx/get2.nzb", Category: "newcat", Title: "Two"}); err != nil {
		t.Fatal(err)
	}
	addCatCount := 0
	for _, m := range calls {
		if m == "add_cat" {
			addCatCount++
		}
	}
	if addCatCount != 1 {
		t.Fatalf("add_cat called %d times, want 1 (calls=%v)", addCatCount, calls)
	}
	// Status maps queue + history statuses.
	st, err := c.Status(ctx, []string{"SABnzbd_nzo_1", "h_ok", "h_fail", "missing"})
	if err != nil {
		t.Fatal(err)
	}
	q := st["SABnzbd_nzo_1"]
	if q.State != "downloading" || q.Progress != 42.5 || q.SizeBytes != 10e6 || q.SizeLeftBytes != 5.75e6 {
		t.Fatalf("queue status=%+v", q)
	}
	if st["h_ok"].State != "completed" || st["h_ok"].SavePath != "/books/books/Done.epub" {
		t.Fatalf("history completed=%+v", st["h_ok"])
	}
	if st["h_fail"].State != "failed" || st["h_fail"].Message != "CRC mismatch" {
		t.Fatalf("history failed=%+v", st["h_fail"])
	}
	if st["missing"].State != "unknown" {
		t.Fatalf("missing=%+v", st["missing"])
	}
	// Remove hits queue + history with del_files=1 and treats not found as success.
	if err := c.Remove(ctx, "SABnzbd_nzo_1", true); err != nil {
		t.Fatalf("remove err=%v", err)
	}
	joined := strings.Join(deleteForms, ",")
	if !strings.Contains(joined, "queue:SABnzbd_nzo_1:1") || !strings.Contains(joined, "history:SABnzbd_nzo_1:1") {
		t.Fatalf("delete forms=%v", deleteForms)
	}
}

func TestSABnzbdErrorsScrubKey(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(500)
		fmt.Fprintf(w, "boom apikey=supersecretkey")
	}))
	defer srv.Close()
	host, port := hostPort(t, srv)
	box := testBox(t)
	dc := &store.DownloadClient{Name: "sab", Kind: "sabnzbd", Protocol: "nzb", Host: host, Port: &port,
		APIKeyEnc: encSecret(t, box, "supersecretkey")}
	c, _ := Build(context.Background(), dc, box)
	tr := c.Test(context.Background())
	if tr.OK || strings.Contains(tr.Message, "supersecretkey") {
		t.Fatalf("test=%+v", tr)
	}
	if _, err := c.Add(context.Background(), AddRequest{URL: "http://x"}); err == nil || strings.Contains(err.Error(), "supersecretkey") {
		t.Fatalf("add err=%v", err)
	}
}
