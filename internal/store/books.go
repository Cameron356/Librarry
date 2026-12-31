package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
)

// Book mirrors the books table; Series is the joined series name.
type Book struct {
	ID             int64    `json:"id"`
	SeriesID       *int64   `json:"series_id"`
	Series         string   `json:"series,omitempty"`
	SeriesIndex    *float64 `json:"series_index"`
	SeriesIndexRaw string   `json:"series_index_raw"`
	Title          string   `json:"title"`
	TitleNorm      string   `json:"title_norm"`
	AuthorID       *int64   `json:"author_id,omitempty"`
	Author         string   `json:"author"`
	Year           *int64   `json:"year"`
	ISBN           string   `json:"isbn"`
	Language       string   `json:"language"`
	Monitored      bool     `json:"monitored"`
	Status         string   `json:"status"`
	MetaRef        string   `json:"meta_ref"`
	CoverURL       string   `json:"cover_url,omitempty"`
	Description    string   `json:"description,omitempty"`
	Sources        []string `json:"sources"`
	AddedAt        string   `json:"added_at"`
	UpdatedAt      string   `json:"updated_at"`
}

// BookFilter filters ListBooks.
type BookFilter struct {
	SeriesID  *int64
	Monitored *bool
	Status    string
	Query     string
	HasFile   *bool
	Limit     int
	Offset    int
}

const bookSelect = `SELECT b.id, b.series_id, COALESCE(s.name,''), b.series_index, b.series_index_raw,
 b.title, b.title_norm, b.author_id, b.author, b.year, b.isbn, b.language, b.monitored, b.status,
 b.meta_ref, b.cover_url, b.description, b.sources, b.added_at, b.updated_at
 FROM books b LEFT JOIN series s ON s.id = b.series_id`

func scanBook(row interface{ Scan(...any) error }) (*Book, error) {
	var b Book
	var seriesID, authorID, year sql.NullInt64
	var seriesIndex sql.NullFloat64
	var monitored int
	var sources string
	if err := row.Scan(&b.ID, &seriesID, &b.Series, &seriesIndex, &b.SeriesIndexRaw,
		&b.Title, &b.TitleNorm, &authorID, &b.Author, &year, &b.ISBN, &b.Language, &monitored,
		&b.Status, &b.MetaRef, &b.CoverURL, &b.Description, &sources, &b.AddedAt, &b.UpdatedAt); err != nil {
		return nil, err
	}
	b.SeriesID = nip(seriesID)
	b.SeriesIndex = nfp(seriesIndex)
	b.AuthorID = nip(authorID)
	b.Year = nip(year)
	b.Monitored = monitored != 0
	b.Sources = decodeStrings(sources)
	return &b, nil
}

// ListBooks returns a filtered page of books plus total count.
func (d *DB) ListBooks(ctx context.Context, f BookFilter) ([]Book, int64, error) {
	where := []string{"1=1"}
	args := []any{}
	if f.SeriesID != nil {
		where = append(where, "b.series_id = ?")
		args = append(args, *f.SeriesID)
	}
	if f.Monitored != nil {
		where = append(where, "b.monitored = ?")
		args = append(args, boolInt(*f.Monitored))
	}
	if f.Status != "" {
		where = append(where, "b.status = ?")
		args = append(args, f.Status)
	}
	if f.Query != "" {
		q := "%" + strings.ToLower(f.Query) + "%"
		where = append(where, "(LOWER(b.title) LIKE ? OR LOWER(b.author) LIKE ? OR LOWER(COALESCE(s.name,'')) LIKE ?)")
		args = append(args, q, q, q)
	}
	if f.HasFile != nil {
		if *f.HasFile {
			where = append(where, "EXISTS (SELECT 1 FROM files f WHERE f.book_id = b.id AND f.verified = 1)")
		} else {
			where = append(where, "NOT EXISTS (SELECT 1 FROM files f WHERE f.book_id = b.id AND f.verified = 1)")
		}
	}
	whereSQL := strings.Join(where, " AND ")
	var total int64
	if err := d.QueryRowContext(ctx,
		"SELECT COUNT(*) FROM books b LEFT JOIN series s ON s.id = b.series_id WHERE "+whereSQL, args...).Scan(&total); err != nil {
		return nil, 0, err
	}
	limit := f.Limit
	if limit <= 0 {
		limit = 50
	}
	q := bookSelect + " WHERE " + whereSQL + ` ORDER BY COALESCE(s.name,''), b.series_index IS NULL, b.series_index, b.title COLLATE NOCASE LIMIT ? OFFSET ?`
	args = append(args, limit, f.Offset)
	rows, err := d.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, 0, err
	}
	defer rows.Close()
	out := []Book{}
	for rows.Next() {
		b, err := scanBook(rows)
		if err != nil {
			return nil, 0, err
		}
		out = append(out, *b)
	}
	if err := rows.Err(); err != nil {
		return nil, 0, err
	}
	return out, total, nil
}

