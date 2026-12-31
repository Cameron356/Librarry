package lending

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/Cameron356/librarry/internal/store"
)

// BookRef identifies the wanted book a lending attempt targets.
type BookRef struct {
	ID          int64
	Title       string
	Author      string
	Series      string
	SeriesIndex string
	ISBN        string
}

func (b *BookRef) itemMap() map[string]any {
	item := map[string]any{
		"title":  b.Title,
		"author": b.Author,
		"series": b.Series,
		"num":    b.SeriesIndex,
		"ext":    "epub",
	}
	if item["series"] == "" {
		item["series"] = b.Title
	}
	if item["num"] == "" {
		item["num"] = "1"
	}
	return item
}

// Scrub removes secret values from a message before it is logged or stored.
func Scrub(cred *Cred, msg string) string {
	if cred == nil {
		return msg
	}
	for _, v := range cred.Secrets {
		s := asString(v)
		if len(s) >= 3 {
			msg = strings.ReplaceAll(msg, s, "••••")
		}
	}
	return msg
}

// RecordBorrow creates the loan row, increments quota usage and writes the
// borrowed history event.
func (e *Env) RecordBorrow(ctx context.Context, p Provider, cred *Cred, h *Holding, l *Loan, book *BookRef) (*store.Loan, error) {
	row := &store.Loan{
		CredentialID:    &cred.ID,
		Source:          p.Kind(),
		LibraryKey:      firstNonEmpty(l.LibraryKey, h.LibraryKey, cred.Setting("library_key")),
		CardID:          l.CardID,
		TitleID:         firstNonEmpty(l.TitleID, h.TitleID),
		ExternalID:      l.ExternalID,
		Title:           firstNonEmpty(l.Title, h.Title, bookTitle(book)),
		Author:          firstNonEmpty(l.Author, h.Author, bookAuthor(book)),
		Series:          firstNonEmpty(h.Series, bookSeries(book)),
		Format:          "epub",
		FormatRequested: firstNonEmpty(l.Format, h.Format),
		State:           "active",
		BorrowedAt:      l.BorrowedAt.UTC().Format(store.TimeFormat),
		AutoReturn:      e.DB == nil || e.DB.SettingBool(ctx, "loans.auto_return", true),
		Data:            "{}",
	}
	if row.BorrowedAt == "" || strings.HasPrefix(row.BorrowedAt, "0001-") {
		row.BorrowedAt = e.Clock().Format(store.TimeFormat)
	}
	if l.ExpiresAt != nil {
		s := l.ExpiresAt.UTC().Format(store.TimeFormat)
		row.ExpiresAt = &s
	}
	if book != nil && book.ID > 0 {
		bid := book.ID
		row.BookID = &bid
	}
	if err := e.DB.CreateLoan(ctx, row); err != nil {
		return nil, err
	}
	limit := int64(QuotaLimit(e, cred, p.Kind()))
	if _, err := e.DB.AddQuotaUsage(ctx, cred.ID, p.Kind(), e.Today(), 1, limit); err != nil {
		e.logf("loan quota increment failed: %v", err)
	}
	e.history(ctx, row, "borrowed", map[string]any{
		"format": row.FormatRequested, "expires_at": strPtrVal(row.ExpiresAt),
	})
	return row, nil
}

func bookTitle(b *BookRef) string {
	if b == nil {
		return ""
	}
	return b.Title
}
func bookAuthor(b *BookRef) string {
	if b == nil {
		return ""
	}
	return b.Author
}
func bookSeries(b *BookRef) string {
	if b == nil {
		return ""
	}
	return b.Series
}
func firstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if v != "" {
			return v
		}
	}
	return ""
}
func strPtrVal(p *string) string {
	if p == nil {
		return ""
	}
	return *p
}

// history writes one lending history row (never containing secrets).
func (e *Env) history(ctx context.Context, row *store.Loan, eventType string, extra map[string]any) {
	if e == nil || e.DB == nil || row == nil {
		return
	}
	data := map[string]any{
		"loan_id":       row.ID,
		"credential_id": row.CredentialID,
		"source":        row.Source,
		"title_id":      row.TitleID,
		"card_id":       row.CardID,
		"format":        row.Format,
	}
	for k, v := range extra {
		data[k] = v
	}
	raw, _ := json.Marshal(data)
	h := &store.History{
		BookID: row.BookID, Series: row.Series, Title: row.Title, Num: "",
		EventType: eventType, Source: row.Source, DownloadID: row.TitleID, Data: string(raw),
	}
	if err := e.DB.CreateHistory(ctx, h); err != nil {
		e.logf("history %s failed: %v", eventType, err)
	}
}

// ProviderFromLoan loads the credential for a stored loan and builds its provider.
func (e *Env) ProviderFromLoan(ctx context.Context, row *store.Loan) (Provider, *Cred, error) {
	if row.CredentialID == nil {
		return nil, nil, errors.New("loan has no credential")
	}
	crow, err := e.DB.GetCredential(ctx, *row.CredentialID)
	if err != nil {
		return nil, nil, err
	}
	cred, err := e.NewCred(crow)
	if err != nil {
		return nil, nil, err
	}
	p, err := Build(e, cred)
	if err != nil {
		return nil, nil, err
	}
	return p, cred, nil
}

