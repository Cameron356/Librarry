package jobs

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"time"

	"github.com/Cameron356/librarry/internal/ingest"
	"github.com/Cameron356/librarry/internal/lending"
	"github.com/Cameron356/librarry/internal/lending/acsm"
	"github.com/Cameron356/librarry/internal/lending/browser"
	_ "github.com/Cameron356/librarry/internal/lending/install"
	"github.com/Cameron356/librarry/internal/lending/lcp"
	"github.com/Cameron356/librarry/internal/store"
)

// lendingEnv builds the shared lending.Env for a job run.
func lendingEnv(d *Deps, l *Logger) *lending.Env {
	cfg := activateConfig(d)
	home := "."
	if cfg != nil && cfg.Home != "" {
		home = cfg.Home
	}
	env := &lending.Env{
		DB:      d.DB,
		Cfg:     cfg,
		Box:     d.Box,
		Now:     d.now,
		WorkDir: filepath.Join(home, "work", "loans"),
	}
	if l != nil {
		env.Log = func(format string, args ...any) { l.Logf(format, args...) }
	}
	env.Ingest = func(item map[string]any, localFile string, state map[string]any, log func(string)) (map[string]any, error) {
		if d.Remote != nil {
			return d.Remote.IngestItem(item, localFile, state, log)
		}
		wait := 240
		if d.DB != nil {
			wait = d.DB.SettingInt(context.Background(), "loans.ingest_wait_seconds", 240)
		}
		return ingest.IngestItemWait(item, localFile, state, log, wait)
	}
	mode := "inbox"
	localDir := ""
	helperURL := ""
	lcpCmd := ""
	browserEnabled := true
	browserBinary := ""
	browserProfile := ""
	browserHeadless := true
	browserTimeout := 90
	if d.DB != nil {
		ctx := context.Background()
		mode = d.DB.SettingString(ctx, "loans.acsm_mode", "inbox")
		localDir = d.DB.SettingString(ctx, "loans.acsm_local_dir", "")
		helperURL = d.DB.SettingString(ctx, "loans.acsm_helper_url", "")
		lcpCmd = d.DB.SettingString(ctx, "lending.lcp_cmd", "")
		browserEnabled = d.DB.SettingBool(ctx, "lending.browser_enabled", true)
		browserBinary = d.DB.SettingString(ctx, "lending.browser_binary", "")
		browserProfile = d.DB.SettingString(ctx, "lending.browser_profile_dir", "")
		browserHeadless = d.DB.SettingBool(ctx, "lending.browser_headless", true)
		browserTimeout = d.DB.SettingInt(ctx, "lending.browser_timeout_seconds", 90)
	}
	env.ACSM = acsm.New(env, mode, localDir, helperURL)
	env.LCP = lcp.New(cfg, lcpCmd)
	env.Browser = browser.New(browserEnabled, browserBinary, browserProfile, browserHeadless, browserTimeout)
	env.Notify = func(event, title, message string, data map[string]any) {
		dispatchNotify(context.Background(), d, event, title, message, data)
	}
	return env
}

// lendingCredentialKinds are the credential kinds with lending providers.
func lendingCredentialKinds() []string {
	return []string{"libby_card", "ia_account", "zlib_account"}
}

// providerForRow loads a credential row and builds its provider.
func providerForRow(env *lending.Env, row *store.Credential) (lending.Provider, *lending.Cred, error) {
	cred, err := env.NewCred(row)
	if err != nil {
		return nil, nil, err
	}
	p, err := lending.Build(env, cred)
	if err != nil {
		return nil, cred, err
	}
	return p, cred, nil
}

type lendingCounts struct {
	Attempted int `json:"attempted"`
	Borrowed  int `json:"borrowed"`
	Imported  int `json:"imported"`
	Holds     int `json:"holds"`
	Errors    int `json:"errors"`
	Skipped   int `json:"skipped"`
}

func (c lendingCounts) mapValue() map[string]any {
	return map[string]any{
		"attempted": c.Attempted, "borrowed": c.Borrowed, "imported": c.Imported,
		"holds": c.Holds, "errors": c.Errors, "skipped": c.Skipped,
	}
}

// ---- LoanSync ----

