package store

import (
	"context"
	"database/sql"
	"errors"
	"strings"
)

// Indexer mirrors the indexers table. APIKey is the plaintext value; handlers mask it.
type Indexer struct {
	ID                      int64   `json:"id"`
	Name                    string  `json:"name"`
	Kind                    string  `json:"kind"`
	URL                     string  `json:"url"`
	APIKey                  string  `json:"api_key"`
	APIPath                 string  `json:"api_path"`
	Categories              string  `json:"-"`
	Priority                int     `json:"priority"`
	Enabled                 bool    `json:"enabled"`
	EnableAutomaticSearch   bool    `json:"enable_automatic_search"`
	EnableInteractiveSearch bool    `json:"enable_interactive_search"`
	Extra                   string  `json:"-"`
	LastTestAt              *string `json:"last_test_at"`
	LastTestOK              *bool   `json:"last_test_ok"`
	LastTestMessage         string  `json:"last_test_message"`
	CreatedAt               string  `json:"-"`
	UpdatedAt               string  `json:"-"`
}

const indexerSelect = `SELECT id, name, kind, url, api_key, api_path, categories, priority, enabled,
 enable_automatic_search, enable_interactive_search, extra, last_test_at, last_test_ok,
 last_test_message, created_at, updated_at FROM indexers`

func scanIndexer(row interface{ Scan(...any) error }) (*Indexer, error) {
	var x Indexer
	var enabled, autoS, interS int
	var lastAt sql.NullString
	var lastOK sql.NullInt64
	if err := row.Scan(&x.ID, &x.Name, &x.Kind, &x.URL, &x.APIKey, &x.APIPath, &x.Categories,
		&x.Priority, &enabled, &autoS, &interS, &x.Extra, &lastAt, &lastOK, &x.LastTestMessage,
		&x.CreatedAt, &x.UpdatedAt); err != nil {
		return nil, err
	}
	x.Enabled = enabled != 0
	x.EnableAutomaticSearch = autoS != 0
	x.EnableInteractiveSearch = interS != 0
	x.LastTestAt = nsp(lastAt)
	if lastOK.Valid {
		v := lastOK.Int64 != 0
		x.LastTestOK = &v
	}
	return &x, nil
}

// ListIndexers returns all indexers ordered by priority.
func (d *DB) ListIndexers(ctx context.Context) ([]Indexer, error) {
	rows, err := d.QueryContext(ctx, indexerSelect+" ORDER BY priority ASC, id ASC")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Indexer{}
	for rows.Next() {
		x, err := scanIndexer(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, *x)
	}
	return out, rows.Err()
}

// GetIndexer fetches one indexer.
func (d *DB) GetIndexer(ctx context.Context, id int64) (*Indexer, error) {
	x, err := scanIndexer(d.QueryRowContext(ctx, indexerSelect+" WHERE id = ?", id))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotExist
	}
	return x, err
}

// IndexerByName fetches an indexer by unique name.
func (d *DB) IndexerByName(ctx context.Context, name string) (*Indexer, error) {
	x, err := scanIndexer(d.QueryRowContext(ctx, indexerSelect+" WHERE name = ?", name))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotExist
	}
	return x, err
}

// CreateIndexer inserts an indexer.
func (d *DB) CreateIndexer(ctx context.Context, x *Indexer) error {
	if x.APIPath == "" {
		x.APIPath = "/api"
	}
	if x.Categories == "" {
		x.Categories = "[7000]"
	}
	if x.Extra == "" {
		x.Extra = "{}"
	}
	now := Now()
	res, err := d.ExecContext(ctx,
		`INSERT INTO indexers(name, kind, url, api_key, api_path, categories, priority, enabled,
		 enable_automatic_search, enable_interactive_search, extra, created_at, updated_at)
		 VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?)`,
		x.Name, x.Kind, x.URL, x.APIKey, x.APIPath, x.Categories, x.Priority,
		boolInt(x.Enabled), boolInt(x.EnableAutomaticSearch), boolInt(x.EnableInteractiveSearch),
		x.Extra, now, now)
	if err != nil {
		return err
	}
	x.ID, _ = res.LastInsertId()
	x.CreatedAt, x.UpdatedAt = now, now
	return nil
}

// UpdateIndexer writes an indexer row.
func (d *DB) UpdateIndexer(ctx context.Context, x *Indexer) error {
	now := Now()
	_, err := d.ExecContext(ctx,
		`UPDATE indexers SET name=?, kind=?, url=?, api_key=?, api_path=?, categories=?, priority=?,
		 enabled=?, enable_automatic_search=?, enable_interactive_search=?, extra=?, updated_at=?
		 WHERE id=?`,
		x.Name, x.Kind, x.URL, x.APIKey, x.APIPath, x.Categories, x.Priority, boolInt(x.Enabled),
		boolInt(x.EnableAutomaticSearch), boolInt(x.EnableInteractiveSearch), x.Extra, now, x.ID)
	if err != nil {
		return err
	}
	x.UpdatedAt = now
	return nil
}

