package lending

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/Cameron356/librarry/internal/config"
	"github.com/Cameron356/librarry/internal/hardcover"
	"github.com/Cameron356/librarry/internal/queue"
	"github.com/Cameron356/librarry/internal/store"
)

// NotifyFunc is the optional notification hook used by the chain/jobs.
type NotifyFunc func(event, title, message string, data map[string]any)

// ChainEntry is one provider in the priority chain bound to a credential.
type ChainEntry struct {
	Kind     string
	Provider Provider
	Cred     *Cred
}

// Chain is the ordered list of lending providers plus terminal fallbacks.
type Chain struct {
	Env       *Env
	Entries   []ChainEntry
	Terminals []string
}

// ChainOptions tunes BuildChain.
type ChainOptions struct {
	// IncludeZlibWeb allows zlib_account in the chain even when
	// lending.allow_zlib_web_automatic is false (interactive search).
	IncludeZlibWeb bool
}

// DefaultChainKinds is the fallback loans.chain value.
var DefaultChainKinds = []string{"libby_card", "ia_account", "zlib_account", "libgen", "torznab", "purchase"}

// ChainKinds reads loans.chain (JSON string list) from settings.
func ChainKinds(ctx context.Context, env *Env) []string {
	if env == nil || env.DB == nil {
		return append([]string{}, DefaultChainKinds...)
	}
	raw, err := env.DB.GetSetting(ctx, "loans.chain")
	if err != nil || strings.TrimSpace(raw) == "" {
		return append([]string{}, DefaultChainKinds...)
	}
	out := []string{}
	if err := json.Unmarshal([]byte(raw), &out); err != nil || len(out) == 0 {
		return append([]string{}, DefaultChainKinds...)
	}
	return out
}

// BuildChain builds the automatic priority chain from loans.chain and the
// configured credentials (priority ASC, id ASC).
func BuildChain(ctx context.Context, env *Env) (*Chain, error) {
	return BuildChainWith(ctx, env, ChainOptions{})
}

// BuildChainInteractive builds the chain for interactive search (zlib web shows).
func BuildChainInteractive(ctx context.Context, env *Env) (*Chain, error) {
	return BuildChainWith(ctx, env, ChainOptions{IncludeZlibWeb: true})
}

// BuildChainWith builds a chain with options.
func BuildChainWith(ctx context.Context, env *Env, opts ChainOptions) (*Chain, error) {
	c := &Chain{Env: env}
	allowZlib := opts.IncludeZlibWeb
	if !allowZlib && env != nil && env.DB != nil {
		allowZlib = env.DB.SettingBool(ctx, "lending.allow_zlib_web_automatic", false)
	}
	for _, kind := range ChainKinds(ctx, env) {
		if !IsLendingKind(kind) {
			c.Terminals = append(c.Terminals, kind)
			continue
		}
		if kind == "zlib_account" && !allowZlib {
			c.Terminals = append(c.Terminals, kind)
			continue
		}
		if env == nil || env.DB == nil {
			continue
		}
		rows, err := env.DB.ListCredentials(ctx, kind)
		if err != nil {
			return nil, err
		}
		for i := range rows {
			row := rows[i]
			if !row.Enabled {
				continue
			}
			switch row.Status {
			case "login_failed", "quota_exhausted", "unsupported", "disabled":
				continue
			}
			cred, cerr := env.NewCred(&row)
			if cerr != nil {
				continue
			}
			p, perr := Build(env, cred)
			if perr != nil {
				continue
			}
			caps := p.Capabilities()
			if !caps.Search || !caps.Borrow {
				continue
			}
			c.Entries = append(c.Entries, ChainEntry{Kind: kind, Provider: p, Cred: cred})
		}
	}
	// Credentials across kinds are ordered priority ASC, id ASC.
	sort.SliceStable(c.Entries, func(i, j int) bool {
		a, b := c.Entries[i].Cred, c.Entries[j].Cred
		if a.Priority != b.Priority {
			return a.Priority < b.Priority
		}
		return a.ID < b.ID
	})
	return c, nil
}

