package store

import (
	"context"
	"database/sql"
	"errors"
	"strings"
)

// User mirrors the users table (password hash never serialised).
type User struct {
	ID           int64   `json:"id"`
	Username     string  `json:"username"`
	UsernameNorm string  `json:"-"`
	Email        string  `json:"email"`
	PasswordHash string  `json:"-"`
	Role         string  `json:"role"`
	AuthSource   string  `json:"auth_source"`
	OIDCSubject  *string `json:"-"`
	OIDCIssuer   *string `json:"-"`
	Disabled     bool    `json:"disabled"`
	FailedLogins int     `json:"-"`
	LockedUntil  *string `json:"-"`
	LastLoginAt  *string `json:"last_login_at"`
	CreatedAt    string  `json:"created_at"`
	UpdatedAt    string  `json:"-"`
}

const userSelect = `SELECT id, username, username_norm, email, password_hash, role, auth_source,
 oidc_subject, oidc_issuer, disabled, failed_logins, locked_until, last_login_at, created_at, updated_at FROM users`

func scanUser(row interface{ Scan(...any) error }) (*User, error) {
	var u User
	var sub, iss, locked, lastLogin sql.NullString
	var disabled int
	if err := row.Scan(&u.ID, &u.Username, &u.UsernameNorm, &u.Email, &u.PasswordHash, &u.Role,
		&u.AuthSource, &sub, &iss, &disabled, &u.FailedLogins, &locked, &lastLogin, &u.CreatedAt, &u.UpdatedAt); err != nil {
		return nil, err
	}
	u.OIDCSubject, u.OIDCIssuer = nsp(sub), nsp(iss)
	u.LockedUntil, u.LastLoginAt = nsp(locked), nsp(lastLogin)
	u.Disabled = disabled != 0
	return &u, nil
}

// ListUsers returns all users.
func (d *DB) ListUsers(ctx context.Context) ([]User, error) {
	rows, err := d.QueryContext(ctx, userSelect+" ORDER BY id ASC")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []User{}
	for rows.Next() {
		u, err := scanUser(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, *u)
	}
	return out, rows.Err()
}

// CountUsers returns the total number of users.
func (d *DB) CountUsers(ctx context.Context) (int64, error) {
	var n int64
	err := d.QueryRowContext(ctx, `SELECT COUNT(*) FROM users`).Scan(&n)
	return n, err
}

// GetUser fetches a user by id.
func (d *DB) GetUser(ctx context.Context, id int64) (*User, error) {
	u, err := scanUser(d.QueryRowContext(ctx, userSelect+" WHERE id = ?", id))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotExist
	}
	return u, err
}

// GetUserByName fetches a user by username (case/space-insensitive).
func (d *DB) GetUserByName(ctx context.Context, username string) (*User, error) {
	u, err := scanUser(d.QueryRowContext(ctx, userSelect+" WHERE username_norm = ?", NormName(username)))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotExist
	}
	return u, err
}

// CreateUser inserts a user.
func (d *DB) CreateUser(ctx context.Context, u *User) error {
	if u.UsernameNorm == "" {
		u.UsernameNorm = NormName(u.Username)
	}
	if u.Role == "" {
		u.Role = "user"
	}
	if u.AuthSource == "" {
		u.AuthSource = "local"
	}
	now := Now()
	res, err := d.ExecContext(ctx,
		`INSERT INTO users(username, username_norm, email, password_hash, role, auth_source,
		 disabled, failed_logins, created_at, updated_at) VALUES(?,?,?,?,?,?,?,0,?,?)`,
		u.Username, u.UsernameNorm, u.Email, u.PasswordHash, u.Role, u.AuthSource,
		boolInt(u.Disabled), now, now)
	if err != nil {
		return err
	}
	u.ID, _ = res.LastInsertId()
	u.CreatedAt, u.UpdatedAt = now, now
	return nil
}

// UpdateUser writes a user row.
func (d *DB) UpdateUser(ctx context.Context, u *User) error {
	if u.UsernameNorm == "" {
		u.UsernameNorm = NormName(u.Username)
	}
	now := Now()
	_, err := d.ExecContext(ctx,
		`UPDATE users SET username=?, username_norm=?, email=?, password_hash=?, role=?,
		 auth_source=?, disabled=?, failed_logins=?, locked_until=?, last_login_at=?, updated_at=?
		 WHERE id=?`,
		u.Username, u.UsernameNorm, u.Email, u.PasswordHash, u.Role, u.AuthSource,
		boolInt(u.Disabled), u.FailedLogins, spAny(u.LockedUntil), spAny(u.LastLoginAt), now, u.ID)
	if err != nil {
		return err
	}
	u.UpdatedAt = now
	return nil
}

// DeleteUser removes a user (sessions cascade).
func (d *DB) DeleteUser(ctx context.Context, id int64) error {
	res, err := d.ExecContext(ctx, `DELETE FROM users WHERE id = ?`, id)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotExist
	}
	return nil
}

