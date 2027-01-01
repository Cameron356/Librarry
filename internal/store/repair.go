package store

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
)

// RepairOptions controls one db-repair run.
type RepairOptions struct {
	DryRun bool
}

// RepairReport is the db-repair result (also the --json shape).
type RepairReport struct {
	DBPath        string `json:"db_path"`
	DryRun        bool   `json:"dry_run"`
	FilesVerified int64  `json:"files_verified"`
	BooksImported int64  `json:"books_imported"`
}

// JSON renders the report as indented JSON.
func (r *RepairReport) JSON() string {
	b, _ := json.MarshalIndent(r, "", "  ")
	return string(b)
}

// Text renders the human report.
func (r *RepairReport) Text() string {
	var b strings.Builder
	fmt.Fprintf(&b, "db-repair: %s\n", r.DBPath)
	if r.FilesVerified == 0 && r.BooksImported == 0 {
		b.WriteString("clean: no changes needed\n")
	} else {
		fmt.Fprintf(&b, "files verified: %d\n", r.FilesVerified)
		fmt.Fprintf(&b, "books marked imported: %d\n", r.BooksImported)
	}
	if r.DryRun {
		b.WriteString("dry-run: rolled back\n")
	}
	return b.String()
}

// Repair reconciles legacy db-import data idempotently:
//   - files with exists_flag=1 or a matched kavita_mediafile_id become verified=1
//   - wanted/missing books that have any verified file become status='imported'
//
// It is a no-op (counts of 0) on an already-consistent DB.
func Repair(ctx context.Context, db *DB, opts RepairOptions) (*RepairReport, error) {
	rep := &RepairReport{DBPath: db.Path, DryRun: opts.DryRun}
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	now := Now()
	res, err := tx.ExecContext(ctx,
		`UPDATE files SET verified = 1, updated_at = ?
		 WHERE verified = 0 AND (exists_flag = 1 OR kavita_mediafile_id IS NOT NULL)`, now)
	if err != nil {
		_ = tx.Rollback()
		return nil, err
	}
	files, err := res.RowsAffected()
	if err != nil {
		_ = tx.Rollback()
		return nil, err
	}
	res, err = tx.ExecContext(ctx,
		`UPDATE books SET status = 'imported', updated_at = ?
		 WHERE status IN ('wanted','missing')
		   AND EXISTS (SELECT 1 FROM files f WHERE f.book_id = books.id AND f.verified = 1)`, now)
	if err != nil {
		_ = tx.Rollback()
		return nil, err
	}
	books, err := res.RowsAffected()
	if err != nil {
		_ = tx.Rollback()
		return nil, err
	}
	if opts.DryRun {
		if err := tx.Rollback(); err != nil {
			return nil, err
		}
	} else if err := tx.Commit(); err != nil {
		return nil, err
	}
	rep.FilesVerified = files
	rep.BooksImported = books
	return rep, nil
}
