package jobs

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Cameron356/librarry/internal/lending"
	"github.com/Cameron356/librarry/internal/store"
)

type fakeRemotePipe struct {
	libraryPath string
	ingested    []string
}

func (f *fakeRemotePipe) IngestItem(item map[string]any, localFile string, state map[string]any, log func(string)) (map[string]any, error) {
	f.ingested = append(f.ingested, localFile)
	return map[string]any{"stage": "ingested", "library_path": f.libraryPath, "library_size": float64(2048)}, nil
}
func (f *fakeRemotePipe) ScanAndRefresh(scanWait, refreshWait float64, log func(string)) (map[string]any, error) {
	return map[string]any{"ok": true}, nil
}
func (f *fakeRemotePipe) DBStatus(series, num *string) (map[string]any, error) {
	return map[string]any{"mediaerrors": 0}, nil
}

func overrideLendingFactory(t *testing.T, kind string, f lending.Factory) {
	t.Helper()
	orig := lending.FactoryFor(kind)
	lending.Register(kind, f)
	t.Cleanup(func() { lending.Register(kind, orig) })
}

func mkLendingCred(t *testing.T, e *jobEnv, kind, label string, settings, secrets map[string]any, priority int) *store.Credential {
	t.Helper()
	ctx := context.Background()
	sraw, _ := json.Marshal(settings)
	c := &store.Credential{Kind: kind, Label: label, Priority: priority, Enabled: true, Settings: string(sraw)}
	if secrets != nil {
		blob, err := e.Box.EncryptJSON(secrets)
		if err != nil {
			t.Fatal(err)
		}
		c.SecretEnc = blob
		keys := lending.SortedSecretKeys(secrets)
		kb, _ := json.Marshal(keys)
		c.SecretFields = string(kb)
		c.SecretMask = lending.MaskValue(kind, settings, secrets)
	}
	if err := e.DB.CreateCredential(ctx, c); err != nil {
		t.Fatal(err)
	}
	return c
}

func fakeLibbyCred(settings map[string]any, secrets map[string]any) (map[string]any, map[string]any) {
	return settings, secrets
}

