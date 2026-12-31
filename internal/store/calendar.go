package store

import (
	"context"
	"database/sql"
	"strings"
)

// CalendarItem is one wanted/missing volume in a monitored series.
type CalendarItem struct {
	BookID         int64    `json:"book_id"`
	SeriesID       int64    `json:"series_id"`
	Series         string   `json:"series"`
	SeriesIndex    *float64 `json:"series_index"`
	SeriesIndexRaw string   `json:"series_index_raw"`
	Title          string   `json:"title"`
	Author         string   `json:"author"`
	Status         string   `json:"status"`
	Sources        []string `json:"sources"`
	AddedAt        string   `json:"added_at"`
}

// CalendarFilter filters ListCalendar.
type CalendarFilter struct {
	SeriesID *int64
	Query    string
	Limit    int
	Offset   int
}

// ListCalendar returns new/missing volumes of monitored series, newest first.
func (d *DB) ListCalendar(ctx context.Context, f CalendarFilter) ([]CalendarItem, int64, error) {
	where := []string{
		"s.monitored = 1",
		"b.monitored = 1",
		"b.status IN ('wanted','missing')",
		"NOT EXISTS (SELECT 1 FROM files f WHERE f.book_id = b.id AND f.verified = 1)",
	}
	args := []any{}
	if f.SeriesID != nil {
		where = append(where, "b.series_id = ?")
		args = append(args, *f.SeriesID)
	}
	if q := strings.TrimSpace(f.Query); q != "" {
		like := "%" + strings.ToLower(q) + "%"
		where = append(where, "(LOWER(s.name) LIKE ? OR LOWER(b.title) LIKE ?)")
		args = append(args, like, like)
	}
	whereSQL := strings.Join(where, " AND ")
	var total int64
	if err := d.QueryRowContext(ctx,
		`SELECT COUNT(*) FROM books b JOIN series s ON s.id = b.series_id WHERE `+whereSQL, args...).Scan(&total); err != nil {
		return nil, 0, err
	}
	limit := f.Limit
	if limit <= 0 {
		limit = 50
	}
	rows, err := d.QueryContext(ctx,
		`SELECT b.id, b.series_id, s.name, b.series_index, b.series_index_raw, b.title, b.author,
		 b.status, b.sources, b.added_at FROM books b JOIN series s ON s.id = b.series_id
		 WHERE `+whereSQL+` ORDER BY b.added_at DESC, b.id DESC LIMIT ? OFFSET ?`,
		append(args, limit, f.Offset)...)
	if err != nil {
		return nil, 0, err
	}
	defer rows.Close()
	out := []CalendarItem{}
	for rows.Next() {
		var it CalendarItem
		var si sql.NullFloat64
		var sources string
		if err := rows.Scan(&it.BookID, &it.SeriesID, &it.Series, &si, &it.SeriesIndexRaw,
			&it.Title, &it.Author, &it.Status, &sources, &it.AddedAt); err != nil {
			return nil, 0, err
		}
		it.SeriesIndex = nfp(si)
		it.Sources = decodeStrings(sources)
		out = append(out, it)
	}
	return out, total, rows.Err()
}
