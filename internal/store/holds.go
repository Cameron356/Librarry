package store

import (
	"context"
	"database/sql"
	"errors"
	"strings"
)

// Hold mirrors the holds table.
type Hold struct {
	ID           int64   `json:"id"`
	CredentialID *int64  `json:"credential_id"`
	BookID       *int64  `json:"book_id"`
	Source       string  `json:"source"`
	LibraryKey   string  `json:"library_key"`
	CardID       string  `json:"card_id"`
	TitleID      string  `json:"title_id"`
	HoldID       string  `json:"hold_id"`
	Title        string  `json:"title"`
	Author       string  `json:"author"`
	Format       string  `json:"format"`
	State        string  `json:"state"`
	Position     *int64  `json:"position"`
	WaitDays     *int64  `json:"wait_days"`
	PlacedAt     string  `json:"placed_at"`
	ReadyAt      *string `json:"ready_at"`
	BorrowedAt   *string `json:"borrowed_at"`
	CancelledAt  *string `json:"cancelled_at"`
	LastSyncedAt *string `json:"last_synced_at"`
	Data         string  `json:"-"`
	DataJSON     any     `json:"data"`
	CreatedAt    string  `json:"-"`
	UpdatedAt    string  `json:"-"`
}

const holdSelect = `SELECT id, credential_id, book_id, source, library_key, card_id, title_id, hold_id,
 title, author, format, state, position, wait_days, placed_at, ready_at, borrowed_at, cancelled_at,
 last_synced_at, data, created_at, updated_at FROM holds`

func scanHold(row interface{ Scan(...any) error }) (*Hold, error) {
	var h Hold
	var credID, bookID, pos, wait sql.NullInt64
	var ready, borrowed, cancelled, synced sql.NullString
	if err := row.Scan(&h.ID, &credID, &bookID, &h.Source, &h.LibraryKey, &h.CardID, &h.TitleID,
		&h.HoldID, &h.Title, &h.Author, &h.Format, &h.State, &pos, &wait, &h.PlacedAt, &ready,
		&borrowed, &cancelled, &synced, &h.Data, &h.CreatedAt, &h.UpdatedAt); err != nil {
		return nil, err
	}
	h.CredentialID, h.BookID = nip(credID), nip(bookID)
	h.Position, h.WaitDays = nip(pos), nip(wait)
	h.ReadyAt, h.BorrowedAt, h.CancelledAt, h.LastSyncedAt = nsp(ready), nsp(borrowed), nsp(cancelled), nsp(synced)
	if h.Data == "" {
		h.Data = "{}"
	}
	h.DataJSON = jsonOrObject(h.Data)
	return &h, nil
}

// HoldFilter filters ListHolds.
type HoldFilter struct {
	State        string
	Source       string
	CredentialID *int64
	Limit        int
	Offset       int
}

// ListHolds returns holds, newest first.
func (d *DB) ListHolds(ctx context.Context, f HoldFilter) ([]Hold, error) {
	where := []string{"1=1"}
	args := []any{}
	if f.State != "" {
		where = append(where, "state = ?")
		args = append(args, f.State)
	}
	if f.Source != "" {
		where = append(where, "source = ?")
		args = append(args, f.Source)
	}
	if f.CredentialID != nil {
		where = append(where, "credential_id = ?")
		args = append(args, *f.CredentialID)
	}
	limit := f.Limit
	if limit <= 0 {
		limit = 200
	}
	rows, err := d.QueryContext(ctx,
		holdSelect+" WHERE "+strings.Join(where, " AND ")+" ORDER BY id DESC LIMIT ? OFFSET ?",
		append(args, limit, f.Offset)...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Hold{}
	for rows.Next() {
		h, err := scanHold(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, *h)
	}
	return out, rows.Err()
}

// GetHold fetches one hold.
func (d *DB) GetHold(ctx context.Context, id int64) (*Hold, error) {
	h, err := scanHold(d.QueryRowContext(ctx, holdSelect+" WHERE id = ?", id))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotExist
	}
	return h, err
}

func holdDefaults(h *Hold) {
	if h.State == "" {
		h.State = "waiting"
	}
	if h.Data == "" {
		h.Data = "{}"
	}
	if h.PlacedAt == "" {
		h.PlacedAt = Now()
	}
}