func TestLoanSyncCreatesReconcilesAndLoginFailed(t *testing.T) {
	e := newJobEnv(t)
	ctx := context.Background()
	cred := mkLendingCred(t, e, "libby_card", "PPLC — Cameron", map[string]any{"library_key": "pplc"},
		map[string]any{"username": "1234567890", "pin": "4321"}, 10)
	exp := time.Now().UTC().Add(10 * 24 * time.Hour)
	fake := &lending.Fake{KindName: "libby_card", Capsv: lending.Capabilities{Search: true, Borrow: true, Download: true, Return: true, Holds: true},
		OnSync: func() (*lending.AccountState, error) {
			return &lending.AccountState{
				Cards: []lending.Card{{ID: "card-1", Name: "PPLC", WebsiteID: 235}},
				Loans: []lending.Loan{{ExternalID: "titleA", TitleID: "titleA", CardID: "card-1", Title: "Remote Loan", Author: "A. Author", ExpiresAt: &exp}},
				Holds: []lending.Hold{{HoldID: "h1", TitleID: "h1", Title: "Held Book", Author: "A. Author", State: "waiting", WaitDays: 3}},
			}, nil
		}}
	overrideLendingFactory(t, "libby_card", func(env *lending.Env, c *lending.Cred) lending.Provider { return fake })

	// One local active loan that vanished from the remote set.
	goneExp := time.Now().UTC().Add(5 * 24 * time.Hour).Format(store.TimeFormat)
	gone := &store.Loan{CredentialID: &cred.ID, Source: "libby_card", TitleID: "titleGone", ExternalID: "titleGone",
		Title: "Gone Loan", State: "active", BorrowedAt: store.Now(), ExpiresAt: &goneExp, AutoReturn: true, Data: "{}"}
	if err := e.DB.CreateLoan(ctx, gone); err != nil {
		t.Fatal(err)
	}
	j := &store.Job{ID: 1, Name: "LoanSync", Args: "{}"}
	resAny, err := handleLoanSync(ctx, j, &e.Deps, NewLogger(nil, "LoanSync"))
	if err != nil {
		t.Fatal(err)
	}
	res := resAny.(map[string]any)
	if res["credentials"].(int) != 1 || res["loans_created"].(int) != 1 || res["loans_returned"].(int) != 1 || res["holds_synced"].(int) != 1 {
		t.Fatalf("result=%v", res)
	}
	created, err := e.DB.ActiveLoanByTitle(ctx, cred.ID, "libby_card", "titleA")
	if err != nil || created == nil || created.Title != "Remote Loan" || created.ExpiresAt == nil || created.CardID != "card-1" {
		t.Fatalf("created loan=%+v err=%v", created, err)
	}
	goneRow, _ := e.DB.GetLoan(ctx, gone.ID)
	if goneRow.State != "returned" {
		t.Fatalf("vanished loan state=%s", goneRow.State)
	}
	holds, _ := e.DB.ListHolds(ctx, store.HoldFilter{CredentialID: &cred.ID})
	if len(holds) != 1 || holds[0].TitleID != "h1" || holds[0].State != "waiting" {
		t.Fatalf("holds=%+v", holds)
	}

	// Login failure: marks login_failed once and fires one health notification.
	failFake := &lending.Fake{KindName: "libby_card", Capsv: lending.Capabilities{Search: true, Borrow: true, Download: true, Return: true, Holds: true},
		OnSync: func() (*lending.AccountState, error) { return nil, lending.ErrLoginFailed }}
	overrideLendingFactory(t, "libby_card", func(env *lending.Env, c *lending.Cred) lending.Provider { return failFake })
	resAny, err = handleLoanSync(ctx, j, &e.Deps, NewLogger(nil, "LoanSync"))
	if err != nil {
		t.Fatal(err)
	}
	res = resAny.(map[string]any)
	if res["errors"].(int) != 1 {
		t.Fatalf("login failure result=%v", res)
	}
	crow, _ := e.DB.GetCredential(ctx, cred.ID)
	if crow.Status != "login_failed" {
		t.Fatalf("credential status=%s", crow.Status)
	}
	if failFake.CallCount("Sync") != 1 {
		t.Fatalf("sync calls=%d", failFake.CallCount("Sync"))
	}
	events, total, _ := e.DB.ListNotificationEvents(ctx, store.NotificationEventFilter{Limit: 10})
	if total == 0 {
		t.Fatal("expected health notification event")
	}
	_ = events
}