// CountEnabledAdmins returns the number of enabled admin users.
func (d *DB) CountEnabledAdmins(ctx context.Context) (int64, error) {
	var n int64
	err := d.QueryRowContext(ctx, `SELECT COUNT(*) FROM users WHERE role='admin' AND disabled=0`).Scan(&n)
	return n, err
}

// Session mirrors the sessions table.
type Session struct {
	ID         string  `json:"id"`
	UserID     int64   `json:"user_id"`
	TokenHash  string  `json:"-"`
	CSRFToken  string  `json:"-"`
	UserAgent  string  `json:"-"`
	IP         string  `json:"-"`
	CreatedAt  string  `json:"created_at"`
	LastSeenAt string  `json:"last_seen_at"`
	ExpiresAt  string  `json:"expires_at"`
	RevokedAt  *string `json:"-"`
}

// CreateSession inserts a session row.
func (d *DB) CreateSession(ctx context.Context, s *Session) error {
	now := Now()
	if s.CreatedAt == "" {
		s.CreatedAt = now
	}
	if s.LastSeenAt == "" {
		s.LastSeenAt = now
	}
	_, err := d.ExecContext(ctx,
		`INSERT INTO sessions(id, user_id, token_hash, csrf_token, user_agent, ip, created_at,
		 last_seen_at, expires_at) VALUES(?,?,?,?,?,?,?,?,?)`,
		s.ID, s.UserID, s.TokenHash, s.CSRFToken, s.UserAgent, s.IP, s.CreatedAt, s.LastSeenAt, s.ExpiresAt)
	return err
}

// SessionByTokenHash returns a non-revoked session for a token hash.
func (d *DB) SessionByTokenHash(ctx context.Context, hash string) (*Session, error) {
	var s Session
	var revoked sql.NullString
	err := d.QueryRowContext(ctx,
		`SELECT id, user_id, token_hash, csrf_token, user_agent, ip, created_at, last_seen_at,
		 expires_at, revoked_at FROM sessions WHERE token_hash = ?`, hash).Scan(
		&s.ID, &s.UserID, &s.TokenHash, &s.CSRFToken, &s.UserAgent, &s.IP, &s.CreatedAt,
		&s.LastSeenAt, &s.ExpiresAt, &revoked)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotExist
	}
	if err != nil {
		return nil, err
	}
	s.RevokedAt = nsp(revoked)
	return &s, nil
}

// TouchSession updates last_seen_at.
func (d *DB) TouchSession(ctx context.Context, id string) error {
	_, err := d.ExecContext(ctx, `UPDATE sessions SET last_seen_at = ? WHERE id = ?`, Now(), id)
	return err
}

// RevokeSession marks a session revoked.
func (d *DB) RevokeSession(ctx context.Context, id string) error {
	_, err := d.ExecContext(ctx, `UPDATE sessions SET revoked_at = ? WHERE id = ?`, Now(), id)
	return err
}

// DeleteSession deletes a session row by token hash.
func (d *DB) DeleteSessionByHash(ctx context.Context, hash string) error {
	_, err := d.ExecContext(ctx, `DELETE FROM sessions WHERE token_hash = ?`, hash)
	return err
}

// RevokeOtherSessions revokes all sessions for a user except keepID.
func (d *DB) RevokeOtherSessions(ctx context.Context, userID int64, keepID string) error {
	now := Now()
	_, err := d.ExecContext(ctx,
		`UPDATE sessions SET revoked_at = ? WHERE user_id = ? AND id <> ? AND revoked_at IS NULL`, now, userID, keepID)
	return err
}

// RevokeOldestSessions revokes all but the newest maxN active sessions for a user.
func (d *DB) RevokeOldestSessions(ctx context.Context, userID int64, maxN int) error {
	now := Now()
	_, err := d.ExecContext(ctx,
		`UPDATE sessions SET revoked_at = ?
		 WHERE user_id = ? AND revoked_at IS NULL AND id NOT IN (
		   SELECT id FROM sessions WHERE user_id = ? AND revoked_at IS NULL
		   ORDER BY created_at DESC, id DESC LIMIT ?)`, now, userID, userID, maxN)
	return err
}

// SweepExpiredSessions deletes expired/revoked sessions.
func (d *DB) SweepExpiredSessions(ctx context.Context) (int64, error) {
	res, err := d.ExecContext(ctx,
		`DELETE FROM sessions WHERE revoked_at IS NOT NULL OR expires_at <= ?`, Now())
	if err != nil {
		return 0, err
	}
	return res.RowsAffected()
}

// CountSessions returns the number of non-revoked sessions.
func (d *DB) CountSessions(ctx context.Context) (int64, error) {
	var n int64
	err := d.QueryRowContext(ctx, `SELECT COUNT(*) FROM sessions WHERE revoked_at IS NULL`).Scan(&n)
	return n, err
}