// UpsertHold inserts a hold or merges it into the open hold for the same
// (credential_id, source, title_id).
func (d *DB) UpsertHold(ctx context.Context, h *Hold) (*Hold, error) {
	holdDefaults(h)
	if h.CredentialID != nil && h.TitleID != "" {
		var id int64
		err := d.QueryRowContext(ctx,
			`SELECT id FROM holds WHERE credential_id=? AND source=? AND title_id=? AND state IN ('waiting','ready') LIMIT 1`,
			*h.CredentialID, h.Source, h.TitleID).Scan(&id)
		if err == nil {
			existing, gerr := d.GetHold(ctx, id)
			if gerr != nil {
				return nil, gerr
			}
			if h.HoldID != "" {
				existing.HoldID = h.HoldID
			}
			if h.CardID != "" {
				existing.CardID = h.CardID
			}
			if h.LibraryKey != "" {
				existing.LibraryKey = h.LibraryKey
			}
			if h.Title != "" {
				existing.Title = h.Title
			}
			if h.Author != "" {
				existing.Author = h.Author
			}
			if h.Format != "" {
				existing.Format = h.Format
			}
			if h.State != "" {
				existing.State = h.State
			}
			if h.Position != nil {
				existing.Position = h.Position
			}
			if h.WaitDays != nil {
				existing.WaitDays = h.WaitDays
			}
			if h.ReadyAt != nil {
				existing.ReadyAt = h.ReadyAt
			}
			if h.LastSyncedAt != nil {
				existing.LastSyncedAt = h.LastSyncedAt
			}
			if h.BookID != nil && existing.BookID == nil {
				existing.BookID = h.BookID
			}
			if h.Data != "" && h.Data != "{}" {
				existing.Data = h.Data
			}
			if err := d.UpdateHold(ctx, existing); err != nil {
				return nil, err
			}
			return existing, nil
		}
	}
	now := Now()
	res, err := d.ExecContext(ctx,
		`INSERT INTO holds(credential_id, book_id, source, library_key, card_id, title_id, hold_id,
		 title, author, format, state, position, wait_days, placed_at, ready_at, borrowed_at,
		 cancelled_at, last_synced_at, data, created_at, updated_at)
		 VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`,
		npAny(h.CredentialID), npAny(h.BookID), h.Source, h.LibraryKey, h.CardID, h.TitleID,
		h.HoldID, h.Title, h.Author, h.Format, h.State, npAny(h.Position), npAny(h.WaitDays),
		h.PlacedAt, spAny(h.ReadyAt), spAny(h.BorrowedAt), spAny(h.CancelledAt),
		spAny(h.LastSyncedAt), h.Data, now, now)
	if err != nil {
		return nil, err
	}
	h.ID, _ = res.LastInsertId()
	h.CreatedAt, h.UpdatedAt = now, now
	return h, nil
}

// UpdateHold writes a hold row.
func (d *DB) UpdateHold(ctx context.Context, h *Hold) error {
	holdDefaults(h)
	now := Now()
	_, err := d.ExecContext(ctx,
		`UPDATE holds SET credential_id=?, book_id=?, source=?, library_key=?, card_id=?, title_id=?,
		 hold_id=?, title=?, author=?, format=?, state=?, position=?, wait_days=?, placed_at=?,
		 ready_at=?, borrowed_at=?, cancelled_at=?, last_synced_at=?, data=?, updated_at=? WHERE id=?`,
		npAny(h.CredentialID), npAny(h.BookID), h.Source, h.LibraryKey, h.CardID, h.TitleID,
		h.HoldID, h.Title, h.Author, h.Format, h.State, npAny(h.Position), npAny(h.WaitDays),
		h.PlacedAt, spAny(h.ReadyAt), spAny(h.BorrowedAt), spAny(h.CancelledAt),
		spAny(h.LastSyncedAt), h.Data, now, h.ID)
	if err != nil {
		return err
	}
	h.UpdatedAt = now
	return nil
}

// HoldsReady returns holds in state='ready'.
func (d *DB) HoldsReady(ctx context.Context) ([]Hold, error) {
	return d.ListHolds(ctx, HoldFilter{State: "ready", Limit: 100000})
}