func TestReturnDueLoansRules(t *testing.T) {
	e := newJobEnv(t)
	ctx := context.Background()
	cred := mkLendingCred(t, e, "libby_card", "PPLC", map[string]any{"library_key": "pplc"},
		map[string]any{"username": "1234567890", "pin": "4321"}, 10)
	fake := &lending.Fake{KindName: "libby_card", Capsv: lending.Capabilities{Search: true, Borrow: true, Download: true, Return: true},
		OnReturn: func(l *lending.Loan) error { return nil }}
	overrideLendingFactory(t, "libby_card", func(env *lending.Env, c *lending.Cred) lending.Provider { return fake })

	now := time.Now().UTC()
	past := now.Add(-48 * time.Hour).Format(store.TimeFormat)
	// L1: due by expiry (auto_return=1).
	l1 := &store.Loan{CredentialID: &cred.ID, Source: "libby_card", TitleID: "L1", ExternalID: "L1", Title: "Due By Expiry",
		State: "active", BorrowedAt: store.Now(), ExpiresAt: &past, AutoReturn: true, Data: "{}"}
	// L2: auto_return=0 → skipped even though expired.
	l2 := &store.Loan{CredentialID: &cred.ID, Source: "libby_card", TitleID: "L2", ExternalID: "L2", Title: "No Auto",
		State: "active", BorrowedAt: store.Now(), ExpiresAt: &past, AutoReturn: false, Data: "{}"}
	// L3: imported but auto_return=0 → skipped.
	nowStr := store.Now()
	l3 := &store.Loan{CredentialID: &cred.ID, Source: "libby_card", TitleID: "L3", ExternalID: "L3", Title: "Imported No Auto",
		State: "active", BorrowedAt: store.Now(), ImportedAt: &nowStr, AutoReturn: false, Data: "{}"}
	// L4: imported + auto_return → returned (return_after_import).
	future := now.Add(10 * 24 * time.Hour).Format(store.TimeFormat)
	l4 := &store.Loan{CredentialID: &cred.ID, Source: "libby_card", TitleID: "L4", ExternalID: "L4", Title: "Imported Auto",
		State: "active", BorrowedAt: store.Now(), ExpiresAt: &future, ImportedAt: &nowStr, AutoReturn: true, Data: "{}"}
	// L5: stale (expires_at older than 7d) → expired.
	stale := now.Add(-8 * 24 * time.Hour).Format(store.TimeFormat)
	l5 := &store.Loan{CredentialID: &cred.ID, Source: "libby_card", TitleID: "L5", ExternalID: "L5", Title: "Stale",
		State: "active", BorrowedAt: store.Now(), ExpiresAt: &stale, AutoReturn: true, Data: "{}"}
	for _, l := range []*store.Loan{l1, l2, l3, l4, l5} {
		if err := e.DB.CreateLoan(ctx, l); err != nil {
			t.Fatal(err)
		}
	}
	j := &store.Job{ID: 2, Name: "ReturnDueLoans", Args: "{}"}
	resAny, err := handleReturnDueLoans(ctx, j, &e.Deps, NewLogger(nil, "ReturnDueLoans"))
	if err != nil {
		t.Fatal(err)
	}
	res := resAny.(map[string]any)
	if res["checked"].(int) != 5 {
		t.Fatalf("checked=%v", res["checked"])
	}
	if res["returned"].(int) != 2 || res["expired"].(int) != 1 || res["skipped"].(int) != 2 || res["failed"].(int) != 0 {
		t.Fatalf("result=%v", res)
	}
	for id, want := range map[int64]string{l1.ID: "returned", l2.ID: "active", l3.ID: "active", l4.ID: "returned", l5.ID: "expired"} {
		row, _ := e.DB.GetLoan(ctx, id)
		if row.State != want {
			t.Fatalf("loan %s state=%s want %s", row.Title, row.State, want)
		}
	}
	// History events loan_returned x2, loan_expired x1.
	hist, _, _ := e.DB.ListHistory(ctx, store.HistoryFilter{Limit: 100})
	events := map[string]int{}
	for _, h := range hist {
		events[h.EventType]++
	}
	if events["loan_returned"] != 2 || events["loan_expired"] != 1 {
		t.Fatalf("history events=%v", events)
	}
}

