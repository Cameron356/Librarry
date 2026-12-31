// Package store is the Librarry book-of-record SQLite store.
package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"time"

	_ "modernc.org/sqlite"

	"github.com/Cameron356/librarry/internal/config"
)

// TimeFormat is the RFC3339 UTC millisecond format used throughout the DB.
const TimeFormat = "2006-01-02T15:04:05.000Z"

// DB wraps the SQLite connection.
type DB struct {
	*sql.DB
	Path string
}

// Now returns the current time in the DB timestamp format.
func Now() string { return time.Now().UTC().Format(TimeFormat) }

func dbPath(path string) string {
	if abs, err := filepath.Abs(path); err == nil {
		return abs
	}
	return path
}

func dsn(path string) string {
	return "file:" + dbPath(path) +
		"?_pragma=journal_mode(WAL)&_pragma=busy_timeout(5000)&_pragma=foreign_keys(1)" +
		"&_pragma=synchronous(NORMAL)&_pragma=temp_store(memory)"
}

// OpenRaw opens (creating if needed) the DB file with the standard pragmas
// without migrating or seeding.
func OpenRaw(ctx context.Context, path string) (*DB, error) {
	path = dbPath(path)
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return nil, err
	}
	_, statErr := os.Stat(path)
	created := os.IsNotExist(statErr)
	sqldb, err := sql.Open("sqlite", dsn(path))
	if err != nil {
		return nil, err
	}
	sqldb.SetMaxOpenConns(1)
	if err := sqldb.PingContext(ctx); err != nil {
		sqldb.Close()
		return nil, err
	}
	if created {
		if err := os.Chmod(path, 0o600); err != nil {
			sqldb.Close()
			return nil, err
		}
	}
	return &DB{DB: sqldb, Path: path}, nil
}

// Open opens the DB, applies migrations and seeds defaults.
func Open(ctx context.Context, path string) (*DB, error) {
	d, err := OpenRaw(ctx, path)
	if err != nil {
		return nil, err
	}
	if err := Migrate(ctx, d); err != nil {
		d.Close()
		return nil, err
	}
	if err := Seed(ctx, d, config.GetSettings()); err != nil {
		d.Close()
		return nil, err
	}
	return d, nil
}

// Close checkpoints the WAL (best effort) and closes the connection.
func (d *DB) Close() error {
	if d == nil || d.DB == nil {
		return nil
	}
	_, _ = d.DB.Exec("PRAGMA wal_checkpoint(TRUNCATE)")
	return d.DB.Close()
}

// Tx runs fn in a transaction, committing on nil error.
func (d *DB) Tx(ctx context.Context, fn func(*sql.Tx) error) error {
	tx, err := d.DB.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	if err := fn(tx); err != nil {
		_ = tx.Rollback()
		return err
	}
	return tx.Commit()
}

// UserVersion returns PRAGMA user_version.
func (d *DB) UserVersion(ctx context.Context) (int, error) {
	var v int
	if err := d.DB.QueryRowContext(ctx, "PRAGMA user_version").Scan(&v); err != nil {
		return 0, err
	}
	return v, nil
}

// TableCounts returns row counts for all user tables except sqlite internals.
func (d *DB) TableCounts(ctx context.Context) (map[string]int64, error) {
	rows, err := d.DB.QueryContext(ctx, `SELECT name FROM sqlite_master WHERE type='table' AND name NOT LIKE 'sqlite_%' ORDER BY name`)
	if err != nil {
		return nil, err
	}
	var names []string
	for rows.Next() {
		var n string
		if err := rows.Scan(&n); err != nil {
			rows.Close()
			return nil, err
		}
		names = append(names, n)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return nil, err
	}
	rows.Close()
	out := make(map[string]int64, len(names))
	for _, n := range names {
		var c int64
		if err := d.DB.QueryRowContext(ctx, fmt.Sprintf(`SELECT COUNT(*) FROM "%s"`, n)).Scan(&c); err != nil {
			return nil, err
		}
		out[n] = c
	}
	return out, nil
}

var ErrNotExist = errors.New("not found")
