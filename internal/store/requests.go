package store

import (
	"context"
	"database/sql"
	"errors"
	"strings"
)

// Request is a family-member ebook request (the request portal).
type Request struct {
	ID        int64   `json:"id"`
	UserID    int64   `json:"user_id"`
	Username  string  `json:"username,omitempty"`
	Title     string  `json:"title"`
	Author    string  `json:"author"`
	ISBN      string  `json:"isbn"`
	Year      *int64  `json:"year"`
	Note      string  `json:"note"`
	Status    string  `json:"status"`
	BookID    *int64  `json:"book_id"`
	SeriesID  *int64  `json:"series_id"`
	DecidedBy *int64  `json:"decided_by"`
	DecidedAt *string `json:"decided_at"`
	CreatedAt string  `json:"created_at"`
	UpdatedAt string  `json:"updated_at"`
}

// ValidRequestStatus reports whether status is one of the request statuses.
func ValidRequestStatus(status string) bool {
	switch status {
	case "pending", "approved", "searching", "available", "failed", "denied":
		return true
	}
	return false
}

// RequestFilter filters ListRequests.
type RequestFilter struct {
	UserID *int64
	Status string
	Limit  int
	Offset int
}

const requestSelect = `SELECT r.id, r.user_id, COALESCE(u.username,''), r.title, r.author, r.isbn, r.year,
 r.note, r.status, r.book_id, r.series_id, r.decided_by, r.decided_at, r.created_at, r.updated_at
 FROM requests r LEFT JOIN users u ON u.id = r.user_id`

func scanRequest(row interface{ Scan(...any) error }) (*Request, error) {
	var r Request
	var year, bookID, seriesID, decidedBy sql.NullInt64
	var decidedAt sql.NullString
	if err := row.Scan(&r.ID, &r.UserID, &r.Username, &r.Title, &r.Author, &r.ISBN, &year,
		&r.Note, &r.Status, &bookID, &seriesID, &decidedBy, &decidedAt, &r.CreatedAt, &r.UpdatedAt); err != nil {
		return nil, err
	}
	r.Year, r.BookID, r.SeriesID, r.DecidedBy = nip(year), nip(bookID), nip(seriesID), nip(decidedBy)
	r.DecidedAt = nsp(decidedAt)
	return &r, nil
}

// CreateRequest inserts a request row.
func (d *DB) CreateRequest(ctx context.Context, r *Request) error {
	if r.Status == "" {
		r.Status = "pending"
	}
	now := Now()
	res, err := d.ExecContext(ctx,
		`INSERT INTO requests(user_id, title, author, isbn, year, note, status, book_id, series_id,
		 decided_by, decided_at, created_at, updated_at) VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?)`,
		r.UserID, r.Title, r.Author, r.ISBN, npAny(r.Year), r.Note, r.Status, npAny(r.BookID),
		npAny(r.SeriesID), npAny(r.DecidedBy), spAny(r.DecidedAt), now, now)
	if err != nil {
		return err
	}
	r.ID, _ = res.LastInsertId()
	r.CreatedAt, r.UpdatedAt = now, now
	return nil
}

// GetRequest fetches a request by id.
func (d *DB) GetRequest(ctx context.Context, id int64) (*Request, error) {
	r, err := scanRequest(d.QueryRowContext(ctx, requestSelect+" WHERE r.id = ?", id))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotExist
	}
	return r, err
}

// UpdateRequest writes the editable columns of a request.
func (d *DB) UpdateRequest(ctx context.Context, r *Request) error {
	now := Now()
	_, err := d.ExecContext(ctx,
		`UPDATE requests SET title=?, author=?, isbn=?, year=?, note=?, status=?, book_id=?,
		 series_id=?, decided_by=?, decided_at=?, updated_at=? WHERE id=?`,
		r.Title, r.Author, r.ISBN, npAny(r.Year), r.Note, r.Status, npAny(r.BookID),
		npAny(r.SeriesID), npAny(r.DecidedBy), spAny(r.DecidedAt), now, r.ID)
	if err != nil {
		return err
	}
	r.UpdatedAt = now
	return nil
}

// SetRequestStatus updates only the status column.
func (d *DB) SetRequestStatus(ctx context.Context, id int64, status string) error {
	_, err := d.ExecContext(ctx, `UPDATE requests SET status=?, updated_at=? WHERE id=?`, status, Now(), id)
	return err
}

// DeleteRequest removes a request row.
func (d *DB) DeleteRequest(ctx context.Context, id int64) error {
	res, err := d.ExecContext(ctx, `DELETE FROM requests WHERE id = ?`, id)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotExist
	}
	return nil
}

// ListRequests returns filtered requests newest first plus total.
func (d *DB) ListRequests(ctx context.Context, f RequestFilter) ([]Request, int64, error) {
	where := []string{"1=1"}
	args := []any{}
	if f.UserID != nil {
		where = append(where, "r.user_id = ?")
		args = append(args, *f.UserID)
	}
	if f.Status != "" {
		where = append(where, "r.status = ?")
		args = append(args, f.Status)
	}
	whereSQL := strings.Join(where, " AND ")
	var total int64
	if err := d.QueryRowContext(ctx, "SELECT COUNT(*) FROM requests r WHERE "+whereSQL, args...).Scan(&total); err != nil {
		return nil, 0, err
	}
	limit := f.Limit
	if limit <= 0 {
		limit = 50
	}
	rows, err := d.QueryContext(ctx,
		requestSelect+" WHERE "+whereSQL+" ORDER BY r.created_at DESC, r.id DESC LIMIT ? OFFSET ?",
		append(args, limit, f.Offset)...)
	if err != nil {
		return nil, 0, err
	}
	defer rows.Close()
	out := []Request{}
	for rows.Next() {
		r, err := scanRequest(rows)
		if err != nil {
			return nil, 0, err
		}
		out = append(out, *r)
	}
	return out, total, rows.Err()
}