func handleLoanSync(ctx context.Context, j *store.Job, d *Deps, l *Logger) (any, error) {
	activateConfig(d)
	args := parseArgs(j)
	if !settingRawBool(ctx, d.DB, "loans.enabled", true) {
		return map[string]any{"credentials": 0, "loans_synced": 0, "loans_created": 0,
			"loans_returned": 0, "holds_synced": 0, "holds_ready": 0, "errors": 0,
			"message": "loans disabled"}, nil
	}
	dryRun, _ := args["dryRun"].(bool)
	credFilter := int64(0)
	if v, ok := args["credentialId"].(float64); ok {
		credFilter = int64(v)
	}
	env := lendingEnv(d, l)
	now := env.Clock().Format(store.TimeFormat)

	if _, err := d.DB.ResetQuotaStatus(ctx); err != nil {
		l.Logf("reset quota status failed: %v", err)
	}

	creds, loansSynced, loansCreated, loansReturned, holdsSynced, holdsReady, errCount := 0, 0, 0, 0, 0, 0, 0
	for _, kind := range lendingCredentialKinds() {
		rows, err := d.DB.ListCredentials(ctx, kind)
		if err != nil {
			return nil, err
		}
		for i := range rows {
			row := rows[i]
			if !row.Enabled {
				continue
			}
			if credFilter > 0 && row.ID != credFilter {
				continue
			}
			p, cred, perr := providerForRow(env, &row)
			if perr != nil {
				l.Logf("%s credential %d: %v", kind, row.ID, perr)
				continue
			}
			unlock := env.LockCred(row.ID)
			state, serr := p.Sync(ctx)
			if serr != nil {
				errCount++
				msg := lending.Scrub(cred, serr.Error())
				if errors.Is(serr, lending.ErrLoginFailed) || strings.Contains(strings.ToLower(msg), "login") {
					_ = d.DB.SetCredentialTest(ctx, row.ID, "login_failed", msg, false)
					l.Logf("%s credential %d (%s): login failed: %s", kind, row.ID, row.Label, msg)
					dispatchNotify(ctx, d, "health", "Lending login failed",
						fmt.Sprintf("%s credential %q: %s", kind, row.Label, msg),
						map[string]any{"credential_id": row.ID, "kind": kind, "status": "login_failed"})
				} else {
					l.Logf("%s credential %d sync error: %s", kind, row.ID, msg)
				}
				unlock()
				continue
			}
			unlock()
			creds++
			if row.Status == "login_failed" || row.Status == "unknown" {
				_ = d.DB.SetCredentialStatus(ctx, row.ID, "ok", "")
			}
			remote := map[string]bool{}
			reported := state != nil && (len(state.Cards) > 0 || len(state.Loans) > 0 || len(state.Holds) > 0)
			if state != nil {
				for _, rl := range state.Loans {
					titleID := rl.TitleID
					if titleID == "" {
						titleID = rl.ExternalID
					}
					if titleID == "" {
						continue
					}
					remote[titleID] = true
					loansSynced++
					existing, gerr := d.DB.ActiveLoanByTitle(ctx, row.ID, kind, titleID)
					if gerr == nil && existing != nil {
						changed := false
						if rl.ExpiresAt != nil {
							exp := rl.ExpiresAt.UTC().Format(store.TimeFormat)
							if existing.ExpiresAt == nil || *existing.ExpiresAt != exp {
								existing.ExpiresAt = &exp
								changed = true
							}
						}
						if rl.CardID != "" && existing.CardID == "" {
							existing.CardID = rl.CardID
							changed = true
						}
						if rl.ExternalID != "" && existing.ExternalID == "" {
							existing.ExternalID = rl.ExternalID
							changed = true
						}
						if !dryRun && changed {
							_ = d.DB.UpdateLoan(ctx, existing)
						}
						continue
					}
					if dryRun {
						loansCreated++
						continue
					}
					borrowedAt := rl.BorrowedAt
					if borrowedAt.IsZero() {
						borrowedAt = env.Clock()
					}
					credID := row.ID
					nl := &store.Loan{
						CredentialID: &credID, Source: kind,
						LibraryKey: cred.Setting("library_key"), CardID: rl.CardID,
						TitleID: titleID, ExternalID: rl.ExternalID, Title: rl.Title, Author: rl.Author,
						Format: "epub", FormatRequested: rl.Format, State: "active",
						BorrowedAt: borrowedAt.UTC().Format(store.TimeFormat),
						AutoReturn: settingRawBool(ctx, d.DB, "loans.auto_return", true),
						Data:       "{}",
					}
					if nl.LibraryKey == "" && kind == "ia_account" {
						nl.LibraryKey = "archive.org"
					}
					if rl.ExpiresAt != nil {
						exp := rl.ExpiresAt.UTC().Format(store.TimeFormat)
						nl.ExpiresAt = &exp
					}
					if err := d.DB.CreateLoan(ctx, nl); err == nil {
						loansCreated++
					}
				}
				// Reconcile vanishing local loans only when the provider
				// actually reported state (IA/Z-lib return empty).
				if reported && !dryRun {
					active, _ := d.DB.ActiveLoans(ctx)
					for idx := range active {
						al := active[idx]
						if al.CredentialID == nil || *al.CredentialID != row.ID || al.Source != kind {
							continue
						}
						if remote[al.TitleID] {
							continue
						}
						event := "loan_returned"
						if al.ExpiresAt != nil && *al.ExpiresAt <= now {
							event = "loan_expired"
						}
						env.ExpireLoan(ctx, &al, event)
						loansReturned++
					}
				}
				for _, rh := range state.Holds {
					titleID := rh.TitleID
					if titleID == "" {
						titleID = rh.HoldID
					}
					if titleID == "" {
						continue
					}
					holdsSynced++
					stateStr := rh.State
					if stateStr == "" {
						stateStr = "waiting"
					}
					hrow := &store.Hold{
						CredentialID: &row.ID, Source: kind, LibraryKey: cred.Setting("library_key"),
						CardID: rh.CardID, TitleID: titleID, HoldID: rh.HoldID, Title: rh.Title,
						Author: rh.Author, Format: rh.Format, State: stateStr,
					}
					if rh.WaitDays > 0 {
						wd := int64(rh.WaitDays)
						hrow.WaitDays = &wd
					}
					if stateStr == "ready" {
						nows := now
						hrow.ReadyAt = &nows
						holdsReady++
					}
					if dryRun {
						continue
					}
					if saved, uerr := d.DB.UpsertHold(ctx, hrow); uerr == nil && stateStr == "ready" && saved.ReadyAt != nil {
						// history hold_ready is emitted by HoldSync; avoid dupes here.
						_ = saved
					}
				}
			}
		}
	}
	l.Logf("LoanSync: credentials=%d loans_synced=%d loans_created=%d loans_returned=%d holds_synced=%d holds_ready=%d errors=%d",
		creds, loansSynced, loansCreated, loansReturned, holdsSynced, holdsReady, errCount)
	return map[string]any{
		"credentials": creds, "loans_synced": loansSynced, "loans_created": loansCreated,
		"loans_returned": loansReturned, "holds_synced": holdsSynced, "holds_ready": holdsReady,
		"errors": errCount, "dry_run": dryRun,
	}, nil
}