// DeleteIndexer removes an indexer.
func (d *DB) DeleteIndexer(ctx context.Context, id int64) error {
	res, err := d.ExecContext(ctx, `DELETE FROM indexers WHERE id = ?`, id)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotExist
	}
	return nil
}

// SetIndexerTest records the result of an indexer test.
func (d *DB) SetIndexerTest(ctx context.Context, id int64, ok bool, msg string) error {
	now := Now()
	_, err := d.ExecContext(ctx,
		`UPDATE indexers SET last_test_at=?, last_test_ok=?, last_test_message=?, updated_at=? WHERE id=?`,
		now, boolInt(ok), msg, now, id)
	return err
}

// DownloadClient mirrors the download_clients table. Password/APIKey are plaintext
// on create/update and masked on read; PasswordEnc/APIKeyEnc hold DB ciphertext.
type DownloadClient struct {
	ID              int64   `json:"id"`
	Name            string  `json:"name"`
	Kind            string  `json:"kind"`
	Protocol        string  `json:"protocol"`
	Host            string  `json:"host"`
	Port            *int64  `json:"port"`
	UseSSL          bool    `json:"use_ssl"`
	URLBase         string  `json:"url_base"`
	Username        string  `json:"username"`
	Password        string  `json:"password"`
	PasswordEnc     []byte  `json:"-"`
	APIKey          string  `json:"api_key"`
	APIKeyEnc       []byte  `json:"-"`
	Category        string  `json:"category"`
	Priority        int     `json:"priority"`
	Enabled         bool    `json:"enabled"`
	Extra           string  `json:"-"`
	LastTestAt      *string `json:"last_test_at"`
	LastTestOK      *bool   `json:"last_test_ok"`
	LastTestMessage string  `json:"last_test_message"`
	CreatedAt       string  `json:"-"`
	UpdatedAt       string  `json:"-"`
}

const dcSelect = `SELECT id, name, kind, protocol, host, port, use_ssl, url_base, username,
 password_enc, api_key_enc, category, priority, enabled, extra, last_test_at, last_test_ok,
 last_test_message, created_at, updated_at FROM download_clients`

func scanDC(row interface{ Scan(...any) error }) (*DownloadClient, error) {
	var c DownloadClient
	var port sql.NullInt64
	var ssl, enabled int
	var lastAt sql.NullString
	var lastOK sql.NullInt64
	if err := row.Scan(&c.ID, &c.Name, &c.Kind, &c.Protocol, &c.Host, &port, &ssl, &c.URLBase,
		&c.Username, &c.PasswordEnc, &c.APIKeyEnc, &c.Category, &c.Priority, &enabled, &c.Extra,
		&lastAt, &lastOK, &c.LastTestMessage, &c.CreatedAt, &c.UpdatedAt); err != nil {
		return nil, err
	}
	c.Port = nip(port)
	c.UseSSL = ssl != 0
	c.Enabled = enabled != 0
	c.LastTestAt = nsp(lastAt)
	if lastOK.Valid {
		v := lastOK.Int64 != 0
		c.LastTestOK = &v
	}
	return &c, nil
}

// ListDownloadClients returns all download clients by priority.
func (d *DB) ListDownloadClients(ctx context.Context) ([]DownloadClient, error) {
	rows, err := d.QueryContext(ctx, dcSelect+" ORDER BY priority ASC, id ASC")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []DownloadClient{}
	for rows.Next() {
		c, err := scanDC(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, *c)
	}
	return out, rows.Err()
}

// GetDownloadClient fetches one download client.
func (d *DB) GetDownloadClient(ctx context.Context, id int64) (*DownloadClient, error) {
	c, err := scanDC(d.QueryRowContext(ctx, dcSelect+" WHERE id = ?", id))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotExist
	}
	return c, err
}

// CreateDownloadClient inserts a download client.
func (d *DB) CreateDownloadClient(ctx context.Context, c *DownloadClient) error {
	if c.Protocol == "" {
		c.Protocol = "http"
	}
	if c.Category == "" {
		c.Category = "books"
	}
	if c.Extra == "" {
		c.Extra = "{}"
	}
	now := Now()
	res, err := d.ExecContext(ctx,
		`INSERT INTO download_clients(name, kind, protocol, host, port, use_ssl, url_base, username,
		 password_enc, api_key_enc, category, priority, enabled, extra, created_at, updated_at)
		 VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`,
		c.Name, c.Kind, c.Protocol, c.Host, npAny(c.Port), boolInt(c.UseSSL), c.URLBase,
		c.Username, c.PasswordEnc, c.APIKeyEnc, c.Category, c.Priority, boolInt(c.Enabled),
		c.Extra, now, now)
	if err != nil {
		return err
	}
	c.ID, _ = res.LastInsertId()
	c.CreatedAt, c.UpdatedAt = now, now
	return nil
}

