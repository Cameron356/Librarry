package store

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/Cameron356/librarry/internal/config"
)

func TestMigrateV1ToV2Phase3(t *testing.T) {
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
	// Apply only v1.
	if err := MigrateTo(ctx, d, 1); err != nil {
		t.Fatalf("migrate to v1: %v", err)
	}
	if v, _ := d.UserVersion(ctx); v != 1 {
		t.Fatalf("user_version=%d want 1", v)
	}
	// Insert a job row in the v1 schema.
	j, dedup, err := d.EnqueueJob(ctx, JobInput{Name: "Backup", TriggerSrc: "api"})
	if err != nil || dedup {
		t.Fatalf("enqueue v1 job: %v dedup=%v", err, dedup)
	}
	// Upgrade to latest.
	if err := Migrate(ctx, d); err != nil {
		t.Fatalf("migrate v1->latest: %v", err)
	}
	if v, _ := d.UserVersion(ctx); v != 5 {
		t.Fatalf("user_version=%d want 5", v)
	}
	// Existing job row preserved.
	got, err := d.GetJob(ctx, j.ID)
	if err != nil || got.Name != "Backup" || got.Status != "queued" {
		t.Fatalf("job not preserved: %+v err=%v", got, err)
	}
	// Migration rows recorded.
	var smCount int
	if err := d.QueryRowContext(ctx, `SELECT COUNT(*) FROM schema_migrations`).Scan(&smCount); err != nil || smCount != 5 {
		t.Fatalf("schema_migrations count=%d err=%v", smCount, err)
	}
	// New indexes exist.
	for _, idx := range []string{"idx_history_release", "idx_queue_client", "idx_blocklist_book", "uq_jobs_active"} {
		var n int
		if err := d.QueryRowContext(ctx, `SELECT COUNT(*) FROM sqlite_master WHERE type='index' AND name=?`, idx).Scan(&n); err != nil || n != 1 {
			t.Fatalf("index %s missing (n=%d err=%v)", idx, n, err)
		}
	}
	// pre-2 backup created and still at schema v1.
	backup := path + ".pre-2"
	if st, err := os.Stat(backup); err != nil || st.Size() == 0 {
		t.Fatalf("pre-2 backup missing: %v", err)
	}
	if st, err := os.Stat(backup); err == nil && st.Mode().Perm() != 0o600 {
		t.Fatalf("pre-2 backup mode=%o want 600", st.Mode().Perm())
	}
	bd, err := OpenRaw(ctx, backup)
	if err != nil {
		t.Fatal(err)
	}
	if bv, _ := bd.UserVersion(ctx); bv != 1 {
		t.Fatalf("backup user_version=%d want 1", bv)
	}
	_ = bd.Close()
	// QueueSync is accepted in the rebuilt jobs CHECK.
	qj, _, err := d.EnqueueJob(ctx, JobInput{Name: "QueueSync", TriggerSrc: "manual"})
	if err != nil {
		t.Fatalf("enqueue QueueSync after v2: %v", err)
	}
	if qj.Name != "QueueSync" || qj.MaxAttempts != 3 {
		t.Fatalf("QueueSync job=%+v", qj)
	}
}

func TestFreshDBIsV2(t *testing.T) {
	ctx := context.Background()
	home := t.TempDir()
	path := filepath.Join(home, "librarry.db")
	config.SetActive(&config.Settings{Home: home, DatabasePath: path,
		LibgenBase: "https://libgen.gl", LibgenFallback: "https://libgen.bz"})
	d, err := Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	if v, _ := d.UserVersion(ctx); v != 5 {
		t.Fatalf("fresh user_version=%d want 5", v)
	}
	// Settings from migration/seed are present in a fresh DB.
	if got, _ := d.GetSetting(ctx, "search.recall_gate"); got != "0.75" {
		t.Fatalf("search.recall_gate=%q", got)
	}
}
