package jobs

import (
	"context"
	"testing"

	"github.com/Cameron356/librarry/internal/store"
)

func TestSearchMissingCoversStandaloneWantedBooks(t *testing.T) {
	e := newJobEnv(t)
	ctx := context.Background()
	b := &store.Book{Title: "Levon Cade Run", Author: "Chuck Dixon", Monitored: true, Status: "wanted", Sources: []string{"request"}}
	if err := e.DB.CreateBook(ctx, b); err != nil {
		t.Fatal(err)
	}
	// Unscoped SearchMissing must pick up the standalone monitored wanted book.
	j := &store.Job{ID: 501, Name: "SearchMissing", Args: `{"grab":false}`}
	res, err := handleSearchMissing(ctx, j, &e.Deps, NewLogger(nil, "SearchMissing"))
	if err != nil {
		t.Fatal(err)
	}
	m := res.(map[string]any)
	if m["series_scanned"].(int) != 1 || m["queued"].(int) < 1 {
		t.Fatalf("result=%v", m)
	}
	q, err := e.DB.QueueByBook(ctx, b.ID)
	if err != nil || q == nil {
		t.Fatalf("queue row for standalone book: q=%+v err=%v", q, err)
	}
	if q.BookID == nil || *q.BookID != b.ID || q.Series != "Levon Cade Run" {
		t.Fatalf("queue item=%+v", q)
	}
	// No duplicate standalone book row was created by the scan.
	_, total, err := e.DB.ListBooks(ctx, store.BookFilter{Limit: 20})
	if err != nil || total != 1 {
		t.Fatalf("books total=%d err=%v (want 1)", total, err)
	}
}

func TestSearchMissingBookScopedStandalone(t *testing.T) {
	e := newJobEnv(t)
	ctx := context.Background()
	b := &store.Book{Title: "Levon Cade Run", Author: "Chuck Dixon", Monitored: true, Status: "wanted", Sources: []string{"request"}}
	if err := e.DB.CreateBook(ctx, b); err != nil {
		t.Fatal(err)
	}
	j := &store.Job{ID: 502, Name: "SearchMissing", BookID: &b.ID, Args: `{"grab":false}`}
	res, err := handleSearchMissing(ctx, j, &e.Deps, NewLogger(nil, "SearchMissing"))
	if err != nil {
		t.Fatal(err)
	}
	m := res.(map[string]any)
	if m["series_scanned"].(int) != 1 || m["queued"].(int) < 1 {
		t.Fatalf("result=%v", m)
	}
	q, err := e.DB.QueueByBook(ctx, b.ID)
	if err != nil || q == nil || q.BookID == nil || *q.BookID != b.ID {
		t.Fatalf("queue row=%+v err=%v", q, err)
	}
	_, total, _ := e.DB.ListBooks(ctx, store.BookFilter{Limit: 20})
	if total != 1 {
		t.Fatalf("books total=%d want 1", total)
	}
}
