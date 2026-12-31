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

	"github.com/Cameron356/librarry/internal/store"
)

func TestQBittorrentFlow(t *testing.T) {
	var mu sync.Mutex
	logins := 0
	categories := map[string]bool{"books": true}
	added := false
	var deleteForm map[string][]string
	var addFields map[string]string
	requireAuth := func(w http.ResponseWriter, r *http.Request) bool {
		if c, err := r.Cookie("SID"); err != nil || c.Value != "sid123" {
			w.WriteHeader(http.StatusForbidden)
			return false
		}
		return true
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v2/auth/login":
			_ = r.ParseForm()
			if r.FormValue("username") != "qbuser" || r.FormValue("password") != "qbpass" {
				fmt.Fprint(w, "Fails.")
				return
			}
			mu.Lock()
			logins++
			mu.Unlock()
			http.SetCookie(w, &http.Cookie{Name: "SID", Value: "sid123", Path: "/"})
			fmt.Fprint(w, "Ok.")
		case "/api/v2/app/version":
			if !requireAuth(w, r) {
				return
			}
			fmt.Fprint(w, "v4.6.0")
		case "/api/v2/torrents/categories":
			if !requireAuth(w, r) {
				return
			}
			fmt.Fprint(w, `{"books":{"name":"books","savePath":"/books"}}`)
		case "/api/v2/torrents/createCategory":
			if !requireAuth(w, r) {
				return
			}
			_ = r.ParseForm()
			mu.Lock()
			if categories[r.FormValue("category")] {
				mu.Unlock()
				w.WriteHeader(http.StatusConflict)
				return
			}
			categories[r.FormValue("category")] = true
			mu.Unlock()
			w.WriteHeader(http.StatusCreated)
		case "/api/v2/torrents/add":
			if !requireAuth(w, r) {
				return
			}
			if !strings.HasPrefix(r.Header.Get("Content-Type"), "multipart/form-data") {
				t.Errorf("content-type=%s", r.Header.Get("Content-Type"))
			}
			if err := r.ParseMultipartForm(1 << 20); err != nil {
				t.Errorf("multipart parse: %v", err)
				w.WriteHeader(400)
				return
			}
			mu.Lock()
			addFields = map[string]string{}
			for k, v := range r.MultipartForm.Value {
				addFields[k] = v[0]
			}
			added = true
			mu.Unlock()
			fmt.Fprint(w, "")
		case "/api/v2/torrents/info":
			if !requireAuth(w, r) {
				return
			}
			mu.Lock()
			isAdded := added
			mu.Unlock()
			hashes := r.URL.Query().Get("hashes")
			list := []map[string]any{}
			if isAdded {
				list = append(list, map[string]any{
					"hash": "a1b2c3d4e5f6a1b2c3d4e5f6a1b2c3d4e5f6a1b2", "name": "Book",
					"state": "downloading", "progress": 0.25, "size": 1000, "amount_left": 750,
					"save_path": "/downloads", "content_path": "/downloads/Book/book.epub", "category": "newcat",
				})
				list = append(list, map[string]any{
					"hash": "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb", "name": "Done",
					"state": "pausedUP", "progress": 1, "size": 500, "amount_left": 0,
					"save_path": "/downloads", "content_path": "", "category": "newcat",
				})
			}
			if hashes != "" {
				want := map[string]bool{}
				for _, h := range strings.Split(hashes, "|") {
					want[strings.ToLower(h)] = true
				}
				filtered := []map[string]any{}
				for _, it := range list {
					if want[it["hash"].(string)] {
						filtered = append(filtered, it)
					}
				}
				list = filtered
			}
			_ = json.NewEncoder(w).Encode(list)
		case "/api/v2/auth/logout":
			fmt.Fprint(w, "")
		case "/api/v2/torrents/delete":
			if !requireAuth(w, r) {
				return
			}
			_ = r.ParseForm()
			mu.Lock()
			deleteForm = r.Form
			mu.Unlock()
			fmt.Fprint(w, "")
		default:
			t.Errorf("unexpected path %s", r.URL.Path)
			w.WriteHeader(404)
		}
	}))
	defer srv.Close()
	host, port := hostPort(t, srv)
	box := testBox(t)
	dc := &store.DownloadClient{
		Name: "qb", Kind: "qbittorrent", Protocol: "torrent", Host: host, Port: &port,
		Username: "qbuser", PasswordEnc: encSecret(t, box, "qbpass"), Category: "books",
		Extra: `{"save_path":"/books"}`,
	}
	c, err := Build(context.Background(), dc, box)
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	tr := c.Test(ctx)
	if !tr.OK || tr.Message != "qbittorrent v4.6.0" || tr.Details["login_status"] != 200 {
		t.Fatalf("test=%+v", tr)
	}
	// Add with a magnet URL: creates the category (409 treated as exists too),
	// sends multipart fields, resolves the hash from the magnet.
	magnet := "magnet:?xt=urn:btih:A1B2C3D4E5F6A1B2C3D4E5F6A1B2C3D4E5F6A1B2&dn=Book"
	id, err := c.Add(ctx, AddRequest{URL: magnet, Category: "newcat", Title: "Book", SavePath: "/books"})
	if err != nil {
		t.Fatal(err)
	}
	if id != "a1b2c3d4e5f6a1b2c3d4e5f6a1b2c3d4e5f6a1b2" {
		t.Fatalf("id=%q", id)
	}
	if addFields["urls"] != magnet || addFields["category"] != "newcat" || addFields["savepath"] != "/books" ||
		addFields["autoTMM"] != "false" || addFields["paused"] != "false" {
		t.Fatalf("add fields=%v", addFields)
	}
	// Second add for existing category hits 409 and still succeeds.
	if _, err := c.Add(ctx, AddRequest{URL: magnet, Category: "newcat", Title: "Book"}); err != nil {
		t.Fatalf("existing category add err=%v", err)
	}
	if logins != 1 {
		t.Fatalf("logins=%d want cookie reuse (1)", logins)
	}
	// Status maps states and content_path fallback.
	st, err := c.Status(ctx, []string{"a1b2c3d4e5f6a1b2c3d4e5f6a1b2c3d4e5f6a1b2", "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb", "nope"})
	if err != nil {
		t.Fatal(err)
	}
	down := st["a1b2c3d4e5f6a1b2c3d4e5f6a1b2c3d4e5f6a1b2"]
	if down.State != "downloading" || down.Progress != 25 || down.SavePath != "/downloads/Book/book.epub" || down.SizeLeftBytes != 750 {
		t.Fatalf("downloading=%+v", down)
	}
	done := st["bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"]
	if done.State != "completed" || done.SavePath != "/downloads" {
		t.Fatalf("completed=%+v", done)
	}
	if st["nope"].State != "unknown" {
		t.Fatalf("unknown=%+v", st["nope"])
	}
	// Delete passes deleteFiles=true.
	if err := c.Remove(ctx, "a1b2c3d4e5f6a1b2c3d4e5f6a1b2c3d4e5f6a1b2", true); err != nil {
		t.Fatal(err)
	}
	if deleteForm["hashes"][0] != "a1b2c3d4e5f6a1b2c3d4e5f6a1b2c3d4e5f6a1b2" || deleteForm["deleteFiles"][0] != "true" {
		t.Fatalf("delete form=%v", deleteForm)
	}
}

