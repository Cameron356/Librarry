package store

import (
	"database/sql"
	"fmt"
	"os"
)

// OpenReadOnly opens a foreign SQLite database (e.g. Kavita's) strictly read-only.
// It never migrates and never writes.
func OpenReadOnly(path string) (*DB, error) {
	abs := dbPath(path)
	if _, err := os.Stat(abs); err != nil {
		return nil, fmt.Errorf("open read-only %s: %w", abs, err)
	}
	sqldb, err := sql.Open("sqlite", "file:"+abs+"?mode=ro&immutable=0&_pragma=query_only(1)")
	if err != nil {
		return nil, err
	}
	sqldb.SetMaxOpenConns(1)
	if err := sqldb.Ping(); err != nil {
		sqldb.Close()
		return nil, err
	}
	return &DB{DB: sqldb, Path: abs}, nil
}

// CloseReadOnly closes a read-only handle without WAL checkpointing.
func (d *DB) CloseReadOnly() error {
	if d == nil || d.DB == nil {
		return nil
	}
	return d.DB.Close()
}
