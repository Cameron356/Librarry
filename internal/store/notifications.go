package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"strings"
)

// GetNotification fetches one notification channel row.
func (d *DB) GetNotification(ctx context.Context, id int64) (*Notification, error) {
	var n Notification
	var grab, imp, fail, health, enabled int
	var lastSent sql.NullString
	err := d.QueryRowContext(ctx,
		`SELECT id, kind, name, settings, secret_enc, on_grab, on_import, on_failure, on_health,
		 enabled, last_sent_at, last_status, last_message FROM notifications WHERE id = ?`, id).
		Scan(&n.ID, &n.Kind, &n.Name, &n.Settings, &n.SecretEnc, &grab, &imp, &fail, &health,
			&enabled, &lastSent, &n.LastStatus, &n.LastMessage)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotExist
	}
	if err != nil {
		return nil, err
	}
	n.OnGrab, n.OnImport, n.OnFailure, n.OnHealth, n.Enabled =
		grab != 0, imp != 0, fail != 0, health != 0, enabled != 0
	n.LastSentAt = nsp(lastSent)
	return &n, nil
}

// CreateNotification inserts a notification channel row.
func (d *DB) CreateNotification(ctx context.Context, n *Notification) error {
	if n.Kind == "" {
		n.Kind = "webhook"
	}
	if n.Settings == "" {
		n.Settings = "{}"
	}
	now := Now()
	res, err := d.ExecContext(ctx,
		`INSERT INTO notifications(kind, name, settings, secret_enc, on_grab, on_import, on_failure,
		 on_health, enabled, created_at, updated_at) VALUES(?,?,?,?,?,?,?,?,?,?,?)`,
		n.Kind, n.Name, n.Settings, n.SecretEnc, boolInt(n.OnGrab), boolInt(n.OnImport),
		boolInt(n.OnFailure), boolInt(n.OnHealth), boolInt(n.Enabled), now, now)
	if err != nil {
		return err
	}
	id, _ := res.LastInsertId()
	n.ID = id
	return nil
}

// UpdateNotification writes the editable fields of a notification row.
func (d *DB) UpdateNotification(ctx context.Context, n *Notification) error {
	if n.Settings == "" {
		n.Settings = "{}"
	}
	_, err := d.ExecContext(ctx,
		`UPDATE notifications SET kind=?, name=?, settings=?, secret_enc=?, on_grab=?, on_import=?,
		 on_failure=?, on_health=?, enabled=?, updated_at=? WHERE id=?`,
		n.Kind, n.Name, n.Settings, n.SecretEnc, boolInt(n.OnGrab), boolInt(n.OnImport),
		boolInt(n.OnFailure), boolInt(n.OnHealth), boolInt(n.Enabled), Now(), n.ID)
	return err
}

// DeleteNotification removes a notification row.
func (d *DB) DeleteNotification(ctx context.Context, id int64) error {
	res, err := d.ExecContext(ctx, `DELETE FROM notifications WHERE id = ?`, id)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotExist
	}
	return nil
}

// MarkNotificationResult records the last send outcome on a channel row.
func (d *DB) MarkNotificationResult(ctx context.Context, id int64, status, message string) error {
	now := Now()
	_, err := d.ExecContext(ctx,
		`UPDATE notifications SET last_sent_at=?, last_status=?, last_message=?, updated_at=? WHERE id=?`,
		now, status, message, now, id)
	return err
}

// NotificationEvent is one row in the notification event log.
type NotificationEvent struct {
	ID        int64  `json:"id"`
	Event     string `json:"event"`
	Title     string `json:"title"`
	Message   string `json:"message"`
	Data      string `json:"-"`
	Status    string `json:"status"`
	Channel   string `json:"channel"`
	CreatedAt string `json:"created_at"`
}

// NotificationEventFilter filters the notification event log.
type NotificationEventFilter struct {
	Event  string
	Limit  int
	Offset int
}

// CreateNotificationEvent appends one event log row.
func (d *DB) CreateNotificationEvent(ctx context.Context, e *NotificationEvent) error {
	if e.Data == "" {
		e.Data = "{}"
	}
	now := Now()
	res, err := d.ExecContext(ctx,
		`INSERT INTO notification_events(event, title, message, data, status, channel, created_at)
		 VALUES(?,?,?,?,?,?,?)`, e.Event, e.Title, e.Message, e.Data, e.Status, e.Channel, now)
	if err != nil {
		return err
	}
	e.ID, _ = res.LastInsertId()
	e.CreatedAt = now
	return nil
}

// ListNotificationEvents returns event log rows newest first plus total.
func (d *DB) ListNotificationEvents(ctx context.Context, f NotificationEventFilter) ([]NotificationEvent, int64, error) {
	where := []string{"1=1"}
	args := []any{}
	if f.Event != "" {
		where = append(where, "event = ?")
		args = append(args, f.Event)
	}
	whereSQL := strings.Join(where, " AND ")
	var total int64
	if err := d.QueryRowContext(ctx, "SELECT COUNT(*) FROM notification_events WHERE "+whereSQL, args...).Scan(&total); err != nil {
		return nil, 0, err
	}
	limit := f.Limit
	if limit <= 0 {
		limit = 50
	}
	rows, err := d.QueryContext(ctx,
		`SELECT id, event, title, message, data, status, channel, created_at FROM notification_events WHERE `+
			whereSQL+` ORDER BY created_at DESC, id DESC LIMIT ? OFFSET ?`, append(args, limit, f.Offset)...)
	if err != nil {
		return nil, 0, err
	}
	defer rows.Close()
	out := []NotificationEvent{}
	for rows.Next() {
		var e NotificationEvent
		if err := rows.Scan(&e.ID, &e.Event, &e.Title, &e.Message, &e.Data, &e.Status, &e.Channel, &e.CreatedAt); err != nil {
			return nil, 0, err
		}
		out = append(out, e)
	}
	return out, total, rows.Err()
}

// NotificationSettingsJSON marshals a notification settings map.
func NotificationSettingsJSON(m map[string]any) string {
	if m == nil {
		m = map[string]any{}
	}
	b, _ := json.Marshal(m)
	return string(b)
}