// ActiveRequestByUserTitle returns the caller's active request with the same
// normalised title, or nil.
func (d *DB) ActiveRequestByUserTitle(ctx context.Context, userID int64, titleNorm string) (*Request, error) {
	rows, err := d.QueryContext(ctx,
		requestSelect+` WHERE r.user_id = ? AND r.status IN ('pending','approved','searching','available')
		 ORDER BY r.id DESC`, userID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		r, err := scanRequest(rows)
		if err != nil {
			return nil, err
		}
		if TitleNorm(r.Title) == titleNorm {
			return r, nil
		}
	}
	return nil, rows.Err()
}

// BookByTitleNormAnySeries finds any book whose normalised title matches,
// preferring a standalone book then the oldest row.
func (d *DB) BookByTitleNormAnySeries(ctx context.Context, titleNorm string) (*Book, error) {
	b, err := scanBook(d.QueryRowContext(ctx,
		bookSelect+" WHERE b.title_norm = ? ORDER BY b.series_id IS NOT NULL, b.id ASC LIMIT 1", titleNorm))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotExist
	}
	return b, err
}

// ListStandaloneWantedBooks returns monitored standalone books without a
// verified file that are still eligible for searching.
func (d *DB) ListStandaloneWantedBooks(ctx context.Context) ([]Book, error) {
	rows, err := d.QueryContext(ctx, bookSelect+`
		WHERE b.series_id IS NULL AND b.monitored = 1
		  AND b.status NOT IN ('unmonitored','imported')
		  AND NOT EXISTS (SELECT 1 FROM files f WHERE f.book_id = b.id AND f.verified = 1)
		ORDER BY b.id ASC`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Book{}
	for rows.Next() {
		b, err := scanBook(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, *b)
	}
	return out, rows.Err()
}

// BookHasVerifiedFile reports whether a book has a verified file row.
func (d *DB) BookHasVerifiedFile(ctx context.Context, bookID int64) (bool, error) {
	var n int
	if err := d.QueryRowContext(ctx,
		`SELECT COUNT(*) FROM files WHERE book_id = ? AND verified = 1`, bookID).Scan(&n); err != nil {
		return false, err
	}
	return n > 0, nil
}

// BookHasActiveQueue reports whether a book has an in-flight queue row.
func (d *DB) BookHasActiveQueue(ctx context.Context, bookID int64) (bool, error) {
	var n int
	if err := d.QueryRowContext(ctx,
		`SELECT COUNT(*) FROM queue WHERE book_id = ? AND status IN ('pending','queued','searching','downloading','importing')`,
		bookID).Scan(&n); err != nil {
		return false, err
	}
	return n > 0, nil
}

const reconcileAvailableSQL = `status='available', updated_at=? WHERE status IN ('approved','searching')
 AND book_id IS NOT NULL
 AND (EXISTS (SELECT 1 FROM files f WHERE f.book_id = requests.book_id AND f.verified = 1)
      OR EXISTS (SELECT 1 FROM books b WHERE b.id = requests.book_id AND b.status = 'imported'))`

const reconcileSearchingSQL = `status='searching', updated_at=? WHERE status='approved'
 AND book_id IS NOT NULL
 AND (EXISTS (SELECT 1 FROM books b WHERE b.id = requests.book_id AND b.status IN ('searching','grabbed'))
      OR EXISTS (SELECT 1 FROM queue q WHERE q.book_id = requests.book_id
                 AND q.status IN ('pending','queued','searching','downloading','importing')))`

// ReconcileRequestsForBook advances request statuses tied to one book.
func (d *DB) ReconcileRequestsForBook(ctx context.Context, bookID int64) error {
	now := Now()
	if _, err := d.ExecContext(ctx,
		`UPDATE requests SET `+reconcileAvailableSQL+` AND book_id = ?`, now, bookID); err != nil {
		return err
	}
	_, err := d.ExecContext(ctx,
		`UPDATE requests SET `+reconcileSearchingSQL+` AND book_id = ?`, now, bookID)
	return err
}

// ReconcileRequests advances request statuses for every linked book.
func (d *DB) ReconcileRequests(ctx context.Context) error {
	now := Now()
	if _, err := d.ExecContext(ctx, `UPDATE requests SET `+reconcileAvailableSQL, now); err != nil {
		return err
	}
	_, err := d.ExecContext(ctx, `UPDATE requests SET `+reconcileSearchingSQL, now)
	return err
}

// EnsureUserForIdentity resolves/finds a users row for a non-session identity
// (API key logins have no user_id). Newly created rows have no password hash so
// they cannot be used for interactive login.
func (d *DB) EnsureUserForIdentity(ctx context.Context, username, role string) (*User, error) {
	if u, err := d.GetUserByName(ctx, username); err == nil {
		return u, nil
	}
	if role != "admin" && role != "user" {
		role = "user"
	}
	u := &User{Username: username, Role: role, AuthSource: "local"}
	if err := d.CreateUser(ctx, u); err != nil {
		if existing, gerr := d.GetUserByName(ctx, username); gerr == nil {
			return existing, nil
		}
		return nil, err
	}
	return u, nil
}
