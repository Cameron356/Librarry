package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"
)

// Series mirrors the series table plus derived counts.
type Series struct {
	ID                 int64    `json:"id"`
	Name               string   `json:"name"`
	NameNorm           string   `json:"-"`
	AuthorID           *int64   `json:"author_id,omitempty"`
	Author             string   `json:"author"`
	Monitored          bool     `json:"monitored"`
	LastNum            *int64   `json:"last_num"`
	MatchTokens        string   `json:"-"`
	Match              []string `json:"match"`
	Query              string   `json:"query"`
	Status             string   `json:"status"`
	MetaRef            string   `json:"meta_ref"`
	HardcoverID        *int64   `json:"hardcover_id,omitempty"`
	IsCompleted        bool     `json:"is_completed"`
	LibraryRelpath     string   `json:"library_relpath"`
	KavitaSeriesID     *int64   `json:"kavita_series_id,omitempty"`
	KavitaLibraryID    *int64   `json:"kavita_library_id,omitempty"`
	KavitaVolumeCount  int      `json:"kavita_volume_count"`
	Sources            []string `json:"sources"`
	LastRefreshedAt    *string  `json:"last_refreshed_at"`
	AddedAt            string   `json:"added_at"`
	UpdatedAt          string   `json:"updated_at"`
	BookCount          int      `json:"book_count"`
	OwnedCount         int      `json:"owned_count"`
	MissingCount       int      `json:"missing_count"`
	MatchTokensRawNull bool     `json:"-"`
	// BookID is a transient job-scope marker for standalone (no-series) books;
	// it is never loaded from or persisted to the series table.
	BookID *int64 `json:"-"`
}

// SeriesFilter filters ListSeries.
type SeriesFilter struct {
	Monitored *bool
	Query     string
	AuthorID  *int64
	Status    string
	Sort      string
	Order     string
	Limit     int
	Offset    int
}

const seriesSelect = `SELECT s.id, s.name, s.name_norm, s.author_id, s.author, s.monitored, s.last_num,
 s.match_tokens, s.query, s.status, s.meta_ref, s.library_relpath, s.kavita_series_id,
 s.kavita_library_id, s.kavita_volume_count, s.sources, s.last_refreshed_at, s.added_at, s.updated_at,
 s.hardcover_id, s.is_completed,
 (SELECT COUNT(*) FROM books b WHERE b.series_id = s.id) AS book_count,
 (SELECT COUNT(*) FROM books b WHERE b.series_id = s.id AND EXISTS (SELECT 1 FROM files f WHERE f.book_id = b.id AND f.verified = 1)) AS owned_count,
 (SELECT COUNT(*) FROM books b WHERE b.series_id = s.id AND b.monitored = 1 AND b.status <> 'unmonitored' AND NOT EXISTS (SELECT 1 FROM files f WHERE f.book_id = b.id AND f.verified = 1)) AS missing_count
 FROM series s`

func scanSeriesFull(row interface{ Scan(...any) error }) (*Series, error) {
	var s Series
	var authorID, lastNum, ksID, klID, hcID sql.NullInt64
	var lastRef sql.NullString
	var monitored, isCompleted int
	var sources string
	if err := row.Scan(&s.ID, &s.Name, &s.NameNorm, &authorID, &s.Author, &monitored, &lastNum,
		&s.MatchTokens, &s.Query, &s.Status, &s.MetaRef, &s.LibraryRelpath, &ksID, &klID,
		&s.KavitaVolumeCount, &sources, &lastRef, &s.AddedAt, &s.UpdatedAt, &hcID, &isCompleted,
		&s.BookCount, &s.OwnedCount, &s.MissingCount); err != nil {
		return nil, err
	}
	s.Monitored = monitored != 0
	s.HardcoverID = nip(hcID)
	s.IsCompleted = isCompleted != 0
	s.AuthorID = nip(authorID)
	s.LastNum = nip(lastNum)
	s.KavitaSeriesID = nip(ksID)
	s.KavitaLibraryID = nip(klID)
	s.LastRefreshedAt = nsp(lastRef)
	s.Match = decodeStrings(s.MatchTokens)
	s.Sources = decodeStrings(sources)
	return &s, nil
}

func decodeStrings(raw string) []string {
	out := []string{}
	if raw == "" {
		return out
	}
	if err := json.Unmarshal([]byte(raw), &out); err != nil {
		return []string{}
	}
	if out == nil {
		out = []string{}
	}
	return out
}

// EncodeStrings marshals a string slice to JSON (empty -> "[]").
func EncodeStrings(v []string) string {
	if v == nil {
		v = []string{}
	}
	b, _ := json.Marshal(v)
	return string(b)
}

