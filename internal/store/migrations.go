package store

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"embed"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"sort"
	"strconv"
	"strings"

	"modernc.org/sqlite"
)

//go:embed migrations/*.sql
var migrationsFS embed.FS

// ErrDowngrade is returned when the requested migration target is older than user_version.
var ErrDowngrade = errors.New("downgrade not supported; restore a backup")

// Migration is one embedded SQL migration.
type Migration struct {
	Version  int
	Name     string
	Checksum string
	SQL      string
}

func loadMigrations(fsys fs.FS) ([]Migration, error) {
	entries, err := fs.ReadDir(fsys, "migrations")
	if err != nil {
		return nil, err
	}
	var out []Migration
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".sql") {
			continue
		}
		base := strings.TrimSuffix(e.Name(), ".sql")
		parts := strings.SplitN(base, "_", 2)
		if len(parts) < 2 {
			return nil, fmt.Errorf("bad migration filename %q", e.Name())
		}
		v, err := strconv.Atoi(parts[0])
		if err != nil || v <= 0 {
			return nil, fmt.Errorf("bad migration version in %q", e.Name())
		}
		raw, err := fs.ReadFile(fsys, "migrations/"+e.Name())
		if err != nil {
			return nil, err
		}
		sum := sha256.Sum256(raw)
		out = append(out, Migration{
			Version:  v,
			Name:     parts[1],
			Checksum: hex.EncodeToString(sum[:]),
			SQL:      string(raw),
		})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Version < out[j].Version })
	for i := 1; i < len(out); i++ {
		if out[i].Version == out[i-1].Version {
			return nil, fmt.Errorf("duplicate migration version %d", out[i].Version)
		}
	}
	return out, nil
}

// Migrate applies all pending migrations.
func Migrate(ctx context.Context, d *DB) error { return MigrateTo(ctx, d, 0) }

// MigrateTo applies migrations up to version to (0 = all). Downgrades are refused.
func MigrateTo(ctx context.Context, d *DB, to int) error {
	migs, err := loadMigrations(migrationsFS)
	if err != nil {
		return err
	}
	return migrateWith(ctx, d, migs, to)
}

func tableExists(ctx context.Context, q interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
}, name string) (bool, error) {
	var n int
	err := q.QueryRowContext(ctx, `SELECT COUNT(*) FROM sqlite_master WHERE type='table' AND name=?`, name).Scan(&n)
	if err != nil {
		return false, err
	}
	return n > 0, nil
}

func migrateWith(ctx context.Context, d *DB, migs []Migration, to int) error {
	byVersion := map[int]Migration{}
	for _, m := range migs {
		byVersion[m.Version] = m
	}

	hasSM, err := tableExists(ctx, d.DB, "schema_migrations")
	if err != nil {
		return err
	}
	if hasSM {
		rows, err := d.DB.QueryContext(ctx, `SELECT version, name, checksum FROM schema_migrations ORDER BY version`)
		if err != nil {
			return err
		}
		type applied struct {
			version  int
			name     string
			checksum string
		}
		var list []applied
		for rows.Next() {
			var a applied
			if err := rows.Scan(&a.version, &a.name, &a.checksum); err != nil {
				rows.Close()
				return err
			}
			list = append(list, a)
		}
		if err := rows.Err(); err != nil {
			rows.Close()
			return err
		}
		rows.Close()
		for _, a := range list {
			m, ok := byVersion[a.version]
			if !ok {
				return fmt.Errorf("migration checksum mismatch for v%d", a.version)
			}
			if a.checksum != m.Checksum {
				return fmt.Errorf("migration checksum mismatch for v%d", a.version)
			}
		}
	}

	cur, err := d.UserVersion(ctx)
	if err != nil {
		return err
	}
	if to > 0 && to < cur {
		return ErrDowngrade
	}
	if to < 0 {
		return ErrDowngrade
	}

	for _, m := range migs {
		if m.Version <= cur {
			continue
		}
		if to > 0 && m.Version > to {
			break
		}
		if cur > 0 {
			dest := fmt.Sprintf("%s.pre-%d", d.Path, m.Version)
			if err := backupToFile(ctx, d, dest); err != nil {
				return fmt.Errorf("pre-migration backup: %w", err)
			}
			if err := os.Chmod(dest, 0o600); err != nil {
				return err
			}
		}
		if err := applyMigration(ctx, d, m); err != nil {
			return err
		}
		cur = m.Version
	}
	return nil
}

func applyMigration(ctx context.Context, d *DB, m Migration) error {
	conn, err := d.DB.Conn(ctx)
	if err != nil {
		return err
	}
	defer conn.Close()
	if _, err := conn.ExecContext(ctx, "BEGIN IMMEDIATE"); err != nil {
		return err
	}
	done := false
	defer func() {
		if !done {
			_, _ = conn.ExecContext(context.Background(), "ROLLBACK")
		}
	}()
	if _, err := conn.ExecContext(ctx, m.SQL); err != nil {
		return fmt.Errorf("migration v%d (%s): %w", m.Version, m.Name, err)
	}
	if _, err := conn.ExecContext(ctx,
		`INSERT INTO schema_migrations(version, name, checksum) VALUES(?,?,?)`,
		m.Version, m.Name, m.Checksum); err != nil {
		return err
	}
	if _, err := conn.ExecContext(ctx, fmt.Sprintf("PRAGMA user_version = %d", m.Version)); err != nil {
		return err
	}
	if _, err := conn.ExecContext(ctx, "COMMIT"); err != nil {
		return err
	}
	done = true
	return nil
}

type backuper interface {
	NewBackup(string) (*sqlite.Backup, error)
}

// backupToFile copies the database via the SQLite online backup API.
func backupToFile(ctx context.Context, d *DB, dest string) error {
	_ = os.Remove(dest)
	conn, err := d.DB.Conn(ctx)
	if err != nil {
		return err
	}
	defer conn.Close()
	var backupErr error
	err = conn.Raw(func(driverConn any) error {
		b, ok := driverConn.(backuper)
		if !ok {
			return errors.New("sqlite driver does not support backup API")
		}
		bck, err := b.NewBackup(dest)
		if err != nil {
			return err
		}
		for more := true; more; {
			more, err = bck.Step(-1)
			if err != nil {
				return err
			}
		}
		return bck.Finish()
	})
	if err != nil {
		backupErr = err
	}
	return backupErr
}