func TestHoldSyncReadyNotifyOnceAndAutoBorrow(t *testing.T) {
	e := newJobEnv(t)
	ctx := context.Background()
	cred := mkLendingCred(t, e, "libby_card", "PPLC", map[string]any{"library_key": "pplc", "hold_ready_days": 3},
		map[string]any{"username": "1234567890", "pin": "4321"}, 10)
	remoteHolds := []lending.Hold{{HoldID: "h1", TitleID: "t1", Title: "Ready Book", Author: "A. Author", State: "ready", Format: "ebook-epub-adobe"}}
	fake := &lending.Fake{KindName: "libby_card",
		Capsv:   lending.Capabilities{Search: true, Borrow: true, Download: true, Return: true, Holds: true},
		OnHolds: func() ([]lending.Hold, error) { return remoteHolds, nil },
		OnBorrow: func(r lending.BorrowRequest) (*lending.Loan, error) {
			exp := time.Now().UTC().Add(21 * 24 * time.Hour)
			return &lending.Loan{ExternalID: r.TitleID, TitleID: r.TitleID, CardID: "card-1", Format: r.Format, BorrowedAt: time.Now().UTC(), ExpiresAt: &exp}, nil
		},
		OnDownload: func(l *lending.Loan, opts lending.DownloadOptions) (*lending.Artifact, error) {
			p := filepath.Join(opts.WorkDir, "book.epub")
			_ = os.MkdirAll(opts.WorkDir, 0o700)
			_ = os.WriteFile(p, []byte("EPUB"), 0o600)
			return &lending.Artifact{Kind: "epub", File: p}, nil
		},
	}
	overrideLendingFactory(t, "libby_card", func(env *lending.Env, c *lending.Cred) lending.Provider { return fake })
	e.Deps.Remote = &fakeRemotePipe{libraryPath: "/library/Author/Ready Book.epub"}

	j := &store.Job{ID: 3, Name: "HoldSync", Args: "{}"}
	resAny, err := handleHoldSync(ctx, j, &e.Deps, NewLogger(nil, "HoldSync"))
	if err != nil {
		t.Fatal(err)
	}
	res := resAny.(map[string]any)
	if res["holds_checked"].(int) != 1 || res["ready"].(int) != 1 || res["notified"].(int) != 1 || res["auto_borrowed"].(int) != 0 {
		t.Fatalf("result=%v", res)
	}
	hist, _, _ := e.DB.ListHistory(ctx, store.HistoryFilter{Limit: 50})
	readyEvents := 0
	for _, h := range hist {
		if h.EventType == "hold_ready" {
			readyEvents++
		}
	}
	if readyEvents != 1 {
		t.Fatalf("hold_ready history=%d", readyEvents)
	}
	if _, total, _ := e.DB.ListNotificationEvents(ctx, store.NotificationEventFilter{Limit: 10}); total != 1 {
		t.Fatalf("notifications=%d want 1", total)
	}
	// Second pass: already ready → no duplicate hold_ready/notification.
	resAny, _ = handleHoldSync(ctx, j, &e.Deps, NewLogger(nil, "HoldSync"))
	res = resAny.(map[string]any)
	if res["ready"].(int) != 0 || res["notified"].(int) != 0 {
		t.Fatalf("second pass=%v", res)
	}
	if _, total, _ := e.DB.ListNotificationEvents(ctx, store.NotificationEventFilter{Limit: 10}); total != 1 {
		t.Fatalf("notifications after second pass=%d", total)
	}

	// auto_borrow_holds=true: a new ready hold borrows, imports and marks borrowed.
	if err := e.DB.SetSetting(ctx, "loans.auto_borrow_holds", "true"); err != nil {
		t.Fatal(err)
	}
	remoteHolds = append(remoteHolds, lending.Hold{HoldID: "h2", TitleID: "t2", Title: "Second Book", Author: "A. Author", State: "ready", Format: "ebook-epub-adobe"})
	resAny, err = handleHoldSync(ctx, j, &e.Deps, NewLogger(nil, "HoldSync"))
	if err != nil {
		t.Fatal(err)
	}
	res = resAny.(map[string]any)
	if res["auto_borrowed"].(int) != 1 {
		t.Fatalf("auto borrow result=%v", res)
	}
	holds, _ := e.DB.ListHolds(ctx, store.HoldFilter{CredentialID: &cred.ID})
	byTitle := map[string]store.Hold{}
	for _, h := range holds {
		byTitle[h.TitleID] = h
	}
	if byTitle["t1"].State != "ready" || byTitle["t2"].State != "borrowed" || byTitle["t2"].BorrowedAt == nil {
		t.Fatalf("holds=%+v", byTitle)
	}
	if _, err := e.DB.ActiveLoanByTitle(ctx, cred.ID, "libby_card", "t2"); err != nil {
		t.Fatalf("auto-borrowed loan missing: %v", err)
	}
}

