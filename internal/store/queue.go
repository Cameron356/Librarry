package store

import (
	"context"
	"database/sql"
	"errors"
	"strings"
)

// QueueItem mirrors the queue table.
type QueueItem struct {
	ID                 int64    `json:"id"`
	BookID             *int64   `json:"book_id"`
	SeriesID           *int64   `json:"series_id"`
	Series             string   `json:"series"`
	Num                string   `json:"num"`
	Title              string   `json:"title"`
	Author             string   `json:"author"`
	Query              string   `json:"query,omitempty"`
	ItemKey            string   `json:"-"`
	Status             string   `json:"status"`
	Stage              string   `json:"stage"`
	FailedStage        string   `json:"failed_stage,omitempty"`
	Verified           bool     `json:"verified"`
	Reason             string   `json:"reason"`
	Source             string   `json:"source"`
	DownloadClientID   *int64   `json:"-"`
	DownloadID         string   `json:"download_id"`
	CandidateMD5       string   `json:"candidate_md5"`
	File               string   `json:"file,omitempty"`
	Ext                string   `json:"ext,omitempty"`
	Size               *int64   `json:"size"`
	Pages              *int64   `json:"pages,omitempty"`
	MediaErrors        *int64   `json:"mediaerrors,omitempty"`
	LocalPath          string   `json:"local_path,omitempty"`
	LibraryPath        string   `json:"library_path,omitempty"`
	KavitaSeriesID     *int64   `json:"-"`
	KavitaVolumeID     *int64   `json:"-"`
	Pick               string   `json:"pick,omitempty"`
	Queries            string   `json:"queries,omitempty"`
	Candidates         string   `json:"candidates,omitempty"`
	MetadataEnrichment string   `json:"metadata_enrichment,omitempty"`
	Progress           *float64 `json:"progress"`
	SizeLeft           *int64   `json:"size_left"`
	Attempts           int      `json:"attempts"`
	RetryAfter         *string  `json:"retry_after"`
	AddedAt            string   `json:"added_at"`
	UpdatedAt          string   `json:"updated_at"`
}

// QueueFilter filters ListQueue.
type QueueFilter struct {
	Statuses []string
	SeriesID *int64
	Limit    int
	Offset   int
}

const queueSelect = `SELECT id, book_id, series_id, series, num, title, author, query, item_key, status,
 stage, failed_stage, verified, reason, source, download_client_id, download_id, candidate_md5,
 file, ext, size, pages, mediaerrors, local_path, library_path, kavita_series_id, kavita_volume_id,
 pick, queries, candidates, metadata_enrichment, progress, size_left, attempts, retry_after,
 added_at, updated_at FROM queue`

func scanQueue(row interface{ Scan(...any) error }) (*QueueItem, error) {
	var q QueueItem
	var bookID, seriesID, dcID, size, pages, mediaerr, ksID, kvID, sizeLeft sql.NullInt64
	var progress sql.NullFloat64
	var verified int
	var retry sql.NullString
	if err := row.Scan(&q.ID, &bookID, &seriesID, &q.Series, &q.Num, &q.Title, &q.Author, &q.Query,
		&q.ItemKey, &q.Status, &q.Stage, &q.FailedStage, &verified, &q.Reason, &q.Source, &dcID,
		&q.DownloadID, &q.CandidateMD5, &q.File, &q.Ext, &size, &pages, &mediaerr, &q.LocalPath,
		&q.LibraryPath, &ksID, &kvID, &q.Pick, &q.Queries, &q.Candidates, &q.MetadataEnrichment,
		&progress, &sizeLeft, &q.Attempts, &retry, &q.AddedAt, &q.UpdatedAt); err != nil {
		return nil, err
	}
	q.BookID, q.SeriesID, q.DownloadClientID = nip(bookID), nip(seriesID), nip(dcID)
	q.Size, q.Pages, q.MediaErrors = nip(size), nip(pages), nip(mediaerr)
	q.KavitaSeriesID, q.KavitaVolumeID = nip(ksID), nip(kvID)
	q.Progress, q.SizeLeft = nfp(progress), nip(sizeLeft)
	q.Verified = verified != 0
	q.RetryAfter = nsp(retry)
	return &q, nil
}

