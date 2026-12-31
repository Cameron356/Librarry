package store

import (
	"context"
	"database/sql"
	"errors"
	"strings"
)

// BlocklistEntry mirrors the blocklist table.
type BlocklistEntry struct {
	ID        int64  `json:"id"`
	BookID    *int64 `json:"book_id"`
	SeriesID  *int64 `json:"series_id"`
	Title     string `json:"title"`
	TitleNorm string `json:"title_norm"`
	Hash      string `json:"hash"`
	Source    string `json:"source"`
	IndexerID *int64 `json:"indexer_id"`
	Reason    string `json:"reason"`
	Message   string `json:"message"`
	CreatedAt string `json:"created_at"`
}

// BlocklistFilter filters BlocklistList.
type BlocklistFilter struct {
	BookID    *int64
	Hash      string
	TitleNorm string
	Limit     int
	Offset    int
}

const blocklistSelect = `SELECT id, book_id, series_id, title, title_norm, hash, source, indexer_id,
 reason, message, created_at FROM blocklist`

func scanBlocklist(row interface{ Scan(...any) error }) (*BlocklistEntry, error) {
	var b BlocklistEntry
	var bookID, seriesID, indexerID sql.NullInt64
	if err := row.Scan(&b.ID, &bookID, &seriesID, &b.Title, &b.TitleNorm, &b.Hash, &b.Source,
		&indexerID, &b.Reason, &b.Message, &b.CreatedAt); err != nil {
		return nil, err
	}
	b.BookID, b.SeriesID, b.IndexerID = nip(bookID), nip(seriesID), nip(indexerID)
	return &b, nil
}

// BlocklistList returns filtered blocklist rows plus total.
func (d *DB) BlocklistList(ctx context.Context, f BlocklistFilter) ([]BlocklistEntry, int64, error) {
	where := []string{"1=1"}
	args := []any{}
	if f.BookID != nil {
		where = append(where, "book_id = ?")
		args = append(args, *f.BookID)
	}
	if f.Hash != "" {
		where = append(where, "lower(hash) = ?")
		args = append(args, strings.ToLower(f.Hash))
	}
	if f.TitleNorm != "" {
		where = append(where, "title_norm = ?")
		args = append(args, f.TitleNorm)
	}
	whereSQL := strings.Join(where, " AND ")
	var total int64
	if err := d.QueryRowContext(ctx, "SELECT COUNT(*) FROM blocklist WHERE "+whereSQL, args...).Scan(&total); err != nil {
		return nil, 0, err
	}
	limit := f.Limit
	if limit <= 0 {
		limit = 50
	}
	rows, err := d.QueryContext(ctx,
		blocklistSelect+" WHERE "+whereSQL+" ORDER BY created_at DESC, id DESC LIMIT ? OFFSET ?",
		append(args, limit, f.Offset)...)
	if err != nil {
		return nil, 0, err
	}
	defer rows.Close()
	out := []BlocklistEntry{}
	for rows.Next() {
		b, err := scanBlocklist(rows)
		if err != nil {
			return nil, 0, err
		}
		out = append(out, *b)
	}
	return out, total, rows.Err()
}

// GetBlocklistEntry fetches one blocklist row.
func (d *DB) GetBlocklistEntry(ctx context.Context, id int64) (*BlocklistEntry, error) {
	b, err := scanBlocklist(d.QueryRowContext(ctx, blocklistSelect+" WHERE id = ?", id))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotExist
	}
	return b, err
}

// BlocklistDelete removes a blocklist row.
func (d *DB) BlocklistDelete(ctx context.Context, id int64) error {
	res, err := d.ExecContext(ctx, `DELETE FROM blocklist WHERE id = ?`, id)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotExist
	}
	return nil
}

// BlocklistAddEntry inserts a blocklist entry with all fields, normalising
// title_norm and lowercasing the hash. Duplicate hashes are a no-op.
func (d *DB) BlocklistAddEntry(ctx context.Context, e *BlocklistEntry) error {
	if e.TitleNorm == "" {
		e.TitleNorm = TitleNorm(e.Title)
	}
	e.Hash = strings.ToLower(strings.TrimSpace(e.Hash))
	now := Now()
	res, err := d.ExecContext(ctx,
		`INSERT INTO blocklist(book_id, series_id, title, title_norm, hash, source, indexer_id, reason, message, created_at)
		 VALUES(?,?,?,?,?,?,?,?,?,?) ON CONFLICT(hash) WHERE hash <> '' DO NOTHING`,
		npAny(e.BookID), npAny(e.SeriesID), e.Title, e.TitleNorm, e.Hash, e.Source,
		npAny(e.IndexerID), e.Reason, e.Message, now)
	if err != nil {
		return err
	}
	if id, err := res.LastInsertId(); err == nil {
		e.ID = id
	}
	if e.CreatedAt == "" {
		e.CreatedAt = now
	}
	return nil
}

// BlocklistMatch reports whether a blocklist row matches the given hash
// (case-insensitive) or title_norm. Title matching is scoped to the book when
// bookID is non-nil (row must belong to that book or be global book_id IS NULL).
func (d *DB) BlocklistMatch(ctx context.Context, bookID *int64, hash, titleNorm string) (bool, error) {
	hash = strings.ToLower(strings.TrimSpace(hash))
	titleNorm = strings.TrimSpace(titleNorm)
	if hash == "" && titleNorm == "" {
		return false, nil
	}
	clauses := []string{}
	args := []any{}
	if hash != "" {
		clauses = append(clauses, "lower(hash) = ?")
		args = append(args, hash)
	}
	if titleNorm != "" {
		if bookID != nil {
			clauses = append(clauses, "(title_norm = ? AND (book_id = ? OR book_id IS NULL))")
			args = append(args, titleNorm, *bookID)
		} else {
			clauses = append(clauses, "(title_norm = ? AND book_id IS NULL)")
			args = append(args, titleNorm)
		}
	}
	var n int
	q := "SELECT COUNT(*) FROM blocklist WHERE " + strings.Join(clauses, " OR ")
	if err := d.QueryRowContext(ctx, q, args...).Scan(&n); err != nil {
		return false, err
	}
	return n > 0, nil
}
