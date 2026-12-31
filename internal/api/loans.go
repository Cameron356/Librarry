package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/Cameron356/librarry/internal/lending"
	"github.com/Cameron356/librarry/internal/store"
)

// ---- credential test (per-kind) ----

func testResultMap(r lending.TestResult, elapsed int64) map[string]any {
	status := r.Status
	if r.OK {
		status = "ok"
	}
	if status == "" {
		status = "error"
	}
	out := map[string]any{
		"ok": r.OK, "status": status, "message": r.Message, "elapsed_ms": elapsed,
	}
	if r.Quota != nil {
		out["quota"] = map[string]any{"limit": r.Quota.Limit, "used": r.Quota.Used, "day": r.Quota.Day}
	} else {
		out["quota"] = nil
	}
	if r.Details != nil {
		out["details"] = r.Details
	} else {
		out["details"] = map[string]any{}
	}
	return out
}

func (s *Server) handleTestCredential(w http.ResponseWriter, r *http.Request) {
	id, ok := parsePathID(r, "id")
	if !ok {
		writeError(w, r, http.StatusBadRequest, "bad_request", "invalid credential id", nil)
		return
	}
	c, err := s.DB.GetCredential(r.Context(), id)
	if err != nil {
		if isNotExist(err) {
			writeError(w, r, http.StatusNotFound, "not_found", "credential not found", nil)
			return
		}
		s.internalError(w, r, err)
		return
	}
	start := time.Now()
	env := s.lendingEnv()
	cred, cerr := env.NewCred(c)
	var res map[string]any
	if cerr != nil {
		res = testResultMap(lending.TestResult{OK: false, Status: "error", Message: "credential decode failed"}, 0)
	} else if s.Lending != nil {
		tr := s.Lending.TestCredential(r.Context(), cred)
		res = testResultMap(tr, time.Since(start).Milliseconds())
	} else if lending.IsLendingKind(c.Kind) || c.Kind == "hoopla_card" {
		tr := s.testCredentialResult(r.Context(), c, cred)
		// Fall back to the stored quota row when the provider didn't fill it.
		if tr.Quota == nil {
			if q := s.DB.QuotaForCredential(r.Context(), c.ID); q != nil {
				tr.Quota = &lending.QuotaInfo{Limit: int(q.Limit), Used: int(q.Used), Day: q.Day}
			}
		}
		res = testResultMap(tr, time.Since(start).Milliseconds())
	} else if c.Kind == "zlib_phone" {
		tr := s.zlibPhoneGateTest(r.Context())
		res = testResultMap(tr, time.Since(start).Milliseconds())
	} else {
		res = s.legacyTestCredentialInner(r.Context(), c)
		res["elapsed_ms"] = time.Since(start).Milliseconds()
	}
	status := res["status"].(string)
	msg, _ := res["message"].(string)
	okv, _ := res["ok"].(bool)
	_ = s.DB.SetCredentialTest(r.Context(), c.ID, status, msg, okv)
	writeJSON(w, http.StatusOK, res)
}

// ---- sources registry ----

