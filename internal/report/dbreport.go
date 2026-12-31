package report

import (
	"context"
	"database/sql"
	"fmt"

	"github.com/Cameron356/librarry/internal/config"
	"github.com/Cameron356/librarry/internal/store"
)

const dbRowQuery = `
SELECT b.id, b.title, b.series_index_raw, b.status,
       COALESCE(s.name, '') AS series_name,
       b.author,
       COALESCE(q.stage, '') AS stage,
       COALESCE(q.reason, '') AS reason,
       q.source, q.file, q.library_path, q.pages, q.mediaerrors, q.pick, q.queries,
       (SELECT COUNT(*) FROM files f WHERE f.book_id = b.id AND f.verified = 1) AS verified_files
FROM books b
LEFT JOIN series s ON s.id = b.series_id
LEFT JOIN queue q ON q.id = (
    SELECT q2.id FROM queue q2 WHERE q2.book_id = b.id ORDER BY q2.updated_at DESC, q2.id DESC LIMIT 1
)
ORDER BY series_name, b.series_index IS NULL, b.series_index, b.title`

func nullStrAny(ns sql.NullString) any {
	if !ns.Valid {
		return nil
	}
	return ns.String
}

func nullIntAny(ni sql.NullInt64) any {
	if !ni.Valid {
		return nil
	}
	return ni.Int64
}

func dbRows(ctx context.Context, d *store.DB) ([]Row, error) {
	rows, err := d.QueryContext(ctx, dbRowQuery)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Row{}
	for rows.Next() {
		var id int64
		var title, indexRaw, status, series, author, stage, reason string
		var source, file, libraryPath, pick, queries sql.NullString
		var pages, mediaErrors sql.NullInt64
		var verifiedFiles int64
		if err := rows.Scan(&id, &title, &indexRaw, &status, &series, &author, &stage, &reason,
			&source, &file, &libraryPath, &pages, &mediaErrors, &pick, &queries, &verifiedFiles); err != nil {
			return nil, err
		}
		verified := verifiedFiles > 0
		r := Row{
			Key:         series + "|" + title,
			Series:      series,
			Num:         indexRaw,
			Title:       title,
			Author:      author,
			Status:      status,
			Stage:       stage,
			Verified:    verified,
			Reason:      reason,
			Source:      nullStrAny(source),
			File:        nullStrAny(file),
			LibraryPath: nullStrAny(libraryPath),
			Pages:       nullIntAny(pages),
			MediaErrors: nullIntAny(mediaErrors),
			Candidate:   nil,
			Queries:     nil,
		}
		if p := nullStrAny(pick); p != nil {
			r.Candidate = p
		}
		if q := nullStrAny(queries); q != nil {
			r.Queries = q
		}
		if r.Reason == "" && status == "wanted" && !verified {
			r.Reason = "not attempted yet"
		}
		out = append(out, r)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return out, nil
}

// ReportMissingDB renders the missing report from the database.
func ReportMissingDB(ctx context.Context, d *store.DB, format string) (string, []MissingEntry, error) {
	rows, err := dbRows(ctx, d)
	if err != nil {
		return "", nil, err
	}
	missing := []Row{}
	payload := []MissingEntry{}
	for _, r := range rows {
		include := r.Status != "imported" && r.Status != "unmonitored"
		if r.Status == "imported" && !r.Verified {
			include = true
		}
		if !include && !r.Verified {
			include = true
		}
		if !include {
			continue
		}
		missing = append(missing, r)
		payload = append(payload, MissingEntry{
			Series: r.Series, Num: r.Num, Title: r.Title, Author: r.Author,
			Status: r.Status, Reason: r.Reason, Key: r.Key,
		})
	}
	chunks := []string{}
	if format == "table" || format == "both" {
		chunks = append(chunks, fmt.Sprintf("Missing titles (%d):", len(missing)))
		chunks = append(chunks, FormatTable(missing))
	}
	if format == "json" || format == "both" {
		chunks = append(chunks, config.PrettyJSON(payload, 2))
	}
	return joinNonEmpty(chunks), payload, nil
}

func joinNonEmpty(parts []string) string {
	out := ""
	for i, p := range parts {
		if i > 0 {
			out += "\n"
		}
		out += p
	}
	return out
}

// ReportStatusDB renders the status report from the database.
func ReportStatusDB(ctx context.Context, d *store.DB, format string) (string, Summary, error) {
	rows, err := dbRows(ctx, d)
	if err != nil {
		return "", Summary{}, err
	}
	s := SummaryOf(rows)
	if format == "json" {
		return config.PrettyJSON(StatusPayload{Summary: s, Items: rows}, 2), s, nil
	}
	byStatus := pyDictRepr(s.ByStatus)
	line1 := fmt.Sprintf("Total: %d  verified(downloaded): %d  missing/failed: %d  by_status=%s",
		s.Total, s.Verified, s.MissingOrFailed, byStatus)
	line2 := FormatTable(rows)
	return line1 + "\n" + line2, s, nil
}