// LoanFromRow converts a stored loan row to the provider Loan shape.
func LoanFromRow(row *store.Loan) *Loan {
	l := &Loan{
		ExternalID: row.ExternalID,
		TitleID:    row.TitleID,
		CardID:     row.CardID,
		LibraryKey: row.LibraryKey,
		Format:     firstNonEmpty(row.FormatRequested, row.Format),
		Title:      row.Title,
		Author:     row.Author,
	}
	if t, err := time.Parse(store.TimeFormat, row.BorrowedAt); err == nil {
		l.BorrowedAt = t
	}
	if row.ExpiresAt != nil {
		if t, err := time.Parse(store.TimeFormat, *row.ExpiresAt); err == nil {
			l.ExpiresAt = &t
		}
	}
	return l
}

// FulfilLoan downloads a loan's artifact and imports it (epub) or hands an
// .acsm to the ACSM fulfiller. It records loan_downloaded / loan_imported or
// failure history and updates the loan row.
func (e *Env) FulfilLoan(ctx context.Context, p Provider, cred *Cred, row *store.Loan, book *BookRef, log func(string)) (imported bool, artifactKind string, err error) {
	if log == nil {
		log = func(string) {}
	}
	if book == nil && row.BookID != nil {
		if b, berr := e.DB.GetBook(ctx, *row.BookID); berr == nil {
			book = &BookRef{ID: b.ID, Title: b.Title, Author: b.Author, Series: b.Series,
				SeriesIndex: b.SeriesIndexRaw, ISBN: b.ISBN}
		}
	}
	if book == nil {
		book = &BookRef{Title: row.Title, Author: row.Author, Series: row.Series}
	}
	workdir := e.WorkDir
	if workdir == "" {
		workdir = filepath.Join(os.TempDir(), fmt.Sprintf("librarry-loan-%d", row.ID))
	} else {
		workdir = filepath.Join(workdir, fmt.Sprintf("loan-%d", row.ID))
	}
	_ = os.MkdirAll(workdir, 0o700)

	pl := LoanFromRow(row)
	art, derr := p.Download(ctx, pl, DownloadOptions{WorkDir: workdir, Format: pl.Format})
	if derr != nil {
		reason := Scrub(cred, derr.Error())
		return e.failLoan(ctx, row, "download_failed", reason)
	}
	if art == nil {
		return e.failLoan(ctx, row, "download_failed", "no artifact returned")
	}
	artifactKind = art.Kind
	switch art.Kind {
	case "acsm":
		e.history(ctx, row, "loan_downloaded", map[string]any{"path": art.File, "kind": "acsm"})
		if e.ACSM == nil {
			return e.failLoan(ctx, row, "download_failed", "acsm fulfiller not configured")
		}
		res, ferr := e.ACSM.Fulfill(ctx, &ACSMRequest{
			LoanID: row.ID, Path: art.File, Title: book.Title, Author: book.Author,
			Series: book.Series, Num: book.SeriesIndex,
			Filename: firstNonEmpty(art.Filename, filepath.Base(art.File)),
			WorkDir:  workdir,
		}, log)
		if ferr != nil {
			reason := Scrub(cred, ferr.Error())
			return e.failLoan(ctx, row, "import_failed", reason)
		}
		if res != nil && res.Status == "imported" {
			e.markImported(ctx, row, &store.File{Path: res.Path}, book, "acsm")
			return true, "acsm", nil
		}
		// pending / importing / disabled: watcher fulfils later; keep active.
		row.LastError = ""
		if res != nil && res.Path != "" {
			data := row.Data
			if data == "" || data == "{}" {
				data = fmt.Sprintf(`{"acsm_path":%q}`, res.Path)
				row.Data = data
			}
		}
		_ = e.DB.UpdateLoan(ctx, row)
		return false, "acsm", nil
	case "epub":
		e.history(ctx, row, "loan_downloaded", map[string]any{"path": art.File, "kind": "epub"})
		if e.Ingest == nil {
			return e.failLoan(ctx, row, "import_failed", "ingest pipeline not configured")
		}
		item := book.itemMap()
		state := map[string]any{"ext": "epub", "source": row.Source}
		ingRes, ierr := e.Ingest(item, art.File, state, log)
		if ierr != nil {
			reason := Scrub(cred, ierr.Error())
			return e.failLoan(ctx, row, "import_failed", reason)
		}
		libraryPath := ""
		if ingRes != nil {
			if s, ok := ingRes["library_path"].(string); ok {
				libraryPath = s
			}
		}
		if libraryPath == "" {
			return e.failLoan(ctx, row, "import_failed", "ingest returned no library path")
		}
		var size *int64
		if ingRes != nil {
			if sz, ok := ingRes["library_size"].(float64); ok && sz > 0 {
				n := int64(sz)
				size = &n
			}
		}
		if size == nil {
			if st, serr := os.Stat(libraryPath); serr == nil {
				n := st.Size()
				size = &n
			}
		}
		e.markImported(ctx, row, &store.File{Path: libraryPath, Size: size}, book, "epub")
		return true, "epub", nil
	default:
		return e.failLoan(ctx, row, "download_failed", "unknown artifact kind "+art.Kind)
	}
}