// GetBook fetches one book.
func (d *DB) GetBook(ctx context.Context, id int64) (*Book, error) {
	b, err := scanBook(d.QueryRowContext(ctx, bookSelect+" WHERE b.id = ?", id))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotExist
	}
	return b, err
}

// BookBySeriesTitle fetches a book by (series_id, title_norm).
func (d *DB) BookBySeriesTitle(ctx context.Context, seriesID *int64, titleNorm string) (*Book, error) {
	var row *sql.Row
	if seriesID == nil {
		row = d.QueryRowContext(ctx, bookSelect+" WHERE b.series_id IS NULL AND b.title_norm = ?", titleNorm)
	} else {
		row = d.QueryRowContext(ctx, bookSelect+" WHERE b.series_id = ? AND b.title_norm = ?", *seriesID, titleNorm)
	}
	b, err := scanBook(row)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotExist
	}
	return b, err
}

// CreateBook inserts a book, filling normalisers and defaults.
func (d *DB) CreateBook(ctx context.Context, b *Book) error {
	if b.TitleNorm == "" {
		b.TitleNorm = TitleNorm(b.Title)
	}
	if b.Language == "" {
		b.Language = "en"
	}
	if b.Status == "" {
		if b.Monitored {
			b.Status = "wanted"
		} else {
			b.Status = "unmonitored"
		}
	}
	if b.Author != "" && b.AuthorID == nil {
		if id, name, err := d.EnsureAuthor(ctx, b.Author); err == nil {
			b.AuthorID = &id
			b.Author = name
		}
	}
	if b.Sources == nil {
		b.Sources = []string{}
	}
	now := Now()
	res, err := d.ExecContext(ctx,
		`INSERT INTO books(series_id, series_index, series_index_raw, title, title_norm, author_id,
		 author, year, isbn, language, monitored, status, meta_ref, cover_url, description,
		 sources, added_at, updated_at)
		 VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`,
		npAny(b.SeriesID), fpAny(b.SeriesIndex), b.SeriesIndexRaw, b.Title, b.TitleNorm,
		npAny(b.AuthorID), b.Author, npAny(b.Year), b.ISBN, b.Language, boolInt(b.Monitored),
		b.Status, b.MetaRef, b.CoverURL, b.Description, EncodeStrings(b.Sources), now, now)
	if err != nil {
		return err
	}
	b.ID, _ = res.LastInsertId()
	b.AddedAt = now
	b.UpdatedAt = now
	return nil
}

