package store

import (
	"context"
	"path/filepath"
	"testing"

	"github.com/Cameron356/librarry/internal/config"
)

func TestMigrateV4ToV5Requests(t *testing.T) {
	ctx := context.Background()
	home := t.TempDir()
	path := filepath.Join(home, "librarry.db")
	config.SetActive(&config.Settings{Home: home, DatabasePath: path,
		LibgenBase: "https://libgen.gl", LibgenFallback: "https://libgen.bz"})
	d, err := OpenRaw(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	if err := MigrateTo(ctx, d, 4); err != nil {
		t.Fatalf("migrate to v4: %v", err)
	}
	if err := Migrate(ctx, d); err != nil {
		t.Fatalf("migrate v4->v5: %v", err)
	}
	if v, _ := d.UserVersion(ctx); v != 5 {
		t.Fatalf("user_version=%d want 5", v)
	}
	for _, idx := range []string{"idx_requests_user", "idx_requests_status"} {
		var n int
		if err := d.QueryRowContext(ctx, `SELECT COUNT(*) FROM sqlite_master WHERE type='index' AND name=?`, idx).Scan(&n); err != nil || n != 1 {
			t.Fatalf("index %s missing (n=%d err=%v)", idx, n, err)
		}
	}
	u := &User{Username: "reader", Role: "user", AuthSource: "local"}
	if err := d.CreateUser(ctx, u); err != nil {
		t.Fatal(err)
	}
	req := &Request{UserID: u.ID, Title: "The Hobbit", Author: "J.R.R. Tolkien"}
	if err := d.CreateRequest(ctx, req); err != nil {
		t.Fatalf("create request: %v", err)
	}
	if req.Status != "pending" || req.CreatedAt == "" {
		t.Fatalf("request defaults=%+v", req)
	}
	// Invalid status is rejected by the CHECK constraint.
	if _, err := d.ExecContext(ctx,
		`INSERT INTO requests(user_id, title, status) VALUES(?,?,?)`, u.ID, "Bad", "bogus"); err == nil {
		t.Fatal("expected status CHECK failure")
	}
	// user_id FK is enforced.
	if _, err := d.ExecContext(ctx,
		`INSERT INTO requests(user_id, title) VALUES(?,?)`, 999999, "Orphan"); err == nil {
		t.Fatal("expected user_id FK failure")
	}
	// Duplicate active request lookup uses TitleNorm.
	if dup, err := d.ActiveRequestByUserTitle(ctx, u.ID, TitleNorm("the hobbit")); err != nil || dup == nil || dup.ID != req.ID {
		t.Fatalf("dup=%+v err=%v", dup, err)
	}
	// Deleting the user cascades its requests.
	if err := d.DeleteUser(ctx, u.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := d.GetRequest(ctx, req.ID); err == nil {
		t.Fatal("request should cascade with user delete")
	}
}

func TestRequestSeedSetting(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "librarry.db")
	config.SetActive(&config.Settings{Home: filepath.Dir(path), DatabasePath: path,
		LibgenBase: "https://libgen.gl", LibgenFallback: "https://libgen.bz"})
	d, err := Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	if !d.SettingBool(ctx, "requests.auto_approve", false) {
		t.Fatal("requests.auto_approve should default true")
	}
}

func TestReconcileRequestsStatus(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "librarry.db")
	config.SetActive(&config.Settings{Home: filepath.Dir(path), DatabasePath: path,
		LibgenBase: "https://libgen.gl", LibgenFallback: "https://libgen.bz"})
	d, err := Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	u := &User{Username: "reader", Role: "user", AuthSource: "local"}
	if err := d.CreateUser(ctx, u); err != nil {
		t.Fatal(err)
	}
	b := &Book{Title: "Standalone", Author: "Someone", Monitored: true, Status: "wanted"}
	if err := d.CreateBook(ctx, b); err != nil {
		t.Fatal(err)
	}
	req := &Request{UserID: u.ID, Title: "Standalone", Status: "approved", BookID: &b.ID}
	if err := d.CreateRequest(ctx, req); err != nil {
		t.Fatal(err)
	}
	// No queue/file yet: stays approved.
	if err := d.ReconcileRequests(ctx); err != nil {
		t.Fatal(err)
	}
	got, _ := d.GetRequest(ctx, req.ID)
	if got.Status != "approved" {
		t.Fatalf("status=%s want approved", got.Status)
	}
	// A queue row moves it to searching.
	q := &QueueItem{BookID: &b.ID, Title: "Standalone", ItemKey: "Standalone|Standalone", Status: "pending"}
	if err := d.CreateQueueItem(ctx, q); err != nil {
		t.Fatal(err)
	}
	if err := d.ReconcileRequests(ctx); err != nil {
		t.Fatal(err)
	}
	got, _ = d.GetRequest(ctx, req.ID)
	if got.Status != "searching" {
		t.Fatalf("status=%s want searching", got.Status)
	}
	// A verified file moves it to available.
	f := &File{BookID: b.ID, Path: "/tmp/standalone.epub", Format: "epub", ExistsFlag: true, Verified: true}
	if err := d.CreateFile(ctx, f); err != nil {
		t.Fatal(err)
	}
	if err := d.ReconcileRequestsForBook(ctx, b.ID); err != nil {
		t.Fatal(err)
	}
	got, _ = d.GetRequest(ctx, req.ID)
	if got.Status != "available" {
		t.Fatalf("status=%s want available", got.Status)
	}
	// ListRequests filters by owner and status.
	items, total, err := d.ListRequests(ctx, RequestFilter{UserID: &u.ID, Status: "available"})
	if err != nil || total != 1 || len(items) != 1 || items[0].Username != "reader" {
		t.Fatalf("list items=%+v total=%d err=%v", items, total, err)
	}
}