func TestSearchMissingLendingPassBeforeIndexers(t *testing.T) {
	e := newJobEnv(t)
	ctx := context.Background()
	series := e.mkSeries(t, "Levy", "Chuck Dixon", nil, nil)
	book := &store.Book{SeriesID: &series.ID, Title: "The Book", Author: "Chuck Dixon", Series: "Levy",
		SeriesIndexRaw: "2", Monitored: true, Status: "wanted"}
	if err := e.DB.CreateBook(ctx, book); err != nil {
		t.Fatal(err)
	}
	if err := e.DB.SetSetting(ctx, "loans.chain", `["libby_card","libgen","torznab","purchase"]`); err != nil {
		t.Fatal(err)
	}
	cred := mkLendingCred(t, e, "libby_card", "PPLC", map[string]any{"library_key": "pplc"},
		map[string]any{"username": "1234567890", "pin": "4321"}, 10)
	fake := &lending.Fake{KindName: "libby_card",
		Capsv: lending.Capabilities{Search: true, Borrow: true, Download: true, Return: true},
		OnSearch: func(q lending.Query) ([]lending.Holding, error) {
			return []lending.Holding{{TitleID: "10042808", Title: "The Book", Author: "Chuck Dixon", Series: "Levy",
				Format: "ebook-epub-adobe", Formats: []string{"ebook-epub-adobe"}, Available: true}}, nil
		},
		OnBorrow: func(r lending.BorrowRequest) (*lending.Loan, error) {
			exp := time.Now().UTC().Add(21 * 24 * time.Hour)
			return &lending.Loan{ExternalID: "10042808", TitleID: "10042808", CardID: "card-1", Format: r.Format, BorrowedAt: time.Now().UTC(), ExpiresAt: &exp}, nil
		},
		OnDownload: func(l *lending.Loan, opts lending.DownloadOptions) (*lending.Artifact, error) {
			p := filepath.Join(opts.WorkDir, "book.epub")
			_ = os.MkdirAll(opts.WorkDir, 0o700)
			_ = os.WriteFile(p, []byte("EPUB"), 0o600)
			return &lending.Artifact{Kind: "epub", File: p}, nil
		},
	}
	overrideLendingFactory(t, "libby_card", func(env *lending.Env, c *lending.Cred) lending.Provider { return fake })
	e.Deps.Remote = &fakeRemotePipe{libraryPath: "/library/Chuck Dixon/Levy/The Book.epub"}

	j := &store.Job{ID: 4, Name: "SearchMissing", SeriesID: &series.ID, Args: `{"grab":true}`}
	resAny, err := handleSearchMissing(ctx, j, &e.Deps, NewLogger(nil, "SearchMissing"))
	if err != nil {
		t.Fatal(err)
	}
	res := resAny.(map[string]any)
	lm, ok := res["lending"].(map[string]any)
	if !ok {
		t.Fatalf("result missing lending: %v", res)
	}
	if lm["attempted"].(int) != 1 || lm["borrowed"].(int) != 1 || lm["imported"].(int) != 1 {
		t.Fatalf("lending result=%v", lm)
	}
	b, _ := e.DB.GetBook(ctx, book.ID)
	if b.Status != "imported" {
		t.Fatalf("book status=%s", b.Status)
	}
	if _, err := e.DB.GetFileByPath(ctx, "/library/Chuck Dixon/Levy/The Book.epub"); err != nil {
		t.Fatalf("file row missing: %v", err)
	}
	if _, err := e.DB.ActiveLoanByTitle(ctx, cred.ID, "libby_card", "10042808"); err != nil {
		t.Fatalf("loan missing: %v", err)
	}
	// Second run skips the imported title.
	resAny, err = handleSearchMissing(ctx, j, &e.Deps, NewLogger(nil, "SearchMissing"))
	if err != nil {
		t.Fatal(err)
	}
	lm = resAny.(map[string]any)["lending"].(map[string]any)
	if lm["attempted"].(int) != 0 {
		t.Fatalf("second run lending=%v", lm)
	}
}