// ListQueue returns a filtered page of queue items plus the total count.
func (d *DB) ListQueue(ctx context.Context, f QueueFilter) ([]QueueItem, int64, error) {
	where := []string{"1=1"}
	args := []any{}
	if len(f.Statuses) > 0 {
		ph := make([]string, len(f.Statuses))
		for i, s := range f.Statuses {
			ph[i] = "?"
			args = append(args, s)
		}
		where = append(where, "status IN ("+strings.Join(ph, ",")+")")
	}
	if f.SeriesID != nil {
		where = append(where, "(series_id = ? OR book_id IN (SELECT id FROM books WHERE series_id = ?))")
		args = append(args, *f.SeriesID, *f.SeriesID)
	}
	whereSQL := strings.Join(where, " AND ")
	var total int64
	if err := d.QueryRowContext(ctx, "SELECT COUNT(*) FROM queue WHERE "+whereSQL, args...).Scan(&total); err != nil {
		return nil, 0, err
	}
	limit := f.Limit
	if limit <= 0 {
		limit = 50
	}
	q := queueSelect + " WHERE " + whereSQL + " ORDER BY updated_at DESC, id DESC LIMIT ? OFFSET ?"
	args = append(args, limit, f.Offset)
	rows, err := d.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, 0, err
	}
	defer rows.Close()
	out := []QueueItem{}
	for rows.Next() {
		it, err := scanQueue(rows)
		if err != nil {
			return nil, 0, err
		}
		out = append(out, *it)
	}
	return out, total, rows.Err()
}

// GetQueueItem fetches one queue row.
func (d *DB) GetQueueItem(ctx context.Context, id int64) (*QueueItem, error) {
	q, err := scanQueue(d.QueryRowContext(ctx, queueSelect+" WHERE id = ?", id))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotExist
	}
	return q, err
}

// QueueByItemKey looks up a queue row by its Python item_key.
func (d *DB) QueueByItemKey(ctx context.Context, key string) (*QueueItem, error) {
	q, err := scanQueue(d.QueryRowContext(ctx, queueSelect+" WHERE item_key = ?", key))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotExist
	}
	return q, err
}

// QueueByBook returns the newest queue row for a book.
func (d *DB) QueueByBook(ctx context.Context, bookID int64) (*QueueItem, error) {
	q, err := scanQueue(d.QueryRowContext(ctx, queueSelect+" WHERE book_id = ? ORDER BY updated_at DESC, id DESC LIMIT 1", bookID))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotExist
	}
	return q, err
}

// CreateQueueItem inserts a queue row.
func (d *DB) CreateQueueItem(ctx context.Context, q *QueueItem) error {
	if q.Status == "" {
		q.Status = "pending"
	}
	if q.ItemKey == "" {
		q.ItemKey = q.Series + "|" + q.Title
	}
	if q.Queries == "" {
		q.Queries = "[]"
	}
	if q.Candidates == "" {
		q.Candidates = "[]"
	}
	now := Now()
	res, err := d.ExecContext(ctx,
		`INSERT INTO queue(book_id, series_id, series, num, title, author, query, item_key, status,
		 stage, failed_stage, verified, reason, source, download_client_id, download_id,
		 candidate_md5, file, ext, size, pages, mediaerrors, local_path, library_path,
		 kavita_series_id, kavita_volume_id, pick, queries, candidates, metadata_enrichment,
		 progress, size_left, attempts, retry_after, added_at, updated_at)
		 VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`,
		npAny(q.BookID), npAny(q.SeriesID), q.Series, q.Num, q.Title, q.Author, q.Query, q.ItemKey,
		q.Status, q.Stage, q.FailedStage, boolInt(q.Verified), q.Reason, q.Source,
		npAny(q.DownloadClientID), q.DownloadID, q.CandidateMD5, q.File, q.Ext, npAny(q.Size),
		npAny(q.Pages), npAny(q.MediaErrors), q.LocalPath, q.LibraryPath, npAny(q.KavitaSeriesID),
		npAny(q.KavitaVolumeID), q.Pick, q.Queries, q.Candidates, q.MetadataEnrichment,
		fpAny(q.Progress), npAny(q.SizeLeft), q.Attempts, spAny(q.RetryAfter), now, now)
	if err != nil {
		return err
	}
	q.ID, _ = res.LastInsertId()
	q.AddedAt, q.UpdatedAt = now, now
	return nil
}