// UpdateBook writes the editable columns of a book.
func (d *DB) UpdateBook(ctx context.Context, b *Book) error {
	if b.Author != "" && b.AuthorID == nil {
		if id, name, err := d.EnsureAuthor(ctx, b.Author); err == nil {
			b.AuthorID = &id
			b.Author = name
		}
	}
	now := Now()
	_, err := d.ExecContext(ctx,
		`UPDATE books SET series_id=?, series_index=?, series_index_raw=?, title=?, title_norm=?,
		 author_id=?, author=?, year=?, isbn=?, language=?, monitored=?, status=?, meta_ref=?,
		 cover_url=?, description=?, sources=?, updated_at=? WHERE id=?`,
		npAny(b.SeriesID), fpAny(b.SeriesIndex), b.SeriesIndexRaw, b.Title, b.TitleNorm,
		npAny(b.AuthorID), b.Author, npAny(b.Year), b.ISBN, b.Language, boolInt(b.Monitored),
		b.Status, b.MetaRef, b.CoverURL, b.Description, EncodeStrings(b.Sources), now, b.ID)
	if err != nil {
		return err
	}
	b.UpdatedAt = now
	return nil
}

// DeleteBook removes a book row (files/editions cascade).
func (d *DB) DeleteBook(ctx context.Context, id int64) error {
	res, err := d.ExecContext(ctx, `DELETE FROM books WHERE id = ?`, id)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotExist
	}
	return nil
}

// BookTrackedCounts returns queue and history row counts for a book.
func (d *DB) BookTrackedCounts(ctx context.Context, id int64) (queueN, historyN int64, err error) {
	if err = d.QueryRowContext(ctx, `SELECT COUNT(*) FROM queue WHERE book_id = ?`, id).Scan(&queueN); err != nil {
		return
	}
	if err = d.QueryRowContext(ctx, `SELECT COUNT(*) FROM history WHERE book_id = ?`, id).Scan(&historyN); err != nil {
		return
	}
	return
}

// CascadeDeleteBook removes a book plus its queue/history rows.
func (d *DB) CascadeDeleteBook(ctx context.Context, id int64) error {
	return d.Tx(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, `DELETE FROM queue WHERE book_id = ?`, id); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `DELETE FROM history WHERE book_id = ?`, id); err != nil {
			return err
		}
		res, err := tx.ExecContext(ctx, `DELETE FROM books WHERE id = ?`, id)
		if err != nil {
			return err
		}
		if n, _ := res.RowsAffected(); n == 0 {
			return ErrNotExist
		}
		return nil
	})
}

// File mirrors the files table.
type File struct {
	ID                int64  `json:"id"`
	BookID            int64  `json:"-"`
	Path              string `json:"path"`
	Relpath           string `json:"relpath"`
	Format            string `json:"format"`
	Size              *int64 `json:"size"`
	PageCount         *int64 `json:"page_count"`
	Sha256            string `json:"-"`
	Md5               string `json:"-"`
	Source            string `json:"-"`
	ExistsFlag        bool   `json:"exists"`
	Verified          bool   `json:"verified"`
	KavitaMediafileID *int64 `json:"kavita_mediafile_id,omitempty"`
	KavitaPages       *int64 `json:"kavita_pages,omitempty"`
	AddedAt           string `json:"-"`
	UpdatedAt         string `json:"-"`
}

const fileSelect = `SELECT id, book_id, path, relpath, format, size, page_count, sha256, md5, source,
 exists_flag, verified, kavita_mediafile_id, kavita_pages, added_at, updated_at FROM files`

func scanFile(row interface{ Scan(...any) error }) (*File, error) {
	var f File
	var size, pages, kmid, kpages sql.NullInt64
	var ex, ver int
	if err := row.Scan(&f.ID, &f.BookID, &f.Path, &f.Relpath, &f.Format, &size, &pages,
		&f.Sha256, &f.Md5, &f.Source, &ex, &ver, &kmid, &kpages, &f.AddedAt, &f.UpdatedAt); err != nil {
		return nil, err
	}
	f.Size = nip(size)
	f.PageCount = nip(pages)
	f.KavitaMediafileID = nip(kmid)
	f.KavitaPages = nip(kpages)
	f.ExistsFlag = ex != 0
	f.Verified = ver != 0
	return &f, nil
}