func TestSearchMissingChainQuotaExhaustedFallsThrough(t *testing.T) {
	e := newJobEnv(t)
	ctx := context.Background()
	series := e.mkSeries(t, "Levy", "Chuck Dixon", nil, nil)
	book := &store.Book{SeriesID: &series.ID, Title: "The Book", Author: "Chuck Dixon", Series: "Levy",
		SeriesIndexRaw: "2", Monitored: true, Status: "wanted"}
	if err := e.DB.CreateBook(ctx, book); err != nil {
		t.Fatal(err)
	}
	if err := e.DB.SetSetting(ctx, "loans.chain", `["libby_card"]`); err != nil {
		t.Fatal(err)
	}
	first := mkLendingCred(t, e, "libby_card", "First", map[string]any{"library_key": "pplc", "max_loans": 1},
		map[string]any{"username": "1234567890", "pin": "4321"}, 10)
	second := mkLendingCred(t, e, "libby_card", "Second", map[string]any{"library_key": "dod"},
		map[string]any{"username": "111122223333", "pin": "9999"}, 20)
	if _, err := e.DB.AddQuotaUsage(ctx, first.ID, "libby_card", time.Now().UTC().Format("2006-01-02"), 1, 1); err != nil {
		t.Fatal(err)
	}
	byLabel := map[string]*lending.Fake{}
	overrideLendingFactory(t, "libby_card", func(env *lending.Env, c *lending.Cred) lending.Provider {
		f := &lending.Fake{KindName: "libby_card",
			Capsv: lending.Capabilities{Search: true, Borrow: true, Download: true, Return: true},
			OnSearch: func(q lending.Query) ([]lending.Holding, error) {
				return []lending.Holding{{TitleID: "t-" + c.Label, Title: "The Book", Author: "Chuck Dixon", Series: "Levy",
					Format: "ebook-epub-adobe", Formats: []string{"ebook-epub-adobe"}, Available: true}}, nil
			},
			OnBorrow: func(r lending.BorrowRequest) (*lending.Loan, error) {
				return &lending.Loan{ExternalID: r.TitleID, TitleID: r.TitleID, BorrowedAt: time.Now().UTC()}, nil
			},
			OnDownload: func(l *lending.Loan, opts lending.DownloadOptions) (*lending.Artifact, error) {
				p := filepath.Join(opts.WorkDir, "book.epub")
				_ = os.MkdirAll(opts.WorkDir, 0o700)
				_ = os.WriteFile(p, []byte("EPUB"), 0o600)
				return &lending.Artifact{Kind: "epub", File: p}, nil
			},
		}
		if c.ID == first.ID {
			f.OnSearch = func(q lending.Query) ([]lending.Holding, error) {
				t.Error("quota-exhausted credential should be skipped before search")
				return nil, nil
			}
		}
		byLabel[c.Label] = f
		return f
	})
	e.Deps.Remote = &fakeRemotePipe{libraryPath: "/library/x.epub"}
	j := &store.Job{ID: 5, Name: "SearchMissing", SeriesID: &series.ID, Args: `{"grab":true}`}
	resAny, err := handleSearchMissing(ctx, j, &e.Deps, NewLogger(nil, "SearchMissing"))
	if err != nil {
		t.Fatal(err)
	}
	lm := resAny.(map[string]any)["lending"].(map[string]any)
	if lm["borrowed"].(int) != 1 || lm["imported"].(int) != 1 {
		t.Fatalf("lending=%v", lm)
	}
	if _, err := e.DB.ActiveLoanByTitle(ctx, second.ID, "libby_card", "t-Second"); err != nil {
		t.Fatalf("second credential loan missing: %v", err)
	}
	if _, err := e.DB.ActiveLoanByTitle(ctx, first.ID, "libby_card", "t-First"); err == nil {
		t.Fatal("first credential should not have borrowed")
	}
	crow, _ := e.DB.GetCredential(ctx, first.ID)
	if crow.Status != "quota_exhausted" {
		t.Fatalf("first cred status=%s", crow.Status)
	}
}

var _ = strings.TrimSpace