// UpdateQueueItem writes all mutable fields of a queue row.
func (d *DB) UpdateQueueItem(ctx context.Context, q *QueueItem) error {
	now := Now()
	_, err := d.ExecContext(ctx,
		`UPDATE queue SET book_id=?, series_id=?, series=?, num=?, title=?, author=?, query=?,
		 item_key=?, status=?, stage=?, failed_stage=?, verified=?, reason=?, source=?,
		 download_client_id=?, download_id=?, candidate_md5=?, file=?, ext=?, size=?, pages=?,
		 mediaerrors=?, local_path=?, library_path=?, kavita_series_id=?, kavita_volume_id=?,
		 pick=?, queries=?, candidates=?, metadata_enrichment=?, progress=?, size_left=?,
		 attempts=?, retry_after=?, updated_at=? WHERE id=?`,
		npAny(q.BookID), npAny(q.SeriesID), q.Series, q.Num, q.Title, q.Author, q.Query,
		q.ItemKey, q.Status, q.Stage, q.FailedStage, boolInt(q.Verified), q.Reason, q.Source,
		npAny(q.DownloadClientID), q.DownloadID, q.CandidateMD5, q.File, q.Ext, npAny(q.Size),
		npAny(q.Pages), npAny(q.MediaErrors), q.LocalPath, q.LibraryPath, npAny(q.KavitaSeriesID),
		npAny(q.KavitaVolumeID), q.Pick, q.Queries, q.Candidates, q.MetadataEnrichment,
		fpAny(q.Progress), npAny(q.SizeLeft), q.Attempts, spAny(q.RetryAfter), now, q.ID)
	if err != nil {
		return err
	}
	q.UpdatedAt = now
	return nil
}

