package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"strings"
)

// Loan mirrors the loans table (phase 3b lifecycle columns).
type Loan struct {
	ID              int64   `json:"id"`
	CredentialID    *int64  `json:"credential_id"`
	BookID          *int64  `json:"book_id"`
	Source          string  `json:"source"`
	LibraryKey      string  `json:"library_key"`
	CardID          string  `json:"card_id"`
	TitleID         string  `json:"title_id"`
	ExternalID      string  `json:"external_id"`
	Title           string  `json:"title"`
	Author          string  `json:"author"`
	Series          string  `json:"series"`
	Format          string  `json:"format"`
	FormatRequested string  `json:"format_requested"`
	State           string  `json:"state"`
	BorrowedAt      string  `json:"borrowed_at"`
	ExpiresAt       *string `json:"expires_at"`
	ReturnedAt      *string `json:"returned_at"`
	ImportedAt      *string `json:"imported_at"`
	AutoReturn      bool    `json:"auto_return"`
	RenewedCount    int     `json:"renewed_count"`
	HoldID          string  `json:"hold_id"`
	LastError       string  `json:"last_error"`
	Attempts        int     `json:"attempts"`
	Data            string  `json:"-"`
	DataJSON        any     `json:"data"`
	CreatedAt       string  `json:"-"`
	UpdatedAt       string  `json:"-"`
}

const loanSelect = `SELECT id, credential_id, book_id, source, library_key, card_id, title_id,
 external_id, title, author, series, format, format_requested, state, borrowed_at, expires_at,
 returned_at, imported_at, auto_return, renewed_count, hold_id, last_error, attempts, data,
 created_at, updated_at FROM loans`

func scanLoan(row interface{ Scan(...any) error }) (*Loan, error) {
	var l Loan
	var credID, bookID sql.NullInt64
	var expires, returned, imported sql.NullString
	var auto int
	if err := row.Scan(&l.ID, &credID, &bookID, &l.Source, &l.LibraryKey, &l.CardID, &l.TitleID,
		&l.ExternalID, &l.Title, &l.Author, &l.Series, &l.Format, &l.FormatRequested, &l.State,
		&l.BorrowedAt, &expires, &returned, &imported, &auto, &l.RenewedCount, &l.HoldID,
		&l.LastError, &l.Attempts, &l.Data, &l.CreatedAt, &l.UpdatedAt); err != nil {
		return nil, err
	}
	l.CredentialID, l.BookID = nip(credID), nip(bookID)
	l.ExpiresAt, l.ReturnedAt, l.ImportedAt = nsp(expires), nsp(returned), nsp(imported)
	l.AutoReturn = auto != 0
	if l.Data == "" {
		l.Data = "{}"
	}
	l.DataJSON = jsonOrObject(l.Data)
	return &l, nil
}

func jsonOrObject(raw string) any {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return map[string]any{}
	}
	var v any
	if err := json.Unmarshal([]byte(raw), &v); err != nil {
		return map[string]any{}
	}
	return v
}

// LoanFilter filters ListLoans.
type LoanFilter struct {
	State        string
	Source       string
	CredentialID *int64
	BookID       *int64
	DueBefore    string
	Limit        int
	Offset       int
}

// ListLoans returns loans filtered, newest first, plus total.
func (d *DB) ListLoans(ctx context.Context, f LoanFilter) ([]Loan, int64, error) {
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
	if f.BookID != nil {
		where = append(where, "book_id = ?")
		args = append(args, *f.BookID)
	}
	if f.DueBefore != "" {
		where = append(where, "expires_at IS NOT NULL AND expires_at <= ?")
		args = append(args, f.DueBefore)
	}
	whereSQL := strings.Join(where, " AND ")
	var total int64
	if err := d.QueryRowContext(ctx, "SELECT COUNT(*) FROM loans WHERE "+whereSQL, args...).Scan(&total); err != nil {
		return nil, 0, err
	}
	limit := f.Limit
	if limit <= 0 {
		limit = 50
	}
	rows, err := d.QueryContext(ctx,
		loanSelect+" WHERE "+whereSQL+" ORDER BY id DESC LIMIT ? OFFSET ?",
		append(args, limit, f.Offset)...)
	if err != nil {
		return nil, 0, err
	}
	defer rows.Close()
	out := []Loan{}
	for rows.Next() {
		l, err := scanLoan(rows)
		if err != nil {
			return nil, 0, err
		}
		out = append(out, *l)
	}
	return out, total, rows.Err()
}