// ---- ReturnDueLoans ----

func handleReturnDueLoans(ctx context.Context, j *store.Job, d *Deps, l *Logger) (any, error) {
	activateConfig(d)
	args := parseArgs(j)
	dryRun, _ := args["dryRun"].(bool)
	loanFilter := int64(0)
	if v, ok := args["loanId"].(float64); ok {
		loanFilter = int64(v)
	}
	env := lendingEnv(d, l)
	now := env.Clock()
	graceHours := d.DB.SettingInt(ctx, "loans.return_grace_hours", 24)
	returnAfterImport := d.DB.SettingBool(ctx, "loans.return_after_import", true)
	graceCutoff := now.Add(time.Duration(graceHours) * time.Hour).Format(store.TimeFormat)

	active, err := d.DB.ActiveLoans(ctx)
	if err != nil {
		return nil, err
	}
	checked, returned, failed, expired, skipped := 0, 0, 0, 0, 0
	for idx := range active {
		row := active[idx]
		if loanFilter > 0 && row.ID != loanFilter {
			continue
		}
		checked++
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		// Stale loans past expires_at + 7d are expired regardless of auto_return.
		if row.ExpiresAt != nil {
			if exp, perr := time.Parse(store.TimeFormat, *row.ExpiresAt); perr == nil {
				if now.After(exp.Add(7*24*time.Hour)) && row.CredentialID != nil {
					// Only expire when the provider cannot report state (IA/zlib),
					// or provider confirms gone via Return.
					if dryRun {
						expired++
						continue
					}
					p, cred, perr2 := env.ProviderFromLoan(ctx, &row)
					if perr2 != nil {
						env.ExpireLoan(ctx, &row, "loan_expired")
						expired++
						continue
					}
					unlock := env.LockCred(*row.CredentialID)
					rerr := p.Return(ctx, lending.LoanFromRow(&row))
					unlock()
					if rerr == nil || errors.Is(rerr, lending.ErrUnsupported) || strings.Contains(strings.ToLower(lending.Scrub(cred, rerr.Error())), "not") {
						env.ExpireLoan(ctx, &row, "loan_expired")
						expired++
						continue
					}
				}
			}
		}
		if !row.AutoReturn {
			skipped++
			continue
		}
		due := row.ExpiresAt != nil && *row.ExpiresAt <= graceCutoff
		if row.ImportedAt != nil && returnAfterImport {
			due = true
		}
		if !due {
			skipped++
			continue
		}
		if dryRun {
			skipped++
			continue
		}
		p, cred, perr := env.ProviderFromLoan(ctx, &row)
		if perr != nil {
			failed++
			l.Logf("loan %d: provider unavailable: %v", row.ID, perr)
			continue
		}
		unlock := env.LockCred(*row.CredentialID)
		rerr := env.ReturnLoan(ctx, p, cred, &row, false)
		unlock()
		if rerr != nil {
			failed++
			l.Logf("loan %d return failed: %s", row.ID, lending.Scrub(cred, rerr.Error()))
			continue
		}
		returned++
		l.Logf("loan %d returned (%s %q)", row.ID, row.Source, row.Title)
	}
	l.Logf("ReturnDueLoans: checked=%d returned=%d failed=%d expired=%d skipped=%d",
		checked, returned, failed, expired, skipped)
	return map[string]any{
		"checked": checked, "returned": returned, "failed": failed,
		"expired": expired, "skipped": skipped, "dry_run": dryRun,
	}, nil
}

