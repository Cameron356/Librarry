package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"strings"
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

// SettingBool reads a JSON bool setting, falling back to def.
func (d *DB) SettingBool(ctx context.Context, key string, def bool) bool {
	raw, err := d.GetSetting(ctx, key)
	if err != nil {
		return def
	}
	var b bool
	if json.Unmarshal([]byte(raw), &b) == nil {
		return b
	}
	var s string
	if json.Unmarshal([]byte(raw), &s) == nil {
		sl := strings.ToLower(strings.TrimSpace(s))
		return sl == "true" || sl == "1" || sl == "yes"
	}
	return def
}

// SettingInt reads a JSON numeric setting, falling back to def.
func (d *DB) SettingInt(ctx context.Context, key string, def int) int {
	raw, err := d.GetSetting(ctx, key)
	if err != nil {
		return def
	}
	var n float64
	if json.Unmarshal([]byte(raw), &n) == nil {
		return int(n)
	}
	var s string
	if json.Unmarshal([]byte(raw), &s) == nil {
		var f float64
		if json.Unmarshal([]byte(s), &f) == nil {
			return int(f)
		}
	}
	return def
}

// SettingFloat reads a JSON numeric setting, falling back to def.
func (d *DB) SettingFloat(ctx context.Context, key string, def float64) float64 {
	raw, err := d.GetSetting(ctx, key)
	if err != nil {
		return def
	}
	var n float64
	if json.Unmarshal([]byte(raw), &n) == nil {
		return n
	}
	var s string
	if json.Unmarshal([]byte(raw), &s) == nil {
		var f float64
		if json.Unmarshal([]byte(s), &f) == nil {
			return f
		}
	}
	return def
}

// SettingString reads a JSON string setting, falling back to def.
func (d *DB) SettingString(ctx context.Context, key string, def string) string {
	raw, err := d.GetSetting(ctx, key)
	if err != nil {
		return def
	}
	var s string
	if json.Unmarshal([]byte(raw), &s) == nil {
		return s
	}
	return strings.TrimSpace(raw)
}

// SettingStringList reads a JSON string array setting, falling back to def.
func (d *DB) SettingStringList(ctx context.Context, key string, def []string) []string {
	raw, err := d.GetSetting(ctx, key)
	if err != nil {
		return def
	}
	var out []string
	if json.Unmarshal([]byte(raw), &out) == nil {
		return out
	}
	return def
}