// ListFilesByBook returns files for a book.
func (d *DB) ListFilesByBook(ctx context.Context, bookID int64) ([]File, error) {
	rows, err := d.QueryContext(ctx, fileSelect+" WHERE book_id = ? ORDER BY verified DESC, id ASC", bookID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []File{}
	for rows.Next() {
		f, err := scanFile(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, *f)
	}
	return out, rows.Err()
}

// GetFileByPath looks a file up by absolute path.
func (d *DB) GetFileByPath(ctx context.Context, path string) (*File, error) {
	f, err := scanFile(d.QueryRowContext(ctx, fileSelect+" WHERE path = ?", path))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotExist
	}
	return f, err
}

// CreateFile inserts a file row.
func (d *DB) CreateFile(ctx context.Context, f *File) error {
	if f.Format == "" {
		f.Format = "epub"
	}
	now := Now()
	res, err := d.ExecContext(ctx,
		`INSERT INTO files(book_id, path, relpath, format, size, page_count, sha256, md5, source,
		 exists_flag, verified, kavita_mediafile_id, kavita_pages, added_at, updated_at)
		 VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`,
		f.BookID, f.Path, f.Relpath, f.Format, npAny(f.Size), npAny(f.PageCount), f.Sha256, f.Md5,
		f.Source, boolInt(f.ExistsFlag), boolInt(f.Verified), npAny(f.KavitaMediafileID),
		npAny(f.KavitaPages), now, now)
	if err != nil {
		return err
	}
	f.ID, _ = res.LastInsertId()
	f.AddedAt, f.UpdatedAt = now, now
	return nil
}

// UpdateFile writes the mutable columns of a file row.
func (d *DB) UpdateFile(ctx context.Context, f *File) error {
	now := Now()
	_, err := d.ExecContext(ctx,
		`UPDATE files SET book_id=?, path=?, relpath=?, format=?, size=?, page_count=?, sha256=?,
		 md5=?, source=?, exists_flag=?, verified=?, kavita_mediafile_id=?, kavita_pages=?,
		 updated_at=? WHERE id=?`,
		f.BookID, f.Path, f.Relpath, f.Format, npAny(f.Size), npAny(f.PageCount), f.Sha256, f.Md5,
		f.Source, boolInt(f.ExistsFlag), boolInt(f.Verified), npAny(f.KavitaMediafileID),
		npAny(f.KavitaPages), now, f.ID)
	if err != nil {
		return err
	}
	f.UpdatedAt = now
	return nil
}

// Edition mirrors the editions table.
type Edition struct {
	ID            int64  `json:"id"`
	BookID        int64  `json:"book_id"`
	Format        string `json:"format"`
	Title         string `json:"title"`
	ISBN13        string `json:"isbn13"`
	ISBN10        string `json:"isbn10"`
	ASIN          string `json:"asin"`
	Publisher     string `json:"publisher"`
	PublishedYear *int64 `json:"published_year"`
	Pages         *int64 `json:"pages"`
	Language      string `json:"language"`
	Source        string `json:"source"`
	SourceID      string `json:"source_id"`
	CoverURL      string `json:"cover_url"`
	CreatedAt     string `json:"created_at"`
}

// ListEditionsByBook returns editions for a book.
func (d *DB) ListEditionsByBook(ctx context.Context, bookID int64) ([]Edition, error) {
	rows, err := d.QueryContext(ctx,
		`SELECT id, book_id, format, title, isbn13, isbn10, asin, publisher, published_year, pages,
		 language, source, source_id, cover_url, created_at FROM editions WHERE book_id = ? ORDER BY id`, bookID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Edition{}
	for rows.Next() {
		var e Edition
		var py, pages sql.NullInt64
		if err := rows.Scan(&e.ID, &e.BookID, &e.Format, &e.Title, &e.ISBN13, &e.ISBN10, &e.ASIN,
			&e.Publisher, &py, &pages, &e.Language, &e.Source, &e.SourceID, &e.CoverURL, &e.CreatedAt); err != nil {
			return nil, err
		}
		e.PublishedYear, e.Pages = nip(py), nip(pages)
		out = append(out, e)
	}
	return out, rows.Err()
}

var _ = fmt.Sprintf