// ---- HoldSync ----

func handleHoldSync(ctx context.Context, j *store.Job, d *Deps, l *Logger) (any, error) {
	activateConfig(d)
	args := parseArgs(j)
	dryRun, _ := args["dryRun"].(bool)
	credFilter := int64(0)
	if v, ok := args["credentialId"].(float64); ok {
		credFilter = int64(v)
	}
	env := lendingEnv(d, l)
	now := env.Clock()
	nowStr := now.Format(store.TimeFormat)
	autoBorrow := d.DB.SettingBool(ctx, "loans.auto_borrow_holds", false)

	holdsChecked, readyCount, autoBorrowed, notified, expired, errCount := 0, 0, 0, 0, 0, 0

	for _, kind := range lendingCredentialKinds() {
		rows, err := d.DB.ListCredentials(ctx, kind)
		if err != nil {
			return nil, err
		}
		for i := range rows {
			row := rows[i]
			if !row.Enabled {
				continue
			}
			if credFilter > 0 && row.ID != credFilter {
				continue
			}
			p, cred, perr := providerForRow(env, &row)
			if perr != nil {
				continue
			}
			if !p.Capabilities().Holds {
				continue
			}
			unlock := env.LockCred(row.ID)
			remoteHolds, herr := p.Holds(ctx)
			if herr != nil {
				unlock()
				if errors.Is(herr, lending.ErrUnsupported) {
					continue
				}
				errCount++
				msg := lending.Scrub(cred, herr.Error())
				if errors.Is(herr, lending.ErrLoginFailed) {
					_ = d.DB.SetCredentialTest(ctx, row.ID, "login_failed", msg, false)
					l.Logf("%s credential %d: login failed: %s", kind, row.ID, msg)
					dispatchNotify(ctx, d, "health", "Lending login failed",
						fmt.Sprintf("%s credential %q: %s", kind, row.Label, msg),
						map[string]any{"credential_id": row.ID, "kind": kind, "status": "login_failed"})
				} else {
					l.Logf("%s credential %d hold sync error: %s", kind, row.ID, msg)
				}
				continue
			}
			unlock()

			existing, _ := d.DB.ListHolds(ctx, store.HoldFilter{CredentialID: &row.ID, Limit: 100000})
			openByTitle := map[string]*store.Hold{}
			for k := range existing {
				h := existing[k]
				if h.Source != kind {
					continue
				}
				if h.State == "waiting" || h.State == "ready" {
					openByTitle[h.TitleID] = &h
				}
			}
			readyDays := 3
			if cred.Kind == "libby_card" {
				readyDays = cred.SettingInt("hold_ready_days", 3)
			}
			remoteTitles := map[string]bool{}
			for _, rh := range remoteHolds {
				titleID := rh.TitleID
				if titleID == "" {
					titleID = rh.HoldID
				}
				if titleID == "" {
					continue
				}
				holdsChecked++
				remoteTitles[titleID] = true
				prev := openByTitle[titleID]
				ready := rh.State == "ready"
				stateStr := "waiting"
				if ready {
					stateStr = "ready"
				}
				if prev == nil {
					if dryRun {
						continue
					}
					hrow := &store.Hold{
						CredentialID: &row.ID, Source: kind, LibraryKey: cred.Setting("library_key"),
						CardID: rh.CardID, TitleID: titleID, HoldID: rh.HoldID, Title: rh.Title,
						Author: rh.Author, Format: rh.Format, State: stateStr,
						LastSyncedAt: &nowStr,
					}
					if rh.WaitDays > 0 {
						wd := int64(rh.WaitDays)
						hrow.WaitDays = &wd
					}
					if rh.Position > 0 {
						pos := int64(rh.Position)
						hrow.Position = &pos
					}
					if ready {
						hrow.ReadyAt = &nowStr
					}
					saved, uerr := d.DB.UpsertHold(ctx, hrow)
					if uerr != nil {
						errCount++
						continue
					}
					recordLendingHistory(ctx, d, saved, "hold_placed", map[string]any{"wait_days": rh.WaitDays})
					if ready {
						readyCount++
						notified++
						recordLendingHistory(ctx, d, saved, "hold_ready", nil)
						dispatchNotify(ctx, d, "grab", "Hold ready: "+saved.Title,
							fmt.Sprintf("%s hold ready at %s", kind, cred.Setting("library_key")),
							map[string]any{"hold_id": saved.ID, "credential_id": row.ID, "title": saved.Title})
						if autoBorrow {
							if borrowHoldNow(ctx, d, env, p, cred, saved, l) {
								autoBorrowed++
							}
						}
					}
					continue
				}
				// Existing open hold.
				if ready && prev.State != "ready" {
					prev.State = "ready"
					prev.ReadyAt = &nowStr
					prev.LastSyncedAt = &nowStr
					if !dryRun {
						_ = d.DB.UpdateHold(ctx, prev)
					}
					readyCount++
					notified++
					recordLendingHistory(ctx, d, prev, "hold_ready", nil)
					dispatchNotify(ctx, d, "grab", "Hold ready: "+prev.Title,
						fmt.Sprintf("%s hold ready at %s", kind, cred.Setting("library_key")),
						map[string]any{"hold_id": prev.ID, "credential_id": row.ID, "title": prev.Title})
					if autoBorrow {
						if borrowHoldNow(ctx, d, env, p, cred, prev, l) {
							autoBorrowed++
						}
					}
					continue
				}
				if prev.State == "ready" && !ready {
					// Hold no longer ready remotely; fall back to waiting unless it vanished handled below.
					prev.State = "waiting"
					prev.ReadyAt = nil
				}
				if rh.WaitDays > 0 {
					wd := int64(rh.WaitDays)
					prev.WaitDays = &wd
				}
				prev.LastSyncedAt = &nowStr
				if !dryRun {
					_ = d.DB.UpdateHold(ctx, prev)
				}
			}
			// Holds gone remotely → cancelled; ready holds older than ready_days → expired.
			for titleID, h := range openByTitle {
				if !remoteTitles[titleID] {
					if h.State == "ready" && h.ReadyAt != nil {
						// Ready holds are kept locally even if the remote hold
						// disappears on borrow; only cancel waiting ones.
					}
					if h.State == "waiting" {
						h.State = "cancelled"
						h.CancelledAt = &nowStr
						if !dryRun {
							_ = d.DB.UpdateHold(ctx, h)
						}
						recordLendingHistory(ctx, d, h, "hold_cancelled", map[string]any{"reason": "gone_remote"})
					}
					continue
				}
				if h.State == "ready" && h.ReadyAt != nil {
					if t, perr := time.Parse(store.TimeFormat, *h.ReadyAt); perr == nil {
						if now.After(t.Add(time.Duration(readyDays) * 24 * time.Hour)) {
							h.State = "expired"
							if !dryRun {
								_ = d.DB.UpdateHold(ctx, h)
							}
							expired++
							recordLendingHistory(ctx, d, h, "hold_cancelled", map[string]any{"reason": "expired"})
						}
					}
				}
			}
		}
	}
	l.Logf("HoldSync: holds_checked=%d ready=%d auto_borrowed=%d notified=%d expired=%d errors=%d",
		holdsChecked, readyCount, autoBorrowed, notified, expired, errCount)
	return map[string]any{
		"holds_checked": holdsChecked, "ready": readyCount, "auto_borrowed": autoBorrowed,
		"notified": notified, "expired": expired, "errors": errCount, "dry_run": dryRun,
	}, nil
}