// UpdateDownloadClient writes a download client row.
func (d *DB) UpdateDownloadClient(ctx context.Context, c *DownloadClient) error {
	now := Now()
	_, err := d.ExecContext(ctx,
		`UPDATE download_clients SET name=?, kind=?, protocol=?, host=?, port=?, use_ssl=?, url_base=?,
		 username=?, password_enc=?, api_key_enc=?, category=?, priority=?, enabled=?, extra=?,
		 updated_at=? WHERE id=?`,
		c.Name, c.Kind, c.Protocol, c.Host, npAny(c.Port), boolInt(c.UseSSL), c.URLBase,
		c.Username, c.PasswordEnc, c.APIKeyEnc, c.Category, c.Priority, boolInt(c.Enabled),
		c.Extra, now, c.ID)
	if err != nil {
		return err
	}
	c.UpdatedAt = now
	return nil
}

// DeleteDownloadClient removes a download client.
func (d *DB) DeleteDownloadClient(ctx context.Context, id int64) error {
	res, err := d.ExecContext(ctx, `DELETE FROM download_clients WHERE id = ?`, id)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotExist
	}
	return nil
}

// SetDownloadClientTest records a download client test result.
func (d *DB) SetDownloadClientTest(ctx context.Context, id int64, ok bool, msg string) error {
	now := Now()
	_, err := d.ExecContext(ctx,
		`UPDATE download_clients SET last_test_at=?, last_test_ok=?, last_test_message=?, updated_at=? WHERE id=?`,
		now, boolInt(ok), msg, now, id)
	return err
}

// Credential mirrors the credentials table (secrets never serialised).
type Credential struct {
	ID            int64   `json:"id"`
	Kind          string  `json:"kind"`
	Label         string  `json:"label"`
	Settings      string  `json:"-"`
	SecretEnc     []byte  `json:"-"`
	SecretFields  string  `json:"-"`
	SecretMask    string  `json:"secret_mask"`
	Status        string  `json:"status"`
	StatusMessage string  `json:"status_message"`
	Priority      int     `json:"priority"`
	Enabled       bool    `json:"enabled"`
	LastTestAt    *string `json:"last_test_at"`
	LastTestOK    *bool   `json:"last_test_ok"`
	CreatedAt     string  `json:"-"`
	UpdatedAt     string  `json:"-"`
}

const credSelect = `SELECT id, kind, label, settings, secret_enc, secret_fields, secret_mask, status,
 status_message, priority, enabled, last_test_at, last_test_ok, created_at, updated_at FROM credentials`

func scanCred(row interface{ Scan(...any) error }) (*Credential, error) {
	var c Credential
	var enabled int
	var lastAt sql.NullString
	var lastOK sql.NullInt64
	if err := row.Scan(&c.ID, &c.Kind, &c.Label, &c.Settings, &c.SecretEnc, &c.SecretFields,
		&c.SecretMask, &c.Status, &c.StatusMessage, &c.Priority, &enabled, &lastAt, &lastOK,
		&c.CreatedAt, &c.UpdatedAt); err != nil {
		return nil, err
	}
	c.Enabled = enabled != 0
	c.LastTestAt = nsp(lastAt)
	if lastOK.Valid {
		v := lastOK.Int64 != 0
		c.LastTestOK = &v
	}
	return &c, nil
}

// ListCredentials returns credentials, optionally filtered by kind.
func (d *DB) ListCredentials(ctx context.Context, kind string) ([]Credential, error) {
	q := credSelect
	args := []any{}
	if kind != "" {
		q += " WHERE kind = ?"
		args = append(args, kind)
	}
	q += " ORDER BY priority ASC, id ASC"
	rows, err := d.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Credential{}
	for rows.Next() {
		c, err := scanCred(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, *c)
	}
	return out, rows.Err()
}

// GetCredential fetches one credential.
func (d *DB) GetCredential(ctx context.Context, id int64) (*Credential, error) {
	c, err := scanCred(d.QueryRowContext(ctx, credSelect+" WHERE id = ?", id))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotExist
	}
	return c, err
}

