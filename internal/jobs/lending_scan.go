package jobs

import (
	"context"
	"encoding/json"
	"fmt"

	"github.com/Cameron356/librarry/internal/lending"
	"github.com/Cameron356/librarry/internal/store"
)

type lendingPassOptions struct {
	Grab    bool
	NewOnly bool
	Limit   int
	Query   string
}

// lendingPass runs the lending priority chain for every wanted book in scope
// before the indexer search. On a successful import the files row is written
// so the existing engine's owned-set check skips that title.
func lendingPass(ctx context.Context, j *store.Job, d *Deps, l *Logger, series []store.Series, opts lendingPassOptions) lendingCounts {
	counts := lendingCounts{}
	if !opts.Grab || d.DB == nil {
		return counts
	}
	if !settingRawBool(ctx, d.DB, "loans.enabled", true) {
		return counts
	}
	hasLending := false
	for _, kind := range lending.ChainKinds(ctx, &lending.Env{DB: d.DB}) {
		if lending.IsLendingKind(kind) {
			hasLending = true
			break
		}
	}
	if !hasLending {
		return counts
	}
	env := lendingEnv(d, l)
	chain, err := lending.BuildChain(ctx, env)
	if err != nil {
		l.Logf("lending chain build failed: %v", err)
		return counts
	}
	if len(chain.Entries) == 0 {
		return counts
	}

	// Collect wanted books in scope.
	type target struct {
		book   lending.BookRef
		series string
	}
	targets := []target{}
	seeBook := func(b *store.Book, sname string) {
		if !b.Monitored {
			return
		}
		switch b.Status {
		case "wanted", "missing", "failed":
		default:
			return
		}
		if files, ferr := d.DB.ListFilesByBook(ctx, b.ID); ferr == nil && len(files) > 0 {
			return
		}
		targets = append(targets, target{
			book: lending.BookRef{ID: b.ID, Title: b.Title, Author: b.Author, Series: b.Series,
				SeriesIndex: b.SeriesIndexRaw, ISBN: b.ISBN},
			series: sname,
		})
	}
	if j != nil && j.BookID != nil {
		if b, berr := d.DB.GetBook(ctx, *j.BookID); berr == nil {
			seeBook(b, b.Series)
		}
	} else {
		mon := true
		for si := range series {
			s := series[si]
			if s.ID <= 0 {
				continue
			}
			books, _, berr := d.DB.ListBooks(ctx, store.BookFilter{SeriesID: &s.ID, Monitored: &mon, Limit: 100000})
			if berr != nil {
				continue
			}
			for bi := range books {
				seeBook(&books[bi], s.Name)
			}
		}
	}
	if len(targets) == 0 {
		return counts
	}
	outOfScope := map[string]string{}
	purchaseHint := settingRawBool(ctx, d.DB, "loans.purchase_hint", true)
	for ti := range targets {
		if ctx.Err() != nil {
			break
		}
		if opts.Limit > 0 && counts.Borrowed >= opts.Limit {
			break
		}
		t := targets[ti]
		counts.Attempted++
		attempt, aerr := chain.TryBorrow(ctx, &t.book, l.Callback())
		if aerr != nil {
			counts.Errors++
			l.Logf("lending %q: %s", t.book.Title, lending.Scrub(nil, aerr.Error()))
			continue
		}
		if attempt == nil {
			counts.Skipped++
			continue
		}
		if attempt.Loan != nil {
			counts.Borrowed++
			if attempt.Imported {
				counts.Imported++
				l.Logf("lending imported %q via %s", t.book.Title, attempt.Provider)
			}
		} else if attempt.Hold != nil {
			counts.Holds++
		} else {
			counts.Skipped++
			for _, r := range attempt.Reasons {
				outOfScope[t.book.Title] = r
			}
			if purchaseHint {
				tried, _ := json.Marshal(attempt.Tried)
				data, _ := json.Marshal(map[string]any{
					"book_id": t.book.ID, "title": t.book.Title, "author": t.book.Author,
					"isbn": t.book.ISBN, "tried": json.RawMessage(tried),
				})
				h := &store.History{
					BookID: bookIDPtr(t.book.ID), Series: t.series, Title: t.book.Title,
					EventType: "purchase_hint", Source: "lending", Data: string(data),
				}
				_ = d.DB.CreateHistory(ctx, h)
				dispatchNotify(ctx, d, "failure", "Purchase hint: "+t.book.Title,
					fmt.Sprintf("no lending or indexer source found for %s", t.book.Title),
					map[string]any{"book_id": t.book.ID, "title": t.book.Title, "author": t.book.Author})
			}
		}
	}
	_ = outOfScope
	return counts
}

func bookIDPtr(id int64) *int64 {
	if id <= 0 {
		return nil
	}
	return &id
}