// Search queries every provider in the chain without borrowing, returning the
// annotated holdings and non-fatal error strings.
func (c *Chain) Search(ctx context.Context, q Query) ([]Holding, []string) {
	out := []Holding{}
	errs := []string{}
	if q.Limit <= 0 {
		q.Limit = 10
	}
	for _, e := range c.Entries {
		if ctx.Err() != nil {
			break
		}
		hits, err := e.Provider.Search(ctx, q)
		if err != nil {
			if errors.Is(err, ErrUnsupported) || errors.Is(err, ErrLoginFailed) {
				continue
			}
			errs = append(errs, fmt.Sprintf("%s: %s", e.Kind, Scrub(e.Cred, err.Error())))
			continue
		}
		for _, h := range hits {
			h.Source = e.Provider.Kind()
			h.CredentialID = e.Cred.ID
			if h.LibraryKey == "" {
				h.LibraryKey = e.Cred.Setting("library_key")
			}
			out = append(out, h)
		}
	}
	return out, errs
}

// Attempt is the outcome of one Chain.TryBorrow call.
type Attempt struct {
	Provider     string      `json:"provider"`
	CredentialID int64       `json:"credential_id"`
	TitleID      string      `json:"title_id"`
	Title        string      `json:"title"`
	Loan         *store.Loan `json:"-"`
	Imported     bool        `json:"imported"`
	ArtifactKind string      `json:"artifact_kind,omitempty"`
	Hold         *store.Hold `json:"-"`
	Reasons      []string    `json:"reasons,omitempty"`
	Tried        []string    `json:"tried,omitempty"`
}