// UnionSources merges provenance flags sorted and deduped.
func UnionSources(cur, add []string) []string {
	set := map[string]bool{}
	for _, s := range cur {
		if s != "" {
			set[s] = true
		}
	}
	for _, s := range add {
		if s != "" {
			set[s] = true
		}
	}
	out := make([]string, 0, len(set))
	for k := range set {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

// ListSeries returns a filtered, sorted page of series and the total count.
func (d *DB) ListSeries(ctx context.Context, f SeriesFilter) ([]Series, int64, error) {
	where := []string{"1=1"}
	args := []any{}
	if f.Monitored != nil {
		where = append(where, "s.monitored = ?")
		args = append(args, boolInt(*f.Monitored))
	}
	if f.Query != "" {
		q := "%" + strings.ToLower(f.Query) + "%"
		where = append(where, "(LOWER(s.name) LIKE ? OR LOWER(s.author) LIKE ?)")
		args = append(args, q, q)
	}
	if f.AuthorID != nil {
		where = append(where, "s.author_id = ?")
		args = append(args, *f.AuthorID)
	}
	if f.Status != "" {
		where = append(where, "s.status = ?")
		args = append(args, f.Status)
	}
	whereSQL := strings.Join(where, " AND ")
	var total int64
	if err := d.QueryRowContext(ctx, "SELECT COUNT(*) FROM series s WHERE "+whereSQL, args...).Scan(&total); err != nil {
		return nil, 0, err
	}
	sortCol := "s.name"
	switch f.Sort {
	case "added_at":
		sortCol = "s.added_at"
	case "last_num":
		sortCol = "s.last_num"
	case "name", "":
		sortCol = "s.name"
	default:
		sortCol = "s.name"
	}
	order := "ASC"
	if strings.EqualFold(f.Order, "desc") {
		order = "DESC"
	}
	limit := f.Limit
	if limit <= 0 {
		limit = 50
	}
	q := seriesSelect + " WHERE " + whereSQL + fmt.Sprintf(" ORDER BY %s COLLATE NOCASE %s, s.id ASC LIMIT ? OFFSET ?", sortCol, order)
	args = append(args, limit, f.Offset)
	rows, err := d.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, 0, err
	}
	defer rows.Close()
	out := []Series{}
	for rows.Next() {
		s, err := scanSeriesFull(rows)
		if err != nil {
			return nil, 0, err
		}
		out = append(out, *s)
	}
	if err := rows.Err(); err != nil {
		return nil, 0, err
	}
	return out, total, nil
}

// GetSeries fetches one series by id (ErrNotExist if missing).
func (d *DB) GetSeries(ctx context.Context, id int64) (*Series, error) {
	row := d.QueryRowContext(ctx, seriesSelect+" WHERE s.id = ?", id)
	s, err := scanSeriesFull(row)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotExist
	}
	if err != nil {
		return nil, err
	}
	return s, nil
}

// SeriesByNorm fetches a series by normalised name.
func (d *DB) SeriesByNorm(ctx context.Context, nn string) (*Series, error) {
	nn = NormName(nn)
	row := d.QueryRowContext(ctx, seriesSelect+" WHERE s.name_norm = ?", nn)
	s, err := scanSeriesFull(row)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotExist
	}
	if err != nil {
		return nil, err
	}
	return s, nil
}

// CreateSeries inserts a series row and fills ID.
func (d *DB) CreateSeries(ctx context.Context, s *Series) error {
	if s.NameNorm == "" {
		s.NameNorm = NormName(s.Name)
	}
	now := Now()
	if s.Status == "" {
		s.Status = "continuing"
	}
	if s.MatchTokens == "" {
		s.MatchTokens = EncodeStrings(s.Match)
	}
	if s.Sources == nil {
		s.Sources = []string{}
	}
	res, err := d.ExecContext(ctx,
		`INSERT INTO series(name, name_norm, author_id, author, monitored, last_num, match_tokens, query,
		 status, meta_ref, library_relpath, kavita_series_id, kavita_library_id, kavita_volume_count,
		 sources, last_refreshed_at, added_at, updated_at, hardcover_id, is_completed)
		 VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`,
		s.Name, s.NameNorm, npAny(s.AuthorID), s.Author, boolInt(s.Monitored), npAny(s.LastNum),
		s.MatchTokens, s.Query, s.Status, s.MetaRef, s.LibraryRelpath, npAny(s.KavitaSeriesID),
		npAny(s.KavitaLibraryID), s.KavitaVolumeCount, EncodeStrings(s.Sources),
		spAny(s.LastRefreshedAt), now, now, npAny(s.HardcoverID), boolInt(s.IsCompleted))
	if err != nil {
		return err
	}
	id, _ := res.LastInsertId()
	s.ID = id
	s.AddedAt = now
	s.UpdatedAt = now
	return nil
}