// GetLoan fetches one loan.
func (d *DB) GetLoan(ctx context.Context, id int64) (*Loan, error) {
	l, err := scanLoan(d.QueryRowContext(ctx, loanSelect+" WHERE id = ?", id))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotExist
	}
	return l, err
}

func loanDefaults(l *Loan) {
	if l.Format == "" {
		l.Format = "epub"
	}
	if l.State == "" {
		l.State = "active"
	}
	if l.Data == "" {
		l.Data = "{}"
	}
	if l.BorrowedAt == "" {
		l.BorrowedAt = Now()
	}
}

// CreateLoan inserts a loan. A duplicate active (credential, source, title_id)
// surfaces the unique constraint error.
func (d *DB) CreateLoan(ctx context.Context, l *Loan) error {
	loanDefaults(l)
	now := Now()
	res, err := d.ExecContext(ctx,
		`INSERT INTO loans(credential_id, book_id, source, library_key, card_id, title_id, external_id,
		 title, author, series, format, format_requested, state, borrowed_at, expires_at, returned_at,
		 imported_at, auto_return, renewed_count, hold_id, last_error, attempts, data, created_at, updated_at)
		 VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`,
		npAny(l.CredentialID), npAny(l.BookID), l.Source, l.LibraryKey, l.CardID, l.TitleID,
		l.ExternalID, l.Title, l.Author, l.Series, l.Format, l.FormatRequested, l.State,
		l.BorrowedAt, spAny(l.ExpiresAt), spAny(l.ReturnedAt), spAny(l.ImportedAt),
		boolInt(l.AutoReturn), l.RenewedCount, l.HoldID, l.LastError, l.Attempts, l.Data, now, now)
	if err != nil {
		return err
	}
	l.ID, _ = res.LastInsertId()
	l.CreatedAt, l.UpdatedAt = now, now
	return nil
}

// UpdateLoan writes a loan row.
func (d *DB) UpdateLoan(ctx context.Context, l *Loan) error {
	loanDefaults(l)
	now := Now()
	_, err := d.ExecContext(ctx,
		`UPDATE loans SET credential_id=?, book_id=?, source=?, library_key=?, card_id=?, title_id=?,
		 external_id=?, title=?, author=?, series=?, format=?, format_requested=?, state=?,
		 borrowed_at=?, expires_at=?, returned_at=?, imported_at=?, auto_return=?, renewed_count=?,
		 hold_id=?, last_error=?, attempts=?, data=?, updated_at=? WHERE id=?`,
		npAny(l.CredentialID), npAny(l.BookID), l.Source, l.LibraryKey, l.CardID, l.TitleID,
		l.ExternalID, l.Title, l.Author, l.Series, l.Format, l.FormatRequested, l.State,
		l.BorrowedAt, spAny(l.ExpiresAt), spAny(l.ReturnedAt), spAny(l.ImportedAt),
		boolInt(l.AutoReturn), l.RenewedCount, l.HoldID, l.LastError, l.Attempts, l.Data, now, l.ID)
	if err != nil {
		return err
	}
	l.UpdatedAt = now
	return nil
}

// DeleteLoan removes a loan row.
func (d *DB) DeleteLoan(ctx context.Context, id int64) error {
	res, err := d.ExecContext(ctx, `DELETE FROM loans WHERE id = ?`, id)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotExist
	}
	return nil
}

// ActiveLoans returns all state='active' loans.
func (d *DB) ActiveLoans(ctx context.Context) ([]Loan, error) {
	out, _, err := d.ListLoans(ctx, LoanFilter{State: "active", Limit: 100000})
	return out, err
}

// LoansDueBefore returns active loans whose expires_at <= ts.
func (d *DB) LoansDueBefore(ctx context.Context, ts string) ([]Loan, error) {
	out, _, err := d.ListLoans(ctx, LoanFilter{State: "active", DueBefore: ts, Limit: 100000})
	return out, err
}

// ActiveLoanByTitle finds an active loan for (credential, source, title_id).
func (d *DB) ActiveLoanByTitle(ctx context.Context, credID int64, source, titleID string) (*Loan, error) {
	if titleID == "" {
		return nil, ErrNotExist
	}
	l, err := scanLoan(d.QueryRowContext(ctx,
		loanSelect+` WHERE state='active' AND credential_id=? AND source=? AND title_id=? LIMIT 1`,
		credID, source, titleID))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotExist
	}
	return l, err
}