func (e *Env) failLoan(ctx context.Context, row *store.Loan, eventType, reason string) (bool, string, error) {
	row.LastError = reason
	row.Attempts++
	_ = e.DB.UpdateLoan(ctx, row)
	e.history(ctx, row, eventType, map[string]any{"reason": reason})
	return false, "", errors.New(reason)
}

func (e *Env) markImported(ctx context.Context, row *store.Loan, f *store.File, book *BookRef, kind string) {
	now := e.Clock().Format(store.TimeFormat)
	row.ImportedAt = &now
	row.LastError = ""
	row.Format = "epub"
	if book != nil && book.ID > 0 {
		bid := book.ID
		row.BookID = &bid
		e.upsertFile(ctx, bid, f, kind)
		if b, err := e.DB.GetBook(ctx, bid); err == nil && b.Status != "imported" {
			b.Status = "imported"
			_ = e.DB.UpdateBook(ctx, b)
		}
	}
	_ = e.DB.UpdateLoan(ctx, row)
	e.history(ctx, row, "loan_imported", map[string]any{"path": f.Path})
}

func (e *Env) upsertFile(ctx context.Context, bookID int64, f *store.File, kind string) {
	if f.Path == "" {
		return
	}
	format := "epub"
	if strings.HasSuffix(strings.ToLower(f.Path), ".pdf") {
		format = "pdf"
	}
	format = firstNonEmpty(f.Format, format)
	if existing, err := e.DB.GetFileByPath(ctx, f.Path); err == nil && existing != nil {
		existing.BookID = bookID
		existing.Format = format
		if f.Size != nil {
			existing.Size = f.Size
		}
		existing.Source = "loan"
		existing.ExistsFlag = true
		existing.Verified = true
		_ = e.DB.UpdateFile(ctx, existing)
		return
	}
	nf := &store.File{
		BookID: bookID, Path: f.Path, Relpath: f.Relpath, Format: format, Size: f.Size,
		Source: "loan", ExistsFlag: true, Verified: true,
	}
	_ = e.DB.CreateFile(ctx, nf)
}

// ReturnLoan returns a loan via the provider and marks it returned.
func (e *Env) ReturnLoan(ctx context.Context, p Provider, cred *Cred, row *store.Loan, force bool) error {
	if row.State != "active" {
		return errors.New("loan is not active")
	}
	var rerr error
	if force {
		rerr = nil
	} else {
		rerr = p.Return(ctx, LoanFromRow(row))
		if rerr != nil && errors.Is(rerr, ErrUnsupported) {
			rerr = nil
		}
	}
	if rerr != nil {
		reason := Scrub(cred, rerr.Error())
		row.LastError = reason
		row.Attempts++
		if row.Attempts >= 5 {
			row.State = "failed"
			e.history(ctx, row, "loan_failed", map[string]any{"reason": "return_failed"})
		}
		_ = e.DB.UpdateLoan(ctx, row)
		return rerr
	}
	now := e.Clock().Format(store.TimeFormat)
	row.State = "returned"
	row.ReturnedAt = &now
	row.LastError = ""
	_ = e.DB.UpdateLoan(ctx, row)
	e.history(ctx, row, "loan_returned", nil)
	return nil
}

// RenewLoan renews an active loan via the provider.
func (e *Env) RenewLoan(ctx context.Context, p Provider, cred *Cred, row *store.Loan, days int) error {
	l, err := p.Renew(ctx, LoanFromRow(row), days)
	if err != nil {
		return err
	}
	if l != nil && l.ExpiresAt != nil {
		s := l.ExpiresAt.UTC().Format(store.TimeFormat)
		row.ExpiresAt = &s
	}
	row.RenewedCount++
	row.LastError = ""
	_ = e.DB.UpdateLoan(ctx, row)
	e.history(ctx, row, "loan_renewed", map[string]any{"expires_at": strPtrVal(row.ExpiresAt)})
	return nil
}

// ExpireLoan marks a loan expired (or returned when provider confirms gone).
func (e *Env) ExpireLoan(ctx context.Context, row *store.Loan, eventType string) {
	now := e.Clock().Format(store.TimeFormat)
	if eventType == "" {
		eventType = "loan_expired"
	}
	if eventType == "loan_returned" {
		row.State = "returned"
		row.ReturnedAt = &now
	} else {
		row.State = "expired"
		if row.ReturnedAt == nil {
			row.ReturnedAt = &now
		}
	}
	_ = e.DB.UpdateLoan(ctx, row)
	e.history(ctx, row, eventType, nil)
}

// AsNumber converts a string series index to an int when possible.
func AsNumber(s string) (int, bool) {
	n, err := strconv.Atoi(strings.TrimSpace(s))
	if err != nil {
		return 0, false
	}
	return n, true
}
