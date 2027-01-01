package store

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Cameron356/librarry/internal/config"
)

func TestMigrateFromScratch(t *testing.T) {
	ctx := context.Background()
	tmp := t.TempDir()
	path := filepath.Join(tmp, "sub", "librarry.db")
	d, err := OpenRaw(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	st, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if st.Mode().Perm() != 0o600 {
		t.Fatalf("db mode = %o, want 600", st.Mode().Perm())
	}
	if err := Migrate(ctx, d); err != nil {
		t.Fatal(err)
	}
	v, err := d.UserVersion(ctx)
	if err != nil || v != 5 {
		t.Fatalf("user_version = %d, %v; want 5", v, err)
	}
	counts, err := d.TableCounts(ctx)
	if err != nil {
		t.Fatal(err)
	}
	wantTables := []string{
		"schema_migrations", "authors", "series", "books", "files", "editions", "indexers",
		"download_clients", "queue", "history", "blocklist", "jobs", "notifications",
		"settings", "credentials", "loans", "quota_usage", "users", "sessions", "api_keys",
		"notification_events", "holds", "lending_sessions", "requests",
	}
	if len(counts) != len(wantTables) {
		t.Fatalf("table count = %d, want %d (%v)", len(counts), len(wantTables), counts)
	}
	for _, name := range wantTables {
		if _, ok := counts[name]; !ok {
			t.Errorf("missing table %s", name)
		}
	}
	if counts["schema_migrations"] != 5 {
		t.Fatalf("schema_migrations count = %d, want 5", counts["schema_migrations"])
	}
	var name, checksum string
	if err := d.QueryRowContext(ctx, `SELECT name, checksum FROM schema_migrations WHERE version=1`).Scan(&name, &checksum); err != nil {
		t.Fatal(err)
	}
	if name != "init" || len(checksum) != 64 {
		t.Fatalf("migration row name=%q checksum=%q", name, checksum)
	}
	// second Migrate is a no-op
	if err := Migrate(ctx, d); err != nil {
		t.Fatal(err)
	}
	counts2, _ := d.TableCounts(ctx)
	if counts2["schema_migrations"] != 5 {
		t.Fatalf("second migrate changed schema_migrations count: %d", counts2["schema_migrations"])
	}
	v2, _ := d.UserVersion(ctx)
	if v2 != 5 {
		t.Fatalf("user_version after second migrate = %d", v2)
	}
}

func TestOpenMigrateSeed(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "librarry.db")
	d, err := Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	got, err := d.GetSetting(ctx, "import.preferred_format")
	if err != nil || got != `"epub"` {
		t.Fatalf("setting = %q, %v", got, err)
	}
	var settings, indexers int
	_ = d.QueryRowContext(ctx, `SELECT COUNT(*) FROM settings`).Scan(&settings)
	_ = d.QueryRowContext(ctx, `SELECT COUNT(*) FROM indexers`).Scan(&indexers)
	if settings != 70 {
		t.Fatalf("seeded settings = %d, want 70", settings)
	}
	if indexers != 1 {
		t.Fatalf("seeded indexers = %d, want 1", indexers)
	}
	var kind, extra string
	var priority int
	_ = d.QueryRowContext(ctx, `SELECT kind, priority, extra FROM indexers WHERE name='libgen'`).Scan(&kind, &priority, &extra)
	if kind != "libgen" || priority != 10 || !strings.Contains(extra, "base_url") {
		t.Fatalf("seeded libgen indexer kind=%q priority=%d extra=%q", kind, priority, extra)
	}
	// seed again must not overwrite or duplicate
	if err := d.SetSetting(ctx, "ui.title", `"Custom"`); err != nil {
		t.Fatal(err)
	}
	if err := Seed(ctx, d, config.GetSettings()); err != nil {
		t.Fatal(err)
	}
	title, _ := d.GetSetting(ctx, "ui.title")
	if title != `"Custom"` {
		t.Fatalf("seed overwrote existing setting: %q", title)
	}
	_ = d.QueryRowContext(ctx, `SELECT COUNT(*) FROM indexers`).Scan(&indexers)
	if indexers != 1 {
		t.Fatalf("seed duplicated indexer: %d", indexers)
	}
}

