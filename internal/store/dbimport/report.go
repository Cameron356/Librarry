package dbimport

import (
	"encoding/json"
	"fmt"
	"strings"
)

// Bucket holds the per-source counters shown in the db-import report.
type Bucket struct {
	Read             int `json:"read"`
	SeriesCreated    int `json:"series_created"`
	SeriesUpdated    int `json:"series_updated"`
	BooksCreated     int `json:"books_created"`
	BooksUpdated     int `json:"books_updated"`
	FilesCreated     int `json:"files_created"`
	FilesUpdated     int `json:"files_updated"`
	QueueCreated     int `json:"queue_created"`
	QueueUpdated     int `json:"queue_updated"`
	HistorySeeded    int `json:"history_seeded"`
	SeriesLinked     int `json:"series_linked"`
	FilesMatched     int `json:"files_matched"`
	UnmatchedVolumes int `json:"unmatched_volumes"`
}

// Totals are the final table row counts.
type Totals struct {
	Series  int64 `json:"series"`
	Authors int64 `json:"authors"`
	Books   int64 `json:"books"`
	Files   int64 `json:"files"`
	Queue   int64 `json:"queue"`
	History int64 `json:"history"`
}

// Report is the db-import result (also the --json shape).
type Report struct {
	DBPath        string   `json:"db_path"`
	SchemaVersion int      `json:"schema_version"`
	Watchlist     Bucket   `json:"watchlist"`
	SeriesMap     Bucket   `json:"series_map"`
	Queue         Bucket   `json:"queue"`
	State         Bucket   `json:"state"`
	Kavita        Bucket   `json:"kavita"`
	Totals        Totals   `json:"totals"`
	Notes         []string `json:"notes,omitempty"`
	DryRun        bool     `json:"dry_run"`
}

// JSON renders the report as indented JSON.
func (r *Report) JSON() string {
	b, _ := json.MarshalIndent(r, "", "  ")
	return string(b)
}

// Text renders the human report.
func (r *Report) Text() string {
	var b strings.Builder
	fmt.Fprintf(&b, "db-import: %s (schema v%d)\n", r.DBPath, r.SchemaVersion)
	for _, n := range r.Notes {
		fmt.Fprintf(&b, "note: %s\n", n)
	}
	writeBucket := func(name string, bk Bucket, parts []string, total bool) {
		if b.Len() == 0 {
			return
		}
		_ = bk
		_ = parts
		_ = total
	}
	_ = writeBucket
	if r.Watchlist.Read > 0 || r.Watchlist.SeriesCreated > 0 || r.Watchlist.SeriesUpdated > 0 {
		fmt.Fprintf(&b, "%-11s read %3d  series created %d updated %d\n",
			"watchlist", r.Watchlist.Read, r.Watchlist.SeriesCreated, r.Watchlist.SeriesUpdated)
	}
	if r.SeriesMap.Read > 0 || r.SeriesMap.SeriesCreated > 0 || r.SeriesMap.SeriesUpdated > 0 ||
		r.SeriesMap.BooksCreated > 0 || r.SeriesMap.FilesCreated > 0 {
		fmt.Fprintf(&b, "%-11s read %3d  series created %d updated %d   books created %d updated %d   files created %d updated %d\n",
			"series-map", r.SeriesMap.Read, r.SeriesMap.SeriesCreated, r.SeriesMap.SeriesUpdated,
			r.SeriesMap.BooksCreated, r.SeriesMap.BooksUpdated, r.SeriesMap.FilesCreated, r.SeriesMap.FilesUpdated)
	}
	if r.Queue.Read > 0 || r.Queue.BooksCreated > 0 || r.Queue.QueueCreated > 0 {
		fmt.Fprintf(&b, "%-11s read %3d  books created %d updated %d   queue created %d updated %d\n",
			"queue", r.Queue.Read, r.Queue.BooksCreated, r.Queue.BooksUpdated, r.Queue.QueueCreated, r.Queue.QueueUpdated)
	}
	if r.State.Read > 0 || r.State.QueueUpdated > 0 || r.State.FilesCreated > 0 || r.State.HistorySeeded > 0 {
		fmt.Fprintf(&b, "%-11s read %3d  queue created %d updated %d   files created %d updated %d   history seeded %d\n",
			"state", r.State.Read, r.State.QueueCreated, r.State.QueueUpdated,
			r.State.FilesCreated, r.State.FilesUpdated, r.State.HistorySeeded)
	}
	if r.Kavita.Read > 0 || r.Kavita.SeriesLinked > 0 || r.Kavita.SeriesCreated > 0 || r.Kavita.FilesMatched > 0 {
		fmt.Fprintf(&b, "%-11s read %3d  series linked %d created %d   files matched %d   unmatched volumes %d\n",
			"kavita", r.Kavita.Read, r.Kavita.SeriesLinked, r.Kavita.SeriesCreated,
			r.Kavita.FilesMatched, r.Kavita.UnmatchedVolumes)
	}
	fmt.Fprintf(&b, "totals: series %d  authors %d  books %d  files %d  queue %d  history %d\n",
		r.Totals.Series, r.Totals.Authors, r.Totals.Books, r.Totals.Files, r.Totals.Queue, r.Totals.History)
	if r.DryRun {
		b.WriteString("dry-run: rolled back\n")
	}
	return b.String()
}