// TryBorrow walks the chain for one wanted book: search, filter, borrow,
// download+import. Returns nil (no error) when the chain is exhausted so the
// caller falls through to indexers.
func (c *Chain) TryBorrow(ctx context.Context, book *BookRef, log func(string)) (*Attempt, error) {
	if log == nil {
		log = func(string) {}
	}
	if c == nil || book == nil {
		return nil, nil
	}
	attempt := &Attempt{Title: book.Title}
	q := Query{Title: book.Title, Author: book.Author, Series: book.Series, ISBN: book.ISBN, Limit: 5}
	gate := 0.75
	if c.Env != nil && c.Env.DB != nil {
		gate = c.Env.DB.SettingFloat(context.Background(), "search.recall_gate", 0.75)
	}
	autoHolds := c.Env != nil && c.Env.DB != nil && c.Env.DB.SettingBool(context.Background(), "loans.auto_place_holds", false)

	for _, e := range c.Entries {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		attempt.Tried = append(attempt.Tried, e.Provider.Kind()+":"+fmt.Sprintf("%d", e.Cred.ID))
		if c.Env != nil && QuotaExhausted(c.Env, e.Cred, e.Provider.Kind()) {
			attempt.Reasons = append(attempt.Reasons, fmt.Sprintf("%s:%d quota_exhausted", e.Kind, e.Cred.ID))
			c.markStatus(ctx, e.Cred.ID, "quota_exhausted", "daily quota reached")
			continue
		}
		hits, err := e.Provider.Search(ctx, q)
		if err != nil {
			if errors.Is(err, ErrLoginFailed) {
				c.markLoginFailed(ctx, e, err)
			}
			attempt.Reasons = append(attempt.Reasons, fmt.Sprintf("%s:%d search_error: %s", e.Kind, e.Cred.ID, Scrub(e.Cred, err.Error())))
			continue
		}
		matched := []Holding{}
		for _, h := range hits {
			if MatchHolding(q, h, e.Cred.Setting("library_key"), gate) {
				matched = append(matched, h)
			}
		}
		if len(matched) == 0 {
			attempt.Reasons = append(attempt.Reasons, fmt.Sprintf("%s:%d no_match", e.Kind, e.Cred.ID))
			continue
		}
		for _, h := range matched {
			if ctx.Err() != nil {
				return attempt, ctx.Err()
			}
			if h.LibraryKey == "" {
				h.LibraryKey = e.Cred.Setting("library_key")
			}
			if !h.Available {
				if h.Holdable && autoHolds {
					hold, herr := e.Provider.PlaceHold(ctx, h.TitleID, h.Format)
					if herr != nil {
						attempt.Reasons = append(attempt.Reasons, fmt.Sprintf("%s:%d hold_failed: %s", e.Kind, e.Cred.ID, Scrub(e.Cred, herr.Error())))
						continue
					}
					if c.Env != nil && c.Env.DB != nil {
						row := &store.Hold{
							CredentialID: &e.Cred.ID, Source: e.Provider.Kind(),
							LibraryKey: h.LibraryKey, TitleID: h.TitleID, HoldID: hold.HoldID,
							Title: firstNonEmpty(hold.Title, h.Title), Author: firstNonEmpty(hold.Author, h.Author),
							Format: firstNonEmpty(hold.Format, h.Format), State: "waiting",
							CardID: hold.CardID,
						}
						if book.ID > 0 {
							bid := book.ID
							row.BookID = &bid
						}
						if hold.WaitDays > 0 {
							wd := int64(hold.WaitDays)
							row.WaitDays = &wd
						}
						if saved, uerr := c.Env.DB.UpsertHold(ctx, row); uerr == nil {
							attempt.Hold = saved
							c.Env.history(ctx, &store.Loan{BookID: row.BookID, Title: row.Title, Source: row.Source, TitleID: row.TitleID, CredentialID: &e.Cred.ID}, "hold_placed", map[string]any{"wait_days": hold.WaitDays})
						}
					}
					attempt.Reasons = append(attempt.Reasons, fmt.Sprintf("%s:%d hold_placed", e.Kind, e.Cred.ID))
					continue
				}
				attempt.Reasons = append(attempt.Reasons, fmt.Sprintf("%s:%d unavailable", e.Kind, e.Cred.ID))
				continue
			}
			if !DownloadableFormat(h.Format) {
				attempt.Reasons = append(attempt.Reasons, fmt.Sprintf("%s:%d no_downloadable_format", e.Kind, e.Cred.ID))
				continue
			}
			unlock := func() {}
			if c.Env != nil {
				unlock = c.Env.LockCred(e.Cred.ID)
			}
			days := 0
			if e.Cred.Kind == "libby_card" {
				days = e.Cred.SettingInt("loan_days", 21)
			} else if e.Cred.Kind == "ia_account" {
				days = e.Cred.SettingInt("loan_days", 14)
			}
			loan, berr := e.Provider.Borrow(ctx, BorrowRequest{TitleID: h.TitleID, Format: h.Format, Days: days})
			if berr != nil {
				unlock()
				var be *BorrowError
				if errors.As(berr, &be) {
					if be.Code == "loan_limit" || be.Code == "quota_exhausted" || be.Code == "loan_limit_reached" {
						c.markStatus(ctx, e.Cred.ID, "quota_exhausted", be.Message)
					}
				}
				if errors.Is(berr, ErrLoginFailed) {
					c.markLoginFailed(ctx, e, berr)
				}
				attempt.Reasons = append(attempt.Reasons, fmt.Sprintf("%s:%d borrow_failed: %s", e.Kind, e.Cred.ID, Scrub(e.Cred, berr.Error())))
				continue
			}
			if loan == nil {
				unlock()
				attempt.Reasons = append(attempt.Reasons, fmt.Sprintf("%s:%d borrow_empty", e.Kind, e.Cred.ID))
				continue
			}
			if loan.Title == "" {
				loan.Title = h.Title
			}
			if loan.Author == "" {
				loan.Author = h.Author
			}
			if loan.TitleID == "" {
				loan.TitleID = h.TitleID
			}
			row, rerr := c.Env.RecordBorrow(ctx, e.Provider, e.Cred, &h, loan, book)
			if rerr != nil {
				unlock()
				attempt.Reasons = append(attempt.Reasons, fmt.Sprintf("%s:%d record_failed: %v", e.Kind, e.Cred.ID, rerr))
				continue
			}
			log(fmt.Sprintf("borrowed %q via %s (loan %d)", h.Title, e.Provider.Kind(), row.ID))
			imported, kind, ferr := c.Env.FulfilLoan(ctx, e.Provider, e.Cred, row, book, log)
			unlock()
			attempt.Provider = e.Provider.Kind()
			attempt.CredentialID = e.Cred.ID
			attempt.TitleID = h.TitleID
			attempt.Title = row.Title
			attempt.Loan = row
			attempt.Imported = imported
			attempt.ArtifactKind = kind
			if ferr != nil {
				attempt.Reasons = append(attempt.Reasons, fmt.Sprintf("%s:%d fulfil_failed: %s", e.Kind, e.Cred.ID, ferr.Error()))
			}
			return attempt, nil
		}
	}
	if len(attempt.Reasons) == 0 && len(attempt.Tried) == 0 {
		return nil, nil
	}
	return attempt, nil
}