func TestQBittorrentLoginFailureAnd403Relogin(t *testing.T) {
	loginCount := 0
	firstDelete := true
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v2/auth/login":
			_ = r.ParseForm()
			loginCount++
			if r.FormValue("password") == "bad" {
				fmt.Fprint(w, "Fails.")
				return
			}
			http.SetCookie(w, &http.Cookie{Name: "SID", Value: "good", Path: "/"})
			fmt.Fprint(w, "Ok.")
		case "/api/v2/torrents/delete":
			// Force one 403 to exercise re-login+retry.
			if firstDelete {
				firstDelete = false
				w.WriteHeader(http.StatusForbidden)
				return
			}
			fmt.Fprint(w, "")
		}
	}))
	defer srv.Close()
	host, port := hostPort(t, srv)
	box := testBox(t)
	bad := &store.DownloadClient{Name: "qb", Kind: "qbittorrent", Protocol: "torrent", Host: host, Port: &port,
		Username: "u", PasswordEnc: encSecret(t, box, "bad")}
	c, _ := Build(context.Background(), bad, box)
	tr := c.Test(context.Background())
	if tr.OK || !strings.Contains(tr.Message, "IP possibly banned") {
		t.Fatalf("bad login test=%+v", tr)
	}
	good := &store.DownloadClient{Name: "qb", Kind: "qbittorrent", Protocol: "torrent", Host: host, Port: &port,
		Username: "u", PasswordEnc: encSecret(t, box, "good")}
	c2, _ := Build(context.Background(), good, box)
	if err := c2.Remove(context.Background(), "abc", false); err != nil {
		t.Fatalf("403 relogin remove err=%v", err)
	}
	if loginCount < 3 {
		t.Fatalf("loginCount=%d want re-login", loginCount)
	}
}