// CreateCredential inserts a credential.
func (d *DB) CreateCredential(ctx context.Context, c *Credential) error {
	if c.Settings == "" {
		c.Settings = "{}"
	}
	if c.SecretFields == "" {
		c.SecretFields = "[]"
	}
	if c.Status == "" {
		c.Status = "unknown"
	}
	now := Now()
	res, err := d.ExecContext(ctx,
		`INSERT INTO credentials(kind, label, settings, secret_enc, secret_fields, secret_mask,
		 status, status_message, priority, enabled, created_at, updated_at)
		 VALUES(?,?,?,?,?,?,?,?,?,?,?,?)`,
		c.Kind, c.Label, c.Settings, c.SecretEnc, c.SecretFields, c.SecretMask, c.Status,
		c.StatusMessage, c.Priority, boolInt(c.Enabled), now, now)
	if err != nil {
		return err
	}
	c.ID, _ = res.LastInsertId()
	c.CreatedAt, c.UpdatedAt = now, now
	return nil
}

// UpdateCredential writes a credential row.
func (d *DB) UpdateCredential(ctx context.Context, c *Credential) error {
	now := Now()
	_, err := d.ExecContext(ctx,
		`UPDATE credentials SET kind=?, label=?, settings=?, secret_enc=?, secret_fields=?,
		 secret_mask=?, status=?, status_message=?, priority=?, enabled=?, updated_at=? WHERE id=?`,
		c.Kind, c.Label, c.Settings, c.SecretEnc, c.SecretFields, c.SecretMask, c.Status,
		c.StatusMessage, c.Priority, boolInt(c.Enabled), now, c.ID)
	if err != nil {
		return err
	}
	c.UpdatedAt = now
	return nil
}

// DeleteCredential removes a credential.
func (d *DB) DeleteCredential(ctx context.Context, id int64) error {
	res, err := d.ExecContext(ctx, `DELETE FROM credentials WHERE id = ?`, id)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotExist
	}
	return nil
}

// SetCredentialTest records credential test status.
func (d *DB) SetCredentialTest(ctx context.Context, id int64, status, msg string, ok bool) error {
	now := Now()
	_, err := d.ExecContext(ctx,
		`UPDATE credentials SET status=?, status_message=?, last_test_at=?, last_test_ok=?, updated_at=? WHERE id=?`,
		status, msg, now, boolInt(ok), now, id)
	return err
}

// QuotaForCredential returns the latest quota_usage row for a credential.
type Quota struct {
	Limit int64  `json:"limit"`
	Used  int64  `json:"used"`
	Day   string `json:"day"`
}

func (d *DB) QuotaForCredential(ctx context.Context, credID int64) *Quota {
	var q Quota
	var lim sql.NullInt64
	err := d.QueryRowContext(ctx,
		`SELECT used, limit_value, day FROM quota_usage WHERE credential_id = ? ORDER BY day DESC, id DESC LIMIT 1`,
		credID).Scan(&q.Used, &lim, &q.Day)
	if err != nil {
		return nil
	}
	q.Limit = 0
	if lim.Valid {
		q.Limit = lim.Int64
	}
	return &q
}

// Notification mirrors the notifications table.
type Notification struct {
	ID          int64   `json:"id"`
	Kind        string  `json:"kind"`
	Name        string  `json:"name"`
	Settings    string  `json:"settings"`
	SecretEnc   []byte  `json:"-"`
	OnGrab      bool    `json:"on_grab"`
	OnImport    bool    `json:"on_import"`
	OnFailure   bool    `json:"on_failure"`
	OnHealth    bool    `json:"on_health"`
	Enabled     bool    `json:"enabled"`
	LastSentAt  *string `json:"last_sent_at"`
	LastStatus  string  `json:"last_status"`
	LastMessage string  `json:"last_message"`
}

// ListNotifications returns all notifications.
func (d *DB) ListNotifications(ctx context.Context) ([]Notification, error) {
	rows, err := d.QueryContext(ctx,
		`SELECT id, kind, name, settings, secret_enc, on_grab, on_import, on_failure, on_health,
		 enabled, last_sent_at, last_status, last_message FROM notifications ORDER BY id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Notification{}
	for rows.Next() {
		var n Notification
		var grab, imp, fail, health, enabled int
		var lastSent sql.NullString
		if err := rows.Scan(&n.ID, &n.Kind, &n.Name, &n.Settings, &n.SecretEnc, &grab, &imp,
			&fail, &health, &enabled, &lastSent, &n.LastStatus, &n.LastMessage); err != nil {
			return nil, err
		}
		n.OnGrab, n.OnImport, n.OnFailure, n.OnHealth, n.Enabled =
			grab != 0, imp != 0, fail != 0, health != 0, enabled != 0
		n.LastSentAt = nsp(lastSent)
		out = append(out, n)
	}
	return out, rows.Err()
}

var _ = strings.ToLower