func (c *Chain) markStatus(ctx context.Context, credID int64, status, msg string) {
	if c.Env == nil || c.Env.DB == nil {
		return
	}
	_ = c.Env.DB.SetCredentialStatus(ctx, credID, status, msg)
}

func (c *Chain) markLoginFailed(ctx context.Context, e ChainEntry, err error) {
	if c.Env == nil || c.Env.DB == nil {
		return
	}
	msg := ScrubbedLogin(e.Cred, err)
	_ = c.Env.DB.SetCredentialTest(ctx, e.Cred.ID, "login_failed", msg, false)
	if c.Env.Notify != nil {
		c.Env.Notify("health", "Lending login failed",
			fmt.Sprintf("%s credential %q: %s", e.Kind, e.Cred.Label, msg),
			map[string]any{"credential_id": e.Cred.ID, "kind": e.Kind, "status": "login_failed"})
	}
}

// ScrubbedLogin returns a login failure message without secrets.
func ScrubbedLogin(cred *Cred, err error) string {
	if err == nil {
		return "login failed"
	}
	msg := Scrub(cred, err.Error())
	if msg == "" || strings.Contains(strings.ToLower(msg), "secret") {
		msg = "library rejected the card or PIN"
	}
	return msg
}

// DownloadableFormat reports whether a format can be downloaded to a file.
func DownloadableFormat(format string) bool {
	switch strings.ToLower(strings.TrimSpace(format)) {
	case "ebook-epub-adobe", "ebook-epub-open", "lcp_epub", "epub", "lcp_pdf", "pdf":
		return true
	}
	return false
}

// MatchHolding applies the title/author/series gates to one catalog holding.
func MatchHolding(q Query, h Holding, libraryKey string, recallGate float64) bool {
	if strings.TrimSpace(h.Title) == "" {
		return false
	}
	if hardcover.IsBundleTitle(h.Title) {
		return false
	}
	wantNorm := store.TitleNorm(q.Title)
	gotNorm := store.TitleNorm(h.Title)
	exact := wantNorm != "" && wantNorm == gotNorm
	if !exact {
		wt := queue.Tokens(q.Title)
		if len(wt) == 0 {
			return false
		}
		ht := queue.Tokens(h.Title)
		inter := 0
		for t := range wt {
			if ht[t] {
				inter++
			}
		}
		recall := float64(inter) / float64(len(wt))
		if recall < recallGate {
			return false
		}
	}
	// Author surname gate.
	if strings.TrimSpace(q.Author) != "" {
		surname := authorSurname(q.Author)
		if surname != "" {
			hay := strings.ToLower(h.Author + " " + h.Title)
			if !strings.Contains(hay, surname) {
				if exact && strings.TrimSpace(h.Author) == "" {
					return true
				}
				return false
			}
		}
	}
	// Series gate: never title-only across series.
	if strings.TrimSpace(q.Series) != "" && strings.TrimSpace(h.Series) != "" {
		if store.NormName(q.Series) != store.NormName(h.Series) {
			return false
		}
	}
	return true
}

func authorSurname(author string) string {
	a := config.NormalizeAuthor(author)
	f := strings.Fields(a)
	if len(f) == 0 {
		return ""
	}
	last := strings.ToLower(f[len(f)-1])
	switch last {
	case "author", "unknown", "anon", "anonymous", "na":
		return ""
	}
	return last
}

var _ = time.Now