func TestChecksumTamper(t *testing.T) {
	ctx := context.Background()
	d, err := OpenRaw(ctx, filepath.Join(t.TempDir(), "librarry.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	if err := Migrate(ctx, d); err != nil {
		t.Fatal(err)
	}
	if _, err := d.ExecContext(ctx, `UPDATE schema_migrations SET checksum='deadbeef' WHERE version=1`); err != nil {
		t.Fatal(err)
	}
	err = Migrate(ctx, d)
	if err == nil || !strings.Contains(err.Error(), "migration checksum mismatch for v1") {
		t.Fatalf("expected checksum mismatch error, got %v", err)
	}
}

func mkMigration(version int, name, sqlText string) Migration {
	sum := sha256.Sum256([]byte(sqlText))
	return Migration{Version: version, Name: name, Checksum: hex.EncodeToString(sum[:]), SQL: sqlText}
}

func TestPreMigrationBackupOnlyOnUpgrade(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	path := filepath.Join(dir, "librarry.db")
	d, err := OpenRaw(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	m1 := mkMigration(1, "init", `CREATE TABLE schema_migrations (
		version INTEGER PRIMARY KEY, name TEXT NOT NULL, checksum TEXT NOT NULL,
		applied_at TEXT NOT NULL DEFAULT '');
		CREATE TABLE t1(x INTEGER);`)
	m2 := mkMigration(2, "second", `CREATE TABLE t2(y INTEGER);`)
	if err := migrateWith(ctx, d, []Migration{m1}, 0); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(path + ".pre-1"); !os.IsNotExist(err) {
		t.Fatalf("pre-1 backup should not exist on fresh migrate: %v", err)
	}
	// upgrade to v2 creates pre-2 backup with t1 data present
	if _, err := d.ExecContext(ctx, `INSERT INTO t1(x) VALUES(42)`); err != nil {
		t.Fatal(err)
	}
	if err := migrateWith(ctx, d, []Migration{m1, m2}, 0); err != nil {
		t.Fatal(err)
	}
	v, _ := d.UserVersion(ctx)
	if v != 2 {
		t.Fatalf("user_version = %d, want 2", v)
	}
	// downgrade refused once at v2
	if err := migrateWith(ctx, d, []Migration{m1, m2}, 1); !errors.Is(err, ErrDowngrade) {
		t.Fatalf("expected ErrDowngrade, got %v", err)
	}
	backup := path + ".pre-2"
	st, err := os.Stat(backup)
	if err != nil {
		t.Fatalf("pre-2 backup missing: %v", err)
	}
	if st.Mode().Perm() != 0o600 {
		t.Fatalf("backup mode = %o, want 600", st.Mode().Perm())
	}
	bd, err := OpenReadOnly(backup)
	if err != nil {
		t.Fatal(err)
	}
	defer bd.CloseReadOnly()
	var x int
	if err := bd.QueryRow(`SELECT x FROM t1`).Scan(&x); err != nil || x != 42 {
		t.Fatalf("backup t1 x = %d, %v", x, err)
	}
	var t2 int
	if err := bd.QueryRow(`SELECT COUNT(*) FROM sqlite_master WHERE name='t2'`).Scan(&t2); err != nil || t2 != 0 {
		t.Fatalf("backup should predate v2: t2 count=%d err=%v", t2, err)
	}
}

func TestOpenReadOnly(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "foreign.db")
	d, err := OpenRaw(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := d.ExecContext(ctx, `CREATE TABLE t(x TEXT); INSERT INTO t VALUES('keep')`); err != nil {
		t.Fatal(err)
	}
	if err := d.Close(); err != nil {
		t.Fatal(err)
	}
	ro, err := OpenReadOnly(path)
	if err != nil {
		t.Fatal(err)
	}
	defer ro.CloseReadOnly()
	var x string
	if err := ro.QueryRow(`SELECT x FROM t`).Scan(&x); err != nil || x != "keep" {
		t.Fatalf("read-only select = %q, %v", x, err)
	}
	if _, err := ro.Exec(`INSERT INTO t VALUES('nope')`); err == nil {
		t.Fatal("write on read-only DB should fail")
	}
	// Original file remains intact
	d2, err := OpenRaw(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	defer d2.Close()
	var n int
	_ = d2.QueryRowContext(ctx, `SELECT COUNT(*) FROM t`).Scan(&n)
	if n != 1 {
		t.Fatalf("foreign db changed: count=%d", n)
	}
}

func TestNormalizers(t *testing.T) {
	if got := NormName("  Levon   CADE "); got != "levon cade" {
		t.Fatalf("NormName = %q", got)
	}
	if got := TitleNorm("Run (Levon Cade #3) "); got != "run" {
		t.Fatalf("TitleNorm = %q", got)
	}
	if got := TitleNorm("  .-_Some   Title_- "); got != "some title" {
		t.Fatalf("TitleNorm trim = %q", got)
	}
	if got := NormalizeAuthor("Dixon, Chuck"); got != "Chuck Dixon" {
		t.Fatalf("NormalizeAuthor = %q", got)
	}
	if got := NormalizeAuthor(""); got != "Unknown Author" {
		t.Fatalf("NormalizeAuthor empty = %q", got)
	}
	if got := SweepTokens("The Book of Run"); len(got) == 0 || got[0] != "run" {
		t.Fatalf("SweepTokens = %v", got)
	}
	if got := Tokens("Run"); len(got) != 1 {
		t.Fatalf("Tokens = %v", got)
	}
}

func TestSettingsGetSet(t *testing.T) {
	ctx := context.Background()
	d, err := OpenRaw(ctx, filepath.Join(t.TempDir(), "librarry.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	if err := Migrate(ctx, d); err != nil {
		t.Fatal(err)
	}
	if _, err := d.GetSetting(ctx, "missing"); !errors.Is(err, ErrNotExist) {
		t.Fatalf("expected ErrNotExist, got %v", err)
	}
	if err := d.SetSetting(ctx, "a", `"1"`); err != nil {
		t.Fatal(err)
	}
	if err := d.SetSetting(ctx, "a", `"2"`); err != nil {
		t.Fatal(err)
	}
	got, err := d.GetSetting(ctx, "a")
	if err != nil || got != `"2"` {
		t.Fatalf("GetSetting = %q, %v", got, err)
	}
	if err := d.Tx(ctx, func(tx *sql.Tx) error {
		_, err := tx.Exec(`INSERT INTO settings(key, value) VALUES('b','"3"')`)
		return err
	}); err != nil {
		t.Fatal(err)
	}
}