func (s *Server) handleSources(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	creds, _ := s.DB.ListCredentials(ctx, "")
	byKind := map[string][]store.Credential{}
	for i := range creds {
		c := creds[i]
		byKind[c.Kind] = append(byKind[c.Kind], c)
	}
	items := []map[string]any{}
	for _, meta := range lending.Metas() {
		kind := meta.Kind
		fields := []map[string]any{}
		for _, f := range lending.KindSchema(kind) {
			fields = append(fields, map[string]any{
				"name": f.Name, "scope": f.Scope, "type": f.Type, "required": f.Required,
				"secret": f.Secret, "help": f.Help, "default": f.Default,
			})
		}
		caps := meta.Capabilities
		if caps == nil {
			caps = []string{}
		}
		enabled := []store.Credential{}
		usable := false
		firstID := any(nil)
		reason := ""
		credList := []map[string]any{}
		for _, c := range byKind[kind] {
			if !c.Enabled {
				continue
			}
			enabled = append(enabled, c)
			credList = append(credList, map[string]any{
				"id": c.ID, "label": c.Label, "status": c.Status, "priority": c.Priority,
				"quota": s.DB.QuotaForCredential(ctx, c.ID),
			})
			switch c.Status {
			case "login_failed", "quota_exhausted", "disabled", "unsupported":
				continue
			}
			if meta.Implemented {
				usable = true
				if firstID == nil {
					firstID = c.ID
				}
			}
		}
		// libgen and owned have no credential requirement.
		if kind == "libgen" || kind == "owned" {
			usable = meta.Implemented
			firstID = nil
		}
		if !meta.Implemented {
			reason = meta.UnsupportedReason
		} else if lending.IsLendingKind(kind) && !usable && len(enabled) > 0 {
			reason = enabled[0].StatusMessage
		}
		items = append(items, map[string]any{
			"kind": kind, "label": meta.Label, "description": meta.Description,
			"fields": fields, "capabilities": caps,
			"implemented": meta.Implemented, "usable": usable,
			"credential_id": firstID, "reason": reason,
			"credentials": credList,
		})
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": items})
}

// ---- loan JSON ----

func (s *Server) credLabel(ctx context.Context, cache map[int64]string, id *int64) string {
	if id == nil {
		return ""
	}
	if v, ok := cache[*id]; ok {
		return v
	}
	label := ""
	if c, err := s.DB.GetCredential(ctx, *id); err == nil {
		label = c.Label
	}
	cache[*id] = label
	return label
}

func loanJSON(l *store.Loan, label string) map[string]any {
	return map[string]any{
		"id": l.ID, "source": l.Source, "credential_id": l.CredentialID, "credential_label": label,
		"book_id": l.BookID, "library_key": l.LibraryKey, "card_id": l.CardID, "title_id": l.TitleID,
		"external_id": l.ExternalID, "title": l.Title, "author": l.Author, "series": l.Series,
		"format": l.Format, "format_requested": l.FormatRequested, "state": l.State,
		"borrowed_at": l.BorrowedAt, "expires_at": l.ExpiresAt, "returned_at": l.ReturnedAt,
		"imported_at": l.ImportedAt, "auto_return": l.AutoReturn, "renewed_count": l.RenewedCount,
		"hold_id": l.HoldID, "last_error": l.LastError, "data": jsonValueOr(l.Data, "{}"),
	}
}

func holdJSON(h *store.Hold, label string) map[string]any {
	return map[string]any{
		"id": h.ID, "source": h.Source, "credential_id": h.CredentialID, "credential_label": label,
		"book_id": h.BookID, "library_key": h.LibraryKey, "card_id": h.CardID, "title_id": h.TitleID,
		"hold_id": h.HoldID, "title": h.Title, "author": h.Author, "format": h.Format,
		"state": h.State, "position": h.Position, "wait_days": h.WaitDays,
		"placed_at": h.PlacedAt, "ready_at": h.ReadyAt, "borrowed_at": h.BorrowedAt,
		"cancelled_at": h.CancelledAt, "last_synced_at": h.LastSyncedAt, "data": jsonValueOr(h.Data, "{}"),
	}
}

// ---- GET /loans ----

func (s *Server) handleListLoans(w http.ResponseWriter, r *http.Request) {
	page, pageSize, offset, err := parsePage(r)
	if err != nil {
		writeError(w, r, http.StatusBadRequest, "bad_request", err.Error(), nil)
		return
	}
	q := r.URL.Query()
	credID, err := parseInt64Query(r, "credential_id")
	if err != nil {
		writeError(w, r, http.StatusBadRequest, "bad_request", err.Error(), nil)
		return
	}
	bookID, err := parseInt64Query(r, "book_id")
	if err != nil {
		writeError(w, r, http.StatusBadRequest, "bad_request", err.Error(), nil)
		return
	}
	state := q.Get("state")
	if state != "" {
		switch state {
		case "active", "returned", "expired", "failed":
		default:
			writeError(w, r, http.StatusBadRequest, "bad_request", "invalid state filter", nil)
			return
		}
	}
	items, total, err := s.DB.ListLoans(r.Context(), store.LoanFilter{
		State: state, Source: q.Get("source"), CredentialID: credID, BookID: bookID,
		DueBefore: q.Get("due_before"), Limit: pageSize, Offset: offset,
	})
	if err != nil {
		s.internalError(w, r, err)
		return
	}
	cache := map[int64]string{}
	out := make([]map[string]any, 0, len(items))
	for i := range items {
		out = append(out, loanJSON(&items[i], s.credLabel(r.Context(), cache, items[i].CredentialID)))
	}
	writeCollection(w, page, pageSize, total, out)
}

func (s *Server) handleGetLoan(w http.ResponseWriter, r *http.Request) {
	id, ok := parsePathID(r, "id")
	if !ok {
		writeError(w, r, http.StatusBadRequest, "bad_request", "invalid loan id", nil)
		return
	}
	l, err := s.DB.GetLoan(r.Context(), id)
	if err != nil {
		if isNotExist(err) {
			writeError(w, r, http.StatusNotFound, "not_found", "loan not found", nil)
			return
		}
		s.internalError(w, r, err)
		return
	}
	cache := map[int64]string{}
	writeJSON(w, http.StatusOK, loanJSON(l, s.credLabel(r.Context(), cache, l.CredentialID)))
}

func (s *Server) handleDeleteLoan(w http.ResponseWriter, r *http.Request) {
	id, ok := parsePathID(r, "id")
	if !ok {
		writeError(w, r, http.StatusBadRequest, "bad_request", "invalid loan id", nil)
		return
	}
	l, err := s.DB.GetLoan(r.Context(), id)
	if err != nil {
		if isNotExist(err) {
			writeError(w, r, http.StatusNotFound, "not_found", "loan not found", nil)
			return
		}
		s.internalError(w, r, err)
		return
	}
	if l.State == "active" {
		writeError(w, r, http.StatusConflict, "conflict", "loan is active", map[string]any{"code": "loan_active"})
		return
	}
	if err := s.DB.DeleteLoan(r.Context(), id); err != nil {
		if isNotExist(err) {
			writeError(w, r, http.StatusNotFound, "not_found", "loan not found", nil)
			return
		}
		s.internalError(w, r, err)
		return
	}
	writeNoContent(w)
}

// ---- POST /loans/{id}/return ----

func (s *Server) handleReturnLoan(w http.ResponseWriter, r *http.Request) {
	id, ok := parsePathID(r, "id")
	if !ok {
		writeError(w, r, http.StatusBadRequest, "bad_request", "invalid loan id", nil)
		return
	}
	var body struct {
		Force bool `json:"force"`
	}
	if r.Body != nil && r.ContentLength != 0 {
		if err := decodeJSON(r, &body); err != nil && !strings.Contains(err.Error(), "required") {
			s.badBody(w, r, err)
			return
		}
	}
	l, err := s.DB.GetLoan(r.Context(), id)
	if err != nil {
		if isNotExist(err) {
			writeError(w, r, http.StatusNotFound, "not_found", "loan not found", nil)
			return
		}
		s.internalError(w, r, err)
		return
	}
	if l.State != "active" {
		writeError(w, r, http.StatusConflict, "conflict", "loan is not active", map[string]any{"code": "not_active"})
		return
	}
	env := s.lendingEnv()
	p, cred, perr := env.ProviderFromLoan(r.Context(), l)
	if perr != nil && !body.Force {
		writeError(w, r, http.StatusBadGateway, "provider_error", perr.Error(), map[string]any{"retryable": true})
		return
	}
	if p != nil {
		unlock := env.LockCred(cred.ID)
		err = env.ReturnLoan(r.Context(), p, cred, l, body.Force)
		unlock()
	} else {
		err = env.ReturnLoan(r.Context(), unsupportedProvider{source: l.Source}, cred, l, true)
	}
	if err != nil {
		writeError(w, r, http.StatusBadGateway, "provider_error", err.Error(), map[string]any{"retryable": true})
		return
	}
	fresh, _ := s.DB.GetLoan(r.Context(), id)
	cache := map[int64]string{}
	writeJSON(w, http.StatusOK, loanJSON(fresh, s.credLabel(r.Context(), cache, fresh.CredentialID)))
}

// unsupportedProvider is a no-op provider used only when the credential is
// gone (force-return path).
type unsupportedProvider struct{ source string }

func (u unsupportedProvider) Kind() string { return u.source }
func (u unsupportedProvider) Capabilities() lending.Capabilities {
	return lending.Capabilities{}
}
func (u unsupportedProvider) Test(ctx context.Context, c *lending.Cred) lending.TestResult {
	return lending.TestResult{Status: "unsupported"}
}
func (u unsupportedProvider) Search(ctx context.Context, q lending.Query) ([]lending.Holding, error) {
	return nil, lending.ErrUnsupported
}
func (u unsupportedProvider) Borrow(ctx context.Context, r lending.BorrowRequest) (*lending.Loan, error) {
	return nil, lending.ErrUnsupported
}
func (u unsupportedProvider) Download(ctx context.Context, l *lending.Loan, opts lending.DownloadOptions) (*lending.Artifact, error) {
	return nil, lending.ErrUnsupported
}
func (u unsupportedProvider) Return(ctx context.Context, l *lending.Loan) error { return nil }
func (u unsupportedProvider) Renew(ctx context.Context, l *lending.Loan, days int) (*lending.Loan, error) {
	return nil, lending.ErrUnsupported
}
func (u unsupportedProvider) Sync(ctx context.Context) (*lending.AccountState, error) {
	return &lending.AccountState{}, nil
}
func (u unsupportedProvider) Holds(ctx context.Context) ([]lending.Hold, error) {
	return nil, lending.ErrUnsupported
}
func (u unsupportedProvider) PlaceHold(ctx context.Context, titleID, format string) (*lending.Hold, error) {
	return nil, lending.ErrUnsupported
}
func (u unsupportedProvider) CancelHold(ctx context.Context, h *lending.Hold) error {
	return lending.ErrUnsupported
}
func (u unsupportedProvider) Quota(ctx context.Context) (*lending.QuotaInfo, error) {
	return nil, lending.ErrUnsupported
}

// ---- POST /loans/{id}/renew ----

func (s *Server) handleRenewLoan(w http.ResponseWriter, r *http.Request) {
	id, ok := parsePathID(r, "id")
	if !ok {
		writeError(w, r, http.StatusBadRequest, "bad_request", "invalid loan id", nil)
		return
	}
	var body struct {
		Days int `json:"days"`
	}
	if r.Body != nil && r.ContentLength != 0 {
		if err := decodeJSON(r, &body); err != nil && !strings.Contains(err.Error(), "required") {
			s.badBody(w, r, err)
			return
		}
	}
	l, err := s.DB.GetLoan(r.Context(), id)
	if err != nil {
		if isNotExist(err) {
			writeError(w, r, http.StatusNotFound, "not_found", "loan not found", nil)
			return
		}
		s.internalError(w, r, err)
		return
	}
	if l.State != "active" {
		writeError(w, r, http.StatusConflict, "conflict", "loan is not active", map[string]any{"code": "not_active"})
		return
	}
	env := s.lendingEnv()
	p, cred, perr := env.ProviderFromLoan(r.Context(), l)
	if perr != nil {
		writeError(w, r, http.StatusConflict, "not_renewable", perr.Error(), map[string]any{"code": "not_renewable"})
		return
	}
	unlock := env.LockCred(cred.ID)
	rerr := env.RenewLoan(r.Context(), p, cred, l, body.Days)
	unlock()
	if rerr != nil {
		var be *lending.BorrowError
		if errors.Is(rerr, lending.ErrUnsupported) || (errors.As(rerr, &be) && be.Code == "not_renewable") ||
			strings.Contains(strings.ToLower(rerr.Error()), "renew") {
			writeError(w, r, http.StatusConflict, "not_renewable", "loan cannot be renewed", map[string]any{"code": "not_renewable"})
			return
		}
		writeError(w, r, http.StatusBadGateway, "provider_error", rerr.Error(), map[string]any{"retryable": true})
		return
	}
	fresh, _ := s.DB.GetLoan(r.Context(), id)
	cache := map[int64]string{}
	writeJSON(w, http.StatusOK, loanJSON(fresh, s.credLabel(r.Context(), cache, fresh.CredentialID)))
}

// ---- POST /loans/{id}/download ----

func (s *Server) handleDownloadLoan(w http.ResponseWriter, r *http.Request) {
	id, ok := parsePathID(r, "id")
	if !ok {
		writeError(w, r, http.StatusBadRequest, "bad_request", "invalid loan id", nil)
		return
	}
	var body struct {
		Force bool `json:"force"`
	}
	if r.Body != nil && r.ContentLength != 0 {
		if err := decodeJSON(r, &body); err != nil && !strings.Contains(err.Error(), "required") {
			s.badBody(w, r, err)
			return
		}
	}
	l, err := s.DB.GetLoan(r.Context(), id)
	if err != nil {
		if isNotExist(err) {
			writeError(w, r, http.StatusNotFound, "not_found", "loan not found", nil)
			return
		}
		s.internalError(w, r, err)
		return
	}
	if l.State != "active" {
		writeError(w, r, http.StatusConflict, "conflict", "loan is not active", map[string]any{"code": "not_active"})
		return
	}
	cache := map[int64]string{}
	label := s.credLabel(r.Context(), cache, l.CredentialID)
	if l.ImportedAt != nil && !body.Force {
		writeJSON(w, http.StatusOK, map[string]any{
			"loan": loanJSON(l, label), "imported": true,
			"artifact": map[string]any{"kind": "epub", "format": l.Format},
		})
		return
	}
	env := s.lendingEnv()
	p, cred, perr := env.ProviderFromLoan(r.Context(), l)
	if perr != nil {
		writeJSON(w, http.StatusOK, map[string]any{
			"loan": loanJSON(l, label), "imported": false,
			"artifact": map[string]any{"kind": "", "format": l.Format},
			"error":    perr.Error(),
		})
		return
	}
	unlock := env.LockCred(cred.ID)
	imported, artKind, ferr := env.FulfilLoan(r.Context(), p, cred, l, nil, nil)
	unlock()
	fresh, _ := s.DB.GetLoan(r.Context(), id)
	resp := map[string]any{
		"loan": loanJSON(fresh, label), "imported": imported,
		"artifact": map[string]any{"kind": artKind, "format": l.FormatRequested},
	}
	if ferr != nil {
		resp["error"] = ferr.Error()
	}
	writeJSON(w, http.StatusOK, resp)
}

// ---- quota ----

func (s *Server) handleLoansQuota(w http.ResponseWriter, r *http.Request) {
	day := time.Now().UTC().Format("2006-01-02")
	if s.Now != nil {
		day = s.now().UTC().Format("2006-01-02")
	}
	rows, err := s.DB.ListQuotaToday(r.Context(), day)
	if err != nil {
		s.internalError(w, r, err)
		return
	}
	items := make([]map[string]any, 0, len(rows))
	for _, q := range rows {
		items = append(items, map[string]any{
			"credential_id": q.CredentialID, "source": q.Source, "day": q.Day,
			"used": q.Used, "limit": q.Limit, "remaining": q.Remaining,
		})
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": items})
}

// ---- holds ----

func (s *Server) handleListHolds(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	credID, err := parseInt64Query(r, "credential_id")
	if err != nil {
		writeError(w, r, http.StatusBadRequest, "bad_request", err.Error(), nil)
		return
	}
	holds, err := s.DB.ListHolds(r.Context(), store.HoldFilter{
		State: q.Get("state"), Source: q.Get("source"), CredentialID: credID, Limit: 500,
	})
	if err != nil {
		s.internalError(w, r, err)
		return
	}
	cache := map[int64]string{}
	items := make([]map[string]any, 0, len(holds))
	for i := range holds {
		items = append(items, holdJSON(&holds[i], s.credLabel(r.Context(), cache, holds[i].CredentialID)))
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": items})
}

func (s *Server) handleCreateHold(w http.ResponseWriter, r *http.Request) {
	var body struct {
		BookID       *int64 `json:"book_id"`
		TitleID      string `json:"title_id"`
		CredentialID *int64 `json:"credential_id"`
		Format       string `json:"format"`
		Title        string `json:"title"`
		Author       string `json:"author"`
	}
	if err := decodeJSON(r, &body); err != nil {
		s.badBody(w, r, err)
		return
	}
	titleID := strings.TrimSpace(body.TitleID)
	if titleID == "" && body.BookID == nil {
		writeError(w, r, http.StatusUnprocessableEntity, "validation_failed", "title_id or book_id is required",
			map[string]any{"field": "title_id"})
		return
	}
	var book *store.Book
	if body.BookID != nil {
		b, berr := s.DB.GetBook(r.Context(), *body.BookID)
		if berr != nil {
			if isNotExist(berr) {
				writeError(w, r, http.StatusNotFound, "not_found", "book not found", nil)
				return
			}
			s.internalError(w, r, berr)
			return
		}
		book = b
	}
	env := s.lendingEnv()
	var row *store.Credential
	if body.CredentialID != nil {
		c, cerr := s.DB.GetCredential(r.Context(), *body.CredentialID)
		if cerr != nil {
			if isNotExist(cerr) {
				writeError(w, r, http.StatusNotFound, "not_found", "credential not found", nil)
				return
			}
			s.internalError(w, r, cerr)
			return
		}
		row = c
	} else {
		for _, kind := range lending.LendingKinds() {
			list, _ := s.DB.ListCredentials(r.Context(), kind)
			for i := range list {
				if list[i].Enabled && list[i].Status != "login_failed" && list[i].Status != "quota_exhausted" {
					row = &list[i]
					break
				}
			}
			if row != nil {
				break
			}
		}
	}
	if row == nil {
		writeError(w, r, http.StatusUnprocessableEntity, "validation_failed", "no lending credential configured",
			map[string]any{"field": "credential_id"})
		return
	}
	cred, cerr := env.NewCred(row)
	if cerr != nil {
		s.internalError(w, r, cerr)
		return
	}
	p, berr := lending.Build(env, cred)
	if berr != nil {
		writeError(w, r, http.StatusUnprocessableEntity, "validation_failed", "credential cannot place holds",
			map[string]any{"field": "credential_id"})
		return
	}
	if titleID == "" {
		titleID = "book:" + strconv.FormatInt(*body.BookID, 10)
	}
	// Existing open hold?
	list, _ := s.DB.ListHolds(r.Context(), store.HoldFilter{CredentialID: &row.ID, Limit: 1000})
	for i := range list {
		h := list[i]
		if h.Source == p.Kind() && h.TitleID == titleID && (h.State == "waiting" || h.State == "ready") {
			writeError(w, r, http.StatusConflict, "conflict", "hold already exists", map[string]any{"code": "hold_exists"})
			return
		}
	}
	unlock := env.LockCred(row.ID)
	ph, herr := p.PlaceHold(r.Context(), titleID, body.Format)
	unlock()
	if herr != nil {
		var be *lending.BorrowError
		if errors.As(herr, &be) && be.Code == "hold_exists" {
			writeError(w, r, http.StatusConflict, "conflict", "hold already exists", map[string]any{"code": "hold_exists"})
			return
		}
		writeError(w, r, http.StatusBadGateway, "provider_error", herr.Error(), map[string]any{"retryable": true})
		return
	}
	title := firstNonEmpty(ph.Title, body.Title)
	author := firstNonEmpty(ph.Author, body.Author)
	if book != nil {
		if title == "" {
			title = book.Title
		}
		if author == "" {
			author = book.Author
		}
	}
	hrow := &store.Hold{
		CredentialID: &row.ID, BookID: body.BookID, Source: p.Kind(),
		LibraryKey: firstNonEmpty(ph.Library, cred.Setting("library_key")), CardID: ph.CardID,
		TitleID: titleID, HoldID: firstNonEmpty(ph.HoldID, titleID), Title: title, Author: author,
		Format: firstNonEmpty(ph.Format, body.Format), State: "waiting",
	}
	if ph.WaitDays > 0 {
		wd := int64(ph.WaitDays)
		hrow.WaitDays = &wd
	}
	nowStr := s.now().UTC().Format(store.TimeFormat)
	hrow.LastSyncedAt = &nowStr
	saved, uerr := s.DB.UpsertHold(r.Context(), hrow)
	if uerr != nil {
		s.internalError(w, r, uerr)
		return
	}
	data, _ := json.Marshal(map[string]any{"hold_id": saved.ID, "credential_id": row.ID, "source": p.Kind(), "title_id": titleID})
	_ = s.DB.CreateHistory(r.Context(), &store.History{
		BookID: saved.BookID, Title: saved.Title, EventType: "hold_placed", Source: p.Kind(),
		DownloadID: titleID, Data: string(data),
	})
	cache := map[int64]string{}
	w.Header().Set("Location", "/api/v1/holds/"+itoa(saved.ID))
	writeJSON(w, http.StatusCreated, holdJSON(saved, s.credLabel(r.Context(), cache, saved.CredentialID)))
}

func (s *Server) handleDeleteHold(w http.ResponseWriter, r *http.Request) {
	id, ok := parsePathID(r, "id")
	if !ok {
		writeError(w, r, http.StatusBadRequest, "bad_request", "invalid hold id", nil)
		return
	}
	h, err := s.DB.GetHold(r.Context(), id)
	if err != nil {
		if isNotExist(err) {
			writeError(w, r, http.StatusNotFound, "not_found", "hold not found", nil)
			return
		}
		s.internalError(w, r, err)
		return
	}
	env := s.lendingEnv()
	if h.CredentialID != nil {
		if crow, cerr := s.DB.GetCredential(r.Context(), *h.CredentialID); cerr == nil {
			if cred, cerr2 := env.NewCred(crow); cerr2 == nil {
				if p, perr := lending.Build(env, cred); perr == nil {
					unlock := env.LockCred(cred.ID)
					cerr3 := p.CancelHold(r.Context(), &lending.Hold{
						HoldID: h.HoldID, TitleID: h.TitleID, CardID: h.CardID, State: h.State,
					})
					unlock()
					if cerr3 != nil && !errors.Is(cerr3, lending.ErrUnsupported) {
						writeError(w, r, http.StatusBadGateway, "provider_error", cerr3.Error(), map[string]any{"retryable": true})
						return
					}
				}
			}
		}
	}
	nowStr := s.now().UTC().Format(store.TimeFormat)
	h.State = "cancelled"
	h.CancelledAt = &nowStr
	if err := s.DB.UpdateHold(r.Context(), h); err != nil {
		s.internalError(w, r, err)
		return
	}
	data, _ := json.Marshal(map[string]any{"hold_id": h.ID, "credential_id": h.CredentialID, "source": h.Source, "title_id": h.TitleID})
	_ = s.DB.CreateHistory(r.Context(), &store.History{
		BookID: h.BookID, Title: h.Title, EventType: "hold_cancelled", Source: h.Source,
		DownloadID: h.TitleID, Data: string(data),
	})
	writeNoContent(w)
}

func (s *Server) handleBorrowHold(w http.ResponseWriter, r *http.Request) {
	id, ok := parsePathID(r, "id")
	if !ok {
		writeError(w, r, http.StatusBadRequest, "bad_request", "invalid hold id", nil)
		return
	}
	h, err := s.DB.GetHold(r.Context(), id)
	if err != nil {
		if isNotExist(err) {
			writeError(w, r, http.StatusNotFound, "not_found", "hold not found", nil)
			return
		}
		s.internalError(w, r, err)
		return
	}
	if h.State != "ready" && h.State != "waiting" {
		writeError(w, r, http.StatusConflict, "conflict", "hold is not open", map[string]any{"code": "hold_not_open"})
		return
	}
	env := s.lendingEnv()
	if h.CredentialID == nil {
		writeError(w, r, http.StatusUnprocessableEntity, "validation_failed", "hold has no credential", nil)
		return
	}
	crow, cerr := s.DB.GetCredential(r.Context(), *h.CredentialID)
	if cerr != nil {
		s.internalError(w, r, cerr)
		return
	}
	cred, cerr := env.NewCred(crow)
	if cerr != nil {
		s.internalError(w, r, cerr)
		return
	}
	p, berr := lending.Build(env, cred)
	if berr != nil {
		writeError(w, r, http.StatusUnprocessableEntity, "validation_failed", "provider unavailable", nil)
		return
	}
	unlock := env.LockCred(cred.ID)
	loan, berr := p.Borrow(r.Context(), lending.BorrowRequest{TitleID: h.TitleID, Format: h.Format, Days: cred.SettingInt("loan_days", 21)})
	if berr != nil {
		unlock()
		writeError(w, r, http.StatusBadGateway, "provider_error", berr.Error(), map[string]any{"retryable": true})
		return
	}
	var book *lending.BookRef
	if h.BookID != nil {
		if b, gerr := s.DB.GetBook(r.Context(), *h.BookID); gerr == nil {
			book = &lending.BookRef{ID: b.ID, Title: b.Title, Author: b.Author, Series: b.Series,
				SeriesIndex: b.SeriesIndexRaw, ISBN: b.ISBN}
		}
	}
	if book == nil {
		book = &lending.BookRef{Title: h.Title, Author: h.Author}
	}
	if loan.Title == "" {
		loan.Title = h.Title
	}
	if loan.Author == "" {
		loan.Author = h.Author
	}
	row, rerr := env.RecordBorrow(r.Context(), p, cred, &lending.Holding{
		LibraryKey: h.LibraryKey, TitleID: h.TitleID, Title: h.Title, Author: h.Author, Format: h.Format,
	}, loan, book)
	if rerr != nil {
		unlock()
		s.internalError(w, r, rerr)
		return
	}
	row.HoldID = h.HoldID
	_ = s.DB.UpdateLoan(r.Context(), row)
	_, _, _ = env.FulfilLoan(r.Context(), p, cred, row, book, nil)
	unlock()
	nowStr := s.now().UTC().Format(store.TimeFormat)
	h.State = "borrowed"
	h.BorrowedAt = &nowStr
	_ = s.DB.UpdateHold(r.Context(), h)
	cache := map[int64]string{}
	label := s.credLabel(r.Context(), cache, row.CredentialID)
	writeJSON(w, http.StatusOK, map[string]any{
		"loan": loanJSON(row, label),
		"hold": holdJSON(h, label),
	})
}

// ---- GET /lending/libraries ----

func (s *Server) thunderBase() string {
	base := "https://thunder.api.overdrive.com"
	if s.DB != nil {
		if v := s.DB.SettingString(context.Background(), "libby.thunder_base", ""); v != "" {
			base = v
		}
	}
	return strings.TrimRight(base, "/")
}

type thunderLibrary struct {
	Key           string `json:"key"`
	Name          string `json:"name"`
	WebsiteID     int64  `json:"website_id"`
	FulfillmentID string `json:"fulfillment_id"`
	Type          string `json:"type"`
}

func (s *Server) thunderFetch(ctx context.Context, path string) (int, []byte, error) {
	client := s.HTTPClient
	if client == nil {
		client = &http.Client{Timeout: 15 * time.Second}
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, s.thunderBase()+path, nil)
	if err != nil {
		return 0, nil, err
	}
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", "Librarry/1.0 (librarry)")
	resp, err := client.Do(req)
	if err != nil {
		return 0, nil, err
	}
	defer resp.Body.Close()
	raw, rerr := io.ReadAll(resp.Body)
	if rerr != nil {
		return resp.StatusCode, nil, rerr
	}
	return resp.StatusCode, raw, nil
}

func (s *Server) handleLendingLibraries(w http.ResponseWriter, r *http.Request) {
	q := strings.ToLower(strings.TrimSpace(r.URL.Query().Get("q")))
	key := strings.ToLower(strings.TrimSpace(r.URL.Query().Get("key")))
	if key != "" {
		// Resolve aliases on 404.
		aliases := map[string]string{"pinellas": "pplc", "clearwater": "pplc"}
		if raw := s.DB.SettingString(r.Context(), "libby.library_aliases", ""); raw != "" {
			m := map[string]string{}
			if json.Unmarshal([]byte(raw), &m) == nil {
				for k, v := range m {
					aliases[strings.ToLower(k)] = strings.ToLower(v)
				}
			}
		}
		status, raw, err := s.thunderFetch(r.Context(), "/v2/libraries/"+url.PathEscape(key))
		if err != nil {
			writeError(w, r, http.StatusBadGateway, "provider_error", err.Error(), nil)
			return
		}
		if status == http.StatusNotFound {
			if alias, ok := aliases[key]; ok && alias != key {
				key = alias
				status, raw, err = s.thunderFetch(r.Context(), "/v2/libraries/"+url.PathEscape(key))
				if err != nil {
					writeError(w, r, http.StatusBadGateway, "provider_error", err.Error(), nil)
					return
				}
			}
		}
		if status != 200 {
			writeError(w, r, http.StatusNotFound, "not_found", "unknown library key", nil)
			return
		}
		var body struct {
			ID            string `json:"id"`
			PreferredKey  string `json:"preferredKey"`
			FulfillmentID string `json:"fulfillmentId"`
			WebsiteID     int64  `json:"websiteId"`
			Name          string `json:"name"`
			IsConsortium  bool   `json:"isConsortium"`
		}
		if err := json.Unmarshal(raw, &body); err != nil {
			s.internalError(w, r, err)
			return
		}
		k := firstNonEmpty(body.PreferredKey, body.ID)
		typ := "library"
		if body.IsConsortium {
			typ = "consortium"
		}
		writeJSON(w, http.StatusOK, map[string]any{"items": []thunderLibrary{{
			Key: k, Name: body.Name, WebsiteID: body.WebsiteID,
			FulfillmentID: body.FulfillmentID, Type: typ,
		}}})
		return
	}
	items := []thunderLibrary{}
	for page := 1; page <= 10; page++ {
		status, raw, err := s.thunderFetch(r.Context(), fmt.Sprintf("/v2/libraries?page=%d&perPage=100", page))
		if err != nil {
			writeError(w, r, http.StatusBadGateway, "provider_error", err.Error(), nil)
			return
		}
		if status != 200 {
			writeError(w, r, http.StatusBadGateway, "provider_error", fmt.Sprintf("thunder HTTP %d", status), nil)
			return
		}
		var body struct {
			Items []struct {
				ID            string `json:"id"`
				PreferredKey  string `json:"preferredKey"`
				FulfillmentID string `json:"fulfillmentId"`
				WebsiteID     int64  `json:"websiteId"`
				Name          string `json:"name"`
				IsConsortium  bool   `json:"isConsortium"`
			} `json:"items"`
		}
		if err := json.Unmarshal(raw, &body); err != nil {
			s.internalError(w, r, err)
			return
		}
		if len(body.Items) == 0 {
			break
		}
		for _, it := range body.Items {
			k := firstNonEmpty(it.PreferredKey, it.ID)
			typ := "library"
			if it.IsConsortium {
				typ = "consortium"
			}
			row := thunderLibrary{Key: k, Name: it.Name, WebsiteID: it.WebsiteID,
				FulfillmentID: it.FulfillmentID, Type: typ}
			if q != "" && !strings.Contains(strings.ToLower(row.Name), q) && !strings.Contains(strings.ToLower(row.Key), q) {
				continue
			}
			items = append(items, row)
		}
		if len(body.Items) < 100 {
			break
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": items})
}

var _ = lending.QuotaInfo{}
