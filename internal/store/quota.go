package store

import (
	"context"
	"database/sql"
	"time"
)

// QuotaRow is one quota_usage row for API responses.
type QuotaRow struct {
	CredentialID int64  `json:"credential_id"`
	Source       string `json:"source"`
	Day          string `json:"day"`
	Used         int64  `json:"used"`
	Limit        int64  `json:"limit"`
	Remaining    int64  `json:"remaining"`
}

// AddQuotaUsage increments the daily counter for (credential, source, day)
// and sets limit_value, returning the new used value.
func (d *DB) AddQuotaUsage(ctx context.Context, credID int64, source, day string, delta, limit int64) (int64, error) {
	if day == "" {
		day = time.Now().UTC().Format("2006-01-02")
	}
	now := Now()
	_, err := d.ExecContext(ctx,
		`INSERT INTO quota_usage(credential_id, source, day, used, limit_value, last_used_at)
		 VALUES(?,?,?,?,?,?)
		 ON CONFLICT(credential_id, source, day) DO UPDATE SET
		   used = used + excluded.used,
		   limit_value = excluded.limit_value,
		   last_used_at = ?`,
		credID, source, day, delta, limit, now, now)
	if err != nil {
		return 0, err
	}
	return d.QuotaForCredentialDay(ctx, credID, source, day)
}

// QuotaForCredentialDay reads one quota_usage row (0 when absent).
func (d *DB) QuotaForCredentialDay(ctx context.Context, credID int64, source, day string) (int64, error) {
	if day == "" {
		day = time.Now().UTC().Format("2006-01-02")
	}
	var used int64
	err := d.QueryRowContext(ctx,
		`SELECT used FROM quota_usage WHERE credential_id=? AND source=? AND day=?`,
		credID, source, day).Scan(&used)
	if err == sql.ErrNoRows {
		return 0, nil
	}
	return used, err
}

// QuotaForDay returns the full row (used/limit) for (credential, source, day).
func (d *DB) QuotaForDay(ctx context.Context, credID int64, source, day string) (used, limit int64) {
	if day == "" {
		day = time.Now().UTC().Format("2006-01-02")
	}
	var lim sql.NullInt64
	err := d.QueryRowContext(ctx,
		`SELECT used, limit_value FROM quota_usage WHERE credential_id=? AND source=? AND day=?`,
		credID, source, day).Scan(&used, &lim)
	if err != nil {
		return 0, 0
	}
	if lim.Valid {
		limit = lim.Int64
	}
	return used, limit
}

// ListQuotaToday returns today's quota rows joined with credential labels order.
func (d *DB) ListQuotaToday(ctx context.Context, day string) ([]QuotaRow, error) {
	if day == "" {
		day = time.Now().UTC().Format("2006-01-02")
	}
	rows, err := d.QueryContext(ctx,
		`SELECT q.credential_id, q.source, q.day, q.used, COALESCE(q.limit_value, 0)
		 FROM quota_usage q JOIN credentials c ON c.id = q.credential_id
		 WHERE q.day = ? ORDER BY c.priority ASC, q.credential_id ASC, q.source ASC`, day)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []QuotaRow{}
	for rows.Next() {
		var r QuotaRow
		if err := rows.Scan(&r.CredentialID, &r.Source, &r.Day, &r.Used, &r.Limit); err != nil {
			return nil, err
		}
		if r.Limit > 0 && r.Used < r.Limit {
			r.Remaining = r.Limit - r.Used
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// ResetQuotaStatus moves quota_exhausted credentials whose latest quota day is
// before today back to ok.
func (d *DB) ResetQuotaStatus(ctx context.Context) (int64, error) {
	today := time.Now().UTC().Format("2006-01-02")
	res, err := d.ExecContext(ctx,
		`UPDATE credentials SET status='ok', status_message='', updated_at=?
		 WHERE status='quota_exhausted' AND (
		   SELECT COALESCE(MAX(day), '') FROM quota_usage q WHERE q.credential_id = credentials.id
		 ) < ?`, Now(), today)
	if err != nil {
		return 0, err
	}
	return res.RowsAffected()
}

// SetCredentialStatus updates the credential status/status_message.
func (d *DB) SetCredentialStatus(ctx context.Context, id int64, status, msg string) error {
	_, err := d.ExecContext(ctx,
		`UPDATE credentials SET status=?, status_message=?, updated_at=? WHERE id=?`,
		status, msg, Now(), id)
	return err
}