// ListQueueForImportScan returns queue rows that ImportScan should reconcile.
func (d *DB) ListQueueForImportScan(ctx context.Context) ([]QueueItem, error) {
	rows, err := d.QueryContext(ctx, queueSelect+
		` WHERE (stage IN ('downloaded','ingested','verified') AND verified = 0) OR status = 'completed'
		 ORDER BY id ASC`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []QueueItem{}
	for rows.Next() {
		it, err := scanQueue(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, *it)
	}
	return out, rows.Err()
}

// QueueStatusCounts returns counts of active queue rows by status.
func (d *DB) QueueCountByStatus(ctx context.Context, statuses ...string) (int64, error) {
	if len(statuses) == 0 {
		return 0, nil
	}
	ph := make([]string, len(statuses))
	args := make([]any, len(statuses))
	for i, s := range statuses {
		ph[i] = "?"
		args[i] = s
	}
	var n int64
	err := d.QueryRowContext(ctx, "SELECT COUNT(*) FROM queue WHERE status IN ("+strings.Join(ph, ",")+")", args...).Scan(&n)
	return n, err
}

// ListQueueByClients returns queue rows for the given statuses that have a
// download_client_id set (zero rows for phase 4 before clients exist).
func (d *DB) ListQueueByClients(ctx context.Context, statuses []string) ([]QueueItem, error) {
	where := []string{"download_client_id IS NOT NULL"}
	args := []any{}
	if len(statuses) > 0 {
		ph := make([]string, len(statuses))
		for i, s := range statuses {
			ph[i] = "?"
			args = append(args, s)
		}
		where = append(where, "status IN ("+strings.Join(ph, ",")+")")
	}
	rows, err := d.QueryContext(ctx, queueSelect+" WHERE "+strings.Join(where, " AND ")+" ORDER BY id ASC", args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []QueueItem{}
	for rows.Next() {
		it, err := scanQueue(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, *it)
	}
	return out, rows.Err()
}

// HistoryReleaseSeen reports whether a history row of type 'search' or
// 'grabbed' exists for the same indexer_id and download_id at or after since.
func (d *DB) HistoryReleaseSeen(ctx context.Context, indexerID *int64, downloadID, since string) (bool, error) {
	if downloadID == "" {
		return false, nil
	}
	q := `SELECT COUNT(*) FROM history WHERE event_type IN ('search','grabbed') AND download_id = ?`
	args := []any{downloadID}
	if indexerID != nil {
		q += " AND indexer_id = ?"
		args = append(args, *indexerID)
	}
	if since != "" {
		q += " AND occurred_at >= ?"
		args = append(args, since)
	}
	var n int
	if err := d.QueryRowContext(ctx, q, args...).Scan(&n); err != nil {
		return false, err
	}
	return n > 0, nil
}

// History mirrors the history table.
type History struct {
	ID               int64  `json:"id"`
	BookID           *int64 `json:"book_id"`
	SeriesID         *int64 `json:"series_id"`
	Series           string `json:"series"`
	Title            string `json:"title"`
	Num              string `json:"num"`
	EventType        string `json:"event_type"`
	Source           string `json:"source"`
	IndexerID        *int64 `json:"-"`
	DownloadClientID *int64 `json:"-"`
	DownloadID       string `json:"download_id"`
	Data             string `json:"-"`
	OccurredAt       string `json:"occurred_at"`
	CreatedAt        string `json:"-"`
}

// HistoryFilter filters ListHistory.
type HistoryFilter struct {
	EventType string
	BookID    *int64
	SeriesID  *int64
	Since     string
	Limit     int
	Offset    int
}

const historySelect = `SELECT id, book_id, series_id, series, title, num, event_type, source,
 indexer_id, download_client_id, download_id, data, occurred_at, created_at FROM history`

func scanHistory(row interface{ Scan(...any) error }) (*History, error) {
	var h History
	var bookID, seriesID, indexerID, dcID sql.NullInt64
	if err := row.Scan(&h.ID, &bookID, &seriesID, &h.Series, &h.Title, &h.Num, &h.EventType,
		&h.Source, &indexerID, &dcID, &h.DownloadID, &h.Data, &h.OccurredAt, &h.CreatedAt); err != nil {
		return nil, err
	}
	h.BookID, h.SeriesID = nip(bookID), nip(seriesID)
	h.IndexerID, h.DownloadClientID = nip(indexerID), nip(dcID)
	return &h, nil
}

// ListHistory returns history rows newest first plus the total count.
func (d *DB) ListHistory(ctx context.Context, f HistoryFilter) ([]History, int64, error) {
	where := []string{"1=1"}
	args := []any{}
	if f.EventType != "" {
		where = append(where, "event_type = ?")
		args = append(args, f.EventType)
	}
	if f.BookID != nil {
		where = append(where, "book_id = ?")
		args = append(args, *f.BookID)
	}
	if f.SeriesID != nil {
		where = append(where, "series_id = ?")
		args = append(args, *f.SeriesID)
	}
	if f.Since != "" {
		where = append(where, "occurred_at >= ?")
		args = append(args, f.Since)
	}
	whereSQL := strings.Join(where, " AND ")
	var total int64
	if err := d.QueryRowContext(ctx, "SELECT COUNT(*) FROM history WHERE "+whereSQL, args...).Scan(&total); err != nil {
		return nil, 0, err
	}
	limit := f.Limit
	if limit <= 0 {
		limit = 50
	}
	rows, err := d.QueryContext(ctx,
		historySelect+" WHERE "+whereSQL+" ORDER BY occurred_at DESC, id DESC LIMIT ? OFFSET ?",
		append(args, limit, f.Offset)...)
	if err != nil {
		return nil, 0, err
	}
	defer rows.Close()
	out := []History{}
	for rows.Next() {
		h, err := scanHistory(rows)
		if err != nil {
			return nil, 0, err
		}
		out = append(out, *h)
	}
	return out, total, rows.Err()
}

// GetHistory fetches one history row.
func (d *DB) GetHistory(ctx context.Context, id int64) (*History, error) {
	h, err := scanHistory(d.QueryRowContext(ctx, historySelect+" WHERE id = ?", id))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotExist
	}
	return h, err
}

// HistoryByBook returns the latest history rows for a book.
func (d *DB) HistoryByBook(ctx context.Context, bookID int64, limit int) ([]History, error) {
	if limit <= 0 {
		limit = 50
	}
	rows, err := d.QueryContext(ctx,
		historySelect+" WHERE book_id = ? ORDER BY occurred_at DESC, id DESC LIMIT ?", bookID, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []History{}
	for rows.Next() {
		h, err := scanHistory(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, *h)
	}
	return out, rows.Err()
}

// HistoryByBookType returns latest rows of a type for a book.
func (d *DB) HistoryByBookType(ctx context.Context, bookID int64, eventType string, limit int) ([]History, error) {
	if limit <= 0 {
		limit = 50
	}
	rows, err := d.QueryContext(ctx,
		historySelect+" WHERE book_id = ? AND event_type = ? ORDER BY occurred_at DESC, id DESC LIMIT ?",
		bookID, eventType, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []History{}
	for rows.Next() {
		h, err := scanHistory(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, *h)
	}
	return out, rows.Err()
}

// CreateHistory inserts a history row.
func (d *DB) CreateHistory(ctx context.Context, h *History) error {
	if h.OccurredAt == "" {
		h.OccurredAt = Now()
	}
	if h.Data == "" {
		h.Data = "{}"
	}
	now := Now()
	res, err := d.ExecContext(ctx,
		`INSERT INTO history(book_id, series_id, series, title, num, event_type, source, indexer_id,
		 download_client_id, download_id, data, occurred_at, created_at)
		 VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?)`,
		npAny(h.BookID), npAny(h.SeriesID), h.Series, h.Title, h.Num, h.EventType, h.Source,
		npAny(h.IndexerID), npAny(h.DownloadClientID), h.DownloadID, h.Data, h.OccurredAt, now)
	if err != nil {
		return err
	}
	h.ID, _ = res.LastInsertId()
	h.CreatedAt = now
	return nil
}

// DeleteHistory removes a history row.
func (d *DB) DeleteHistory(ctx context.Context, id int64) error {
	res, err := d.ExecContext(ctx, `DELETE FROM history WHERE id = ?`, id)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotExist
	}
	return nil
}

// HasImportedHistory reports whether an 'imported' history row exists for a book path.
func (d *DB) HasImportedHistory(ctx context.Context, bookID int64, path string) (bool, error) {
	rows, err := d.QueryContext(ctx,
		`SELECT data FROM history WHERE book_id = ? AND event_type = 'imported'`, bookID)
	if err != nil {
		return false, err
	}
	defer rows.Close()
	for rows.Next() {
		var data string
		if err := rows.Scan(&data); err != nil {
			return false, err
		}
		if strings.Contains(data, `"`+jsonEscape(path)+`"`) {
			return true, nil
		}
	}
	return false, rows.Err()
}

func jsonEscape(s string) string {
	r := strings.NewReplacer(`\`, `\\`, `"`, `\"`, "\n", `\n`, "\t", `\t`)
	return r.Replace(s)
}

// BlocklistAdd inserts a blocklist entry. title_norm is derived from title and
// the hash is stored lowercased; duplicate hashes are a no-op.
func (d *DB) BlocklistAdd(ctx context.Context, bookID, seriesID *int64, title, hash, source, reason, message string) error {
	now := Now()
	_, err := d.ExecContext(ctx,
		`INSERT INTO blocklist(book_id, series_id, title, title_norm, hash, source, reason, message, created_at)
		 VALUES(?,?,?,?,?,?,?,?,?) ON CONFLICT(hash) WHERE hash <> '' DO NOTHING`,
		npAny(bookID), npAny(seriesID), title, TitleNorm(title), strings.ToLower(strings.TrimSpace(hash)),
		source, reason, message, now)
	return err
}

// BlocklistedHashes returns all blocklist hashes.
func (d *DB) BlocklistedHashes(ctx context.Context) (map[string]bool, error) {
	out := map[string]bool{}
	rows, err := d.DB.QueryContext(ctx, `SELECT hash FROM blocklist WHERE hash <> ''`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var h string
		if err := rows.Scan(&h); err != nil {
			return nil, err
		}
		out[h] = true
	}
	return out, rows.Err()
}