// UpdateSeries writes the editable columns of a series row.
func (d *DB) UpdateSeries(ctx context.Context, s *Series) error {
	if s.NameNorm == "" {
		s.NameNorm = NormName(s.Name)
	}
	if s.MatchTokens == "" {
		s.MatchTokens = EncodeStrings(s.Match)
	}
	now := Now()
	_, err := d.ExecContext(ctx,
		`UPDATE series SET name=?, name_norm=?, author_id=?, author=?, monitored=?, last_num=?,
		 match_tokens=?, query=?, status=?, meta_ref=?, library_relpath=?, kavita_series_id=?,
		 kavita_library_id=?, kavita_volume_count=?, sources=?, last_refreshed_at=?, updated_at=?,
		 hardcover_id=?, is_completed=?
		 WHERE id=?`,
		s.Name, s.NameNorm, npAny(s.AuthorID), s.Author, boolInt(s.Monitored), npAny(s.LastNum),
		s.MatchTokens, s.Query, s.Status, s.MetaRef, s.LibraryRelpath, npAny(s.KavitaSeriesID),
		npAny(s.KavitaLibraryID), s.KavitaVolumeCount, EncodeStrings(s.Sources),
		spAny(s.LastRefreshedAt), now, npAny(s.HardcoverID), boolInt(s.IsCompleted), s.ID)
	if err != nil {
		return err
	}
	s.UpdatedAt = now
	return nil
}

// DeleteSeries removes a series row (books cascade).
func (d *DB) DeleteSeries(ctx context.Context, id int64) error {
	res, err := d.ExecContext(ctx, `DELETE FROM series WHERE id = ?`, id)
	if err != nil {
		return err
	}
	n, _ := res.RowsAffected()
	if n == 0 {
		return ErrNotExist
	}
	return nil
}

// SeriesTrackedCounts returns queue and history row counts tied to a series.
func (d *DB) SeriesTrackedCounts(ctx context.Context, id int64) (queueN, historyN int64, err error) {
	if err = d.QueryRowContext(ctx, `SELECT COUNT(*) FROM queue WHERE series_id = ? OR book_id IN (SELECT id FROM books WHERE series_id = ?)`, id, id).Scan(&queueN); err != nil {
		return
	}
	if err = d.QueryRowContext(ctx, `SELECT COUNT(*) FROM history WHERE series_id = ? OR book_id IN (SELECT id FROM books WHERE series_id = ?)`, id, id).Scan(&historyN); err != nil {
		return
	}
	return
}

// CascadeDeleteSeries removes series, books (by FK cascade), and orphaned queue/history rows.
func (d *DB) CascadeDeleteSeries(ctx context.Context, id int64) error {
	return d.Tx(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, `DELETE FROM queue WHERE series_id = ? OR book_id IN (SELECT id FROM books WHERE series_id = ?)`, id, id); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `DELETE FROM history WHERE series_id = ? OR book_id IN (SELECT id FROM books WHERE series_id = ?)`, id, id); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `DELETE FROM books WHERE series_id = ?`, id); err != nil {
			return err
		}
		res, err := tx.ExecContext(ctx, `DELETE FROM series WHERE id = ?`, id)
		if err != nil {
			return err
		}
		if n, _ := res.RowsAffected(); n == 0 {
			return ErrNotExist
		}
		return nil
	})
}

// EnsureAuthor finds or creates an author row by NormalizeAuthor(name).
func (d *DB) EnsureAuthor(ctx context.Context, raw string) (int64, string, error) {
	name := NormalizeAuthor(raw)
	nn := NormName(name)
	var id int64
	err := d.QueryRowContext(ctx, `SELECT id FROM authors WHERE name_norm = ?`, nn).Scan(&id)
	if err == nil {
		return id, name, nil
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return 0, "", err
	}
	now := Now()
	res, err := d.ExecContext(ctx,
		`INSERT INTO authors(name, name_norm, created_at, updated_at) VALUES(?,?,?,?)
		 ON CONFLICT(name_norm) DO NOTHING`, name, nn, now, now)
	if err != nil {
		return 0, "", err
	}
	if id, _ = res.LastInsertId(); id == 0 {
		if err := d.QueryRowContext(ctx, `SELECT id FROM authors WHERE name_norm = ?`, nn).Scan(&id); err != nil {
			return 0, "", err
		}
	}
	return id, name, nil
}