// APIKey mirrors the api_keys table (never includes the key or hash in JSON).
type APIKey struct {
	ID         int64   `json:"id"`
	Name       string  `json:"name"`
	KeyHash    string  `json:"-"`
	Prefix     string  `json:"prefix"`
	Role       string  `json:"role"`
	Enabled    bool    `json:"enabled"`
	LastUsedAt *string `json:"last_used_at"`
	ExpiresAt  *string `json:"expires_at"`
	CreatedAt  string  `json:"created_at"`
}

const apiKeySelect = `SELECT id, name, key_hash, prefix, role, enabled, last_used_at, expires_at, created_at FROM api_keys`

func scanAPIKey(row interface{ Scan(...any) error }) (*APIKey, error) {
	var k APIKey
	var enabled int
	var lastUsed, expires sql.NullString
	if err := row.Scan(&k.ID, &k.Name, &k.KeyHash, &k.Prefix, &k.Role, &enabled, &lastUsed, &expires, &k.CreatedAt); err != nil {
		return nil, err
	}
	k.Enabled = enabled != 0
	k.LastUsedAt, k.ExpiresAt = nsp(lastUsed), nsp(expires)
	return &k, nil
}

// ListAPIKeys returns all API keys.
func (d *DB) ListAPIKeys(ctx context.Context) ([]APIKey, error) {
	rows, err := d.QueryContext(ctx, apiKeySelect+" ORDER BY id ASC")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []APIKey{}
	for rows.Next() {
		k, err := scanAPIKey(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, *k)
	}
	return out, rows.Err()
}

// GetAPIKey fetches one API key row.
func (d *DB) GetAPIKey(ctx context.Context, id int64) (*APIKey, error) {
	k, err := scanAPIKey(d.QueryRowContext(ctx, apiKeySelect+" WHERE id = ?", id))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotExist
	}
	return k, err
}

// APIKeyByHash finds an API key by sha256 hash.
func (d *DB) APIKeyByHash(ctx context.Context, hash string) (*APIKey, error) {
	k, err := scanAPIKey(d.QueryRowContext(ctx, apiKeySelect+" WHERE key_hash = ?", hash))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotExist
	}
	return k, err
}

// APIKeyByName finds an API key by name.
func (d *DB) APIKeyByName(ctx context.Context, name string) (*APIKey, error) {
	k, err := scanAPIKey(d.QueryRowContext(ctx, apiKeySelect+" WHERE name = ? ORDER BY id DESC LIMIT 1", name))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotExist
	}
	return k, err
}

// CreateAPIKey inserts an API key row.
func (d *DB) CreateAPIKey(ctx context.Context, k *APIKey) error {
	now := Now()
	if k.Role == "" {
		k.Role = "admin"
	}
	if k.CreatedAt == "" {
		k.CreatedAt = now
	}
	res, err := d.ExecContext(ctx,
		`INSERT INTO api_keys(name, key_hash, prefix, role, enabled, expires_at, created_at)
		 VALUES(?,?,?,?,?,?,?)`,
		k.Name, k.KeyHash, k.Prefix, k.Role, boolInt(k.Enabled), spAny(k.ExpiresAt), now)
	if err != nil {
		return err
	}
	k.ID, _ = res.LastInsertId()
	k.CreatedAt = now
	return nil
}

// DeleteAPIKey removes an API key.
func (d *DB) DeleteAPIKey(ctx context.Context, id int64) error {
	res, err := d.ExecContext(ctx, `DELETE FROM api_keys WHERE id = ?`, id)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotExist
	}
	return nil
}

// TouchAPIKeyLastUsed updates last_used_at.
func (d *DB) TouchAPIKeyLastUsed(ctx context.Context, id int64, ts string) error {
	_, err := d.ExecContext(ctx, `UPDATE api_keys SET last_used_at = ? WHERE id = ?`, ts, id)
	return err
}

// CountAPIKeys returns the number of API keys.
func (d *DB) CountAPIKeys(ctx context.Context) (int64, error) {
	var n int64
	err := d.QueryRowContext(ctx, `SELECT COUNT(*) FROM api_keys`).Scan(&n)
	return n, err
}

// CountActiveSessionsForUser returns the count of non-revoked sessions for a user.
func (d *DB) CountActiveSessionsForUser(ctx context.Context, userID int64) (int64, error) {
	var n int64
	err := d.QueryRowContext(ctx, `SELECT COUNT(*) FROM sessions WHERE user_id = ? AND revoked_at IS NULL AND expires_at > ?`, userID, Now()).Scan(&n)
	return n, err
}

// Setting is one settings row.
type Setting struct {
	Key   string `json:"key"`
	Value string `json:"value"`
}

// ListSettings returns all settings rows ordered by key.
func (d *DB) ListSettings(ctx context.Context) ([]Setting, error) {
	rows, err := d.QueryContext(ctx, `SELECT key, value FROM settings ORDER BY key`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Setting{}
	for rows.Next() {
		var s Setting
		if err := rows.Scan(&s.Key, &s.Value); err != nil {
			return nil, err
		}
		out = append(out, s)
	}
	return out, rows.Err()
}

var _ = strings.ToLower