// borrowHoldNow borrows a ready hold via the provider, downloads+imports and
// returns true on success.
func borrowHoldNow(ctx context.Context, d *Deps, env *lending.Env, p lending.Provider, cred *lending.Cred, h *store.Hold, l *Logger) bool {
	hrow := lending.Hold{HoldID: h.HoldID, TitleID: h.TitleID, Title: h.Title, Author: h.Author,
		CardID: h.CardID, Format: h.Format, State: h.State}
	loan, err := p.Borrow(ctx, lending.BorrowRequest{TitleID: h.TitleID, Format: h.Format, Days: cred.SettingInt("loan_days", 21)})
	if err != nil {
		l.Logf("hold %d auto-borrow failed: %s", h.ID, lending.Scrub(cred, err.Error()))
		recordLendingHistory(ctx, d, h, "borrow_failed", map[string]any{"reason": lending.Scrub(cred, err.Error())})
		return false
	}
	var book *lending.BookRef
	if h.BookID != nil {
		if b, berr := d.DB.GetBook(ctx, *h.BookID); berr == nil {
			book = &lending.BookRef{ID: b.ID, Title: b.Title, Author: b.Author, Series: b.Series,
				SeriesIndex: b.SeriesIndexRaw, ISBN: b.ISBN}
		}
	}
	if loan.Title == "" {
		loan.Title = hrow.Title
	}
	if loan.Author == "" {
		loan.Author = hrow.Author
	}
	row, rerr := env.RecordBorrow(ctx, p, cred, &lending.Holding{LibraryKey: h.LibraryKey, TitleID: h.TitleID, Title: h.Title, Author: h.Author, Format: h.Format}, loan, book)
	if rerr != nil {
		l.Logf("hold %d record borrow failed: %v", h.ID, rerr)
		return false
	}
	row.HoldID = h.HoldID
	_ = d.DB.UpdateLoan(ctx, row)
	imported, _, ferr := env.FulfilLoan(ctx, p, cred, row, book, l.Callback())
	if ferr != nil {
		l.Logf("hold %d borrow fulfil failed: %s", h.ID, lending.Scrub(cred, ferr.Error()))
	}
	h.State = "borrowed"
	nowStr := env.Clock().Format(store.TimeFormat)
	h.BorrowedAt = &nowStr
	_ = d.DB.UpdateHold(ctx, h)
	return imported || ferr == nil
}

// recordLendingHistory writes history for a hold (never secrets).
func recordLendingHistory(ctx context.Context, d *Deps, h *store.Hold, event string, extra map[string]any) {
	data := map[string]any{"hold_id": h.ID, "credential_id": h.CredentialID, "source": h.Source, "title_id": h.TitleID, "card_id": h.CardID}
	for k, v := range extra {
		data[k] = v
	}
	raw, _ := json.Marshal(data)
	hist := &store.History{
		BookID: h.BookID, Title: h.Title, EventType: event, Source: h.Source,
		DownloadID: h.TitleID, Data: string(raw),
	}
	_ = d.DB.CreateHistory(ctx, hist)
}
