package store

import (
	"context"
	"database/sql"
)

// GetSetting reads a settings row value (JSON text).
func (d *DB) GetSetting(ctx context.Context, key string) (string, error) {
	var v string
	err := d.DB.QueryRowContext(ctx, `SELECT value FROM settings WHERE key = ?`, key).Scan(&v)
	if err == sql.ErrNoRows {
		return "", ErrNotExist
	}
	if err != nil {
		return "", err
	}
	return v, nil
}

// SetSetting upserts a settings row value (JSON text).
func (d *DB) SetSetting(ctx context.Context, key, value string) error {
	now := Now()
	_, err := d.DB.ExecContext(ctx,
		`INSERT INTO settings(key, value, updated_at) VALUES(?,?,?)
		 ON CONFLICT(key) DO UPDATE SET value = excluded.value, updated_at = excluded.updated_at`,
		key, value, now)
	return err
}
