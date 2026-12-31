package store

import (
	"context"
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Cameron356/librarry/internal/config"
	"github.com/Cameron356/librarry/internal/crypto"
)

func newPhase3bDB(t *testing.T) (*DB, *crypto.Box) {
	t.Helper()
	home := t.TempDir()
	path := filepath.Join(home, "librarry.db")
	config.SetActive(&config.Settings{Home: home, DatabasePath: path,
		LibgenBase: "https://libgen.gl", LibgenFallback: "https://libgen.bz"})
	d, err := Open(context.Background(), path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { d.Close() })
	key, _ := crypto.LoadOrCreateKey(filepath.Join(home, "secret.key"))
	box, _ := crypto.NewBox(key)
	return d, box
}

func TestMigrateV2ToV4PreservesJobsAndHistory(t *testing.T) {
	ctx := context.Background()
	home := t.TempDir()
	path := filepath.Join(home, "librarry.db")
	config.SetActive(&config.Settings{Home: home, DatabasePath: path,
		LibgenBase: "https://libgen.gl", LibgenFallback: "https://libgen.bz"})
	d, err := OpenRaw(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	if err := MigrateTo(ctx, d, 2); err != nil {
		t.Fatalf("migrate to v2: %v", err)
	}
	if _, err := d.ExecContext(ctx,
		`INSERT INTO jobs(name, status, trigger_src) VALUES('SearchMissing','queued','manual')`); err != nil {
		t.Fatalf("insert v2 job: %v", err)
	}
	if _, err := d.ExecContext(ctx,
		`INSERT INTO history(event_type, title) VALUES('imported','Old Book')`); err != nil {
		t.Fatalf("insert v2 history: %v", err)
	}
	if err := Migrate(ctx, d); err != nil {
		t.Fatalf("migrate to latest: %v", err)
	}
	v, _ := d.UserVersion(ctx)
	if v != 4 {
		t.Fatalf("user_version=%d want 4", v)
	}
	if _, err := d.ActiveJobByName(ctx, "SearchMissing"); err != nil {
		t.Fatalf("job not preserved: %v", err)
	}
	rows, total, err := d.ListHistory(ctx, HistoryFilter{Limit: 10})
	if err != nil || total != 1 || rows[0].Title != "Old Book" {
		t.Fatalf("history not preserved: %+v total=%d err=%v", rows, total, err)
	}
	// New job names accepted.
	for _, name := range []string{"LoanSync", "ReturnDueLoans", "HoldSync"} {
		j, _, err := d.EnqueueJob(ctx, JobInput{Name: name, TriggerSrc: "manual"})
		if err != nil {
			t.Fatalf("enqueue %s: %v", name, err)
		}
		_ = d.CancelJob(ctx, j.ID, "test")
	}
	// New history event types accepted.
	for _, ev := range []string{"borrowed", "borrow_failed", "loan_downloaded", "loan_imported",
		"loan_returned", "loan_expired", "loan_renewed", "loan_failed", "hold_placed",
		"hold_ready", "hold_cancelled", "purchase_hint"} {
		if err := d.CreateHistory(ctx, &History{EventType: ev, Title: "x"}); err != nil {
			t.Fatalf("history event %s: %v", ev, err)
		}
	}
}

func TestLoanCRUDAndUniqueActive(t *testing.T) {
	ctx := context.Background()
	d, _ := newPhase3bDB(t)
	cred := &Credential{Kind: "libby_card", Label: "PPLC", Priority: 10, Enabled: true, Settings: "{}",
		SecretEnc: []byte("x"), SecretFields: `["pin","username"]`, SecretMask: "••••7890"}
	if err := d.CreateCredential(ctx, cred); err != nil {
		t.Fatal(err)
	}
	exp := "2027-01-21T20:00:00.000Z"
	l := &Loan{CredentialID: &cred.ID, Source: "libby_card", LibraryKey: "pplc", CardID: "card-1",
		TitleID: "10042808", ExternalID: "10042808", Title: "The Book", Author: "Chuck Dixon",
		Series: "Levy", Format: "epub", FormatRequested: "ebook-epub-adobe", State: "active",
		BorrowedAt: Now(), ExpiresAt: &exp, AutoReturn: true, Data: "{}"}
	if err := d.CreateLoan(ctx, l); err != nil {
		t.Fatal(err)
	}
	if l.ID == 0 {
		t.Fatal("loan id not set")
	}
	// Duplicate active (credential, source, title_id) conflicts.
	dup := *l
	dup.ID = 0
	if err := d.CreateLoan(ctx, &dup); err == nil {
		t.Fatal("expected unique conflict on duplicate active loan")
	}
	got, err := d.GetLoan(ctx, l.ID)
	if err != nil || got.Title != "The Book" || got.CredentialID == nil || *got.CredentialID != cred.ID || !got.AutoReturn {
		t.Fatalf("get loan=%+v err=%v", got, err)
	}
	if _, err := d.ActiveLoanByTitle(ctx, cred.ID, "libby_card", "10042808"); err != nil {
		t.Fatalf("active loan by title: %v", err)
	}
	// JSON shape has data object and no secret fields.
	raw, _ := json.Marshal(got)
	js := string(raw)
	for _, want := range []string{`"credential_id"`, `"title_id"`, `"format_requested"`, `"imported_at"`, `"auto_return"`, `"renewed_count"`, `"data":{}`} {
		if !strings.Contains(js, want) {
			t.Fatalf("loan json missing %s: %s", want, js)
		}
	}
	// Update → returned allows a new active loan for same title.
	now := Now()
	got.State = "returned"
	got.ReturnedAt = &now
	got.ImportedAt = &now
	got.LastError = "oops"
	if err := d.UpdateLoan(ctx, got); err != nil {
		t.Fatal(err)
	}
	l2 := *l
	l2.ID = 0
	l2.BorrowedAt = Now()
	if err := d.CreateLoan(ctx, &l2); err != nil {
		t.Fatalf("new active loan after return: %v", err)
	}
	active, err := d.ActiveLoans(ctx)
	if err != nil || len(active) != 1 || active[0].ID != l2.ID {
		t.Fatalf("active=%+v err=%v", active, err)
	}
	// ListLoans filters.
	all, total, _ := d.ListLoans(ctx, LoanFilter{Source: "libby_card", Limit: 10})
	if total != 2 || len(all) != 2 {
		t.Fatalf("list total=%d items=%d", total, len(all))
	}
	returned, total2, _ := d.ListLoans(ctx, LoanFilter{State: "returned", Limit: 10})
	if total2 != 1 || returned[0].State != "returned" {
		t.Fatalf("returned filter=%+v total=%d", returned, total2)
	}
	if err := d.DeleteLoan(ctx, l.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := d.GetLoan(ctx, l.ID); err != ErrNotExist {
		t.Fatalf("deleted loan err=%v", err)
	}
}

func TestHoldUpsertTransitions(t *testing.T) {
	ctx := context.Background()
	d, _ := newPhase3bDB(t)
	cred := &Credential{Kind: "libby_card", Label: "PPLC", Priority: 10, Enabled: true, Settings: "{}"}
	if err := d.CreateCredential(ctx, cred); err != nil {
		t.Fatal(err)
	}
	wd := int64(30)
	h := &Hold{CredentialID: &cred.ID, Source: "libby_card", LibraryKey: "pplc", TitleID: "777",
		HoldID: "777", Title: "Held", Author: "A. Author", Format: "ebook-epub-adobe",
		State: "waiting", PlacedAt: Now()}
	h.WaitDays = &wd
	saved, err := d.UpsertHold(ctx, h)
	if err != nil || saved.ID == 0 {
		t.Fatalf("upsert hold: %+v err=%v", saved, err)
	}
	// Same credential+source+title among open states merges.
	now := Now()
	h2 := &Hold{CredentialID: &cred.ID, Source: "libby_card", TitleID: "777", HoldID: "777",
		State: "ready", ReadyAt: &now, Title: "Held"}
	merged, err := d.UpsertHold(ctx, h2)
	if err != nil {
		t.Fatal(err)
	}
	if merged.ID != saved.ID || merged.State != "ready" || merged.ReadyAt == nil || merged.Title != "Held" {
		t.Fatalf("merged=%+v", merged)
	}
	rows, _ := d.ListHolds(ctx, HoldFilter{Limit: 10})
	if len(rows) != 1 {
		t.Fatalf("holds rows=%d want 1", len(rows))
	}
	ready, err := d.HoldsReady(ctx)
	if err != nil || len(ready) != 1 || ready[0].ID != saved.ID {
		t.Fatalf("ready=%+v err=%v", ready, err)
	}
	// Closing the hold allows a new open hold for the same title.
	merged.State = "cancelled"
	merged.CancelledAt = &now
	if err := d.UpdateHold(ctx, merged); err != nil {
		t.Fatal(err)
	}
	h3 := &Hold{CredentialID: &cred.ID, Source: "libby_card", TitleID: "777", State: "waiting", PlacedAt: Now()}
	saved3, err := d.UpsertHold(ctx, h3)
	if err != nil || saved3.ID == saved.ID {
		t.Fatalf("new hold after cancel=%+v err=%v", saved3, err)
	}
}

func TestQuotaUsageAndReset(t *testing.T) {
	ctx := context.Background()
	d, _ := newPhase3bDB(t)
	cred := &Credential{Kind: "ia_account", Label: "IA", Priority: 10, Enabled: true, Settings: "{}"}
	if err := d.CreateCredential(ctx, cred); err != nil {
		t.Fatal(err)
	}
	day := "2026-12-31"
	u1, err := d.AddQuotaUsage(ctx, cred.ID, "ia", day, 1, 5)
	if err != nil || u1 != 1 {
		t.Fatalf("used1=%d err=%v", u1, err)
	}
	u2, _ := d.AddQuotaUsage(ctx, cred.ID, "ia", day, 1, 5)
	if u2 != 2 {
		t.Fatalf("used2=%d want 2", u2)
	}
	u3, _ := d.AddQuotaUsage(ctx, cred.ID, "ia", "2027-01-01", 1, 5)
	if u3 != 1 {
		t.Fatalf("next day used=%d want 1", u3)
	}
	used, lim := d.QuotaForDay(ctx, cred.ID, "ia", day)
	if used != 2 || lim != 5 {
		t.Fatalf("quota day=%d/%d", used, lim)
	}
	// QuotaForCredential reads the latest row.
	q := d.QuotaForCredential(ctx, cred.ID)
	if q == nil || q.Day != "2027-01-01" || q.Used != 1 || q.Limit != 5 {
		t.Fatalf("latest quota=%+v", q)
	}
	// ResetQuotaStatus only resets when the latest day is before today.
	_ = d.SetCredentialStatus(ctx, cred.ID, "quota_exhausted", "cap")
	if n, _ := d.ResetQuotaStatus(ctx); n != 0 {
		t.Fatalf("same-day reset count=%d want 0", n)
	}
	if _, err := d.ExecContext(ctx, `UPDATE quota_usage SET day='2000-01-01' WHERE credential_id=? AND day='2027-01-01'`, cred.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := d.ExecContext(ctx, `UPDATE quota_usage SET day='2000-01-02' WHERE credential_id=? AND day=?`, cred.ID, day); err != nil {
		t.Fatal(err)
	}
	if n, _ := d.ResetQuotaStatus(ctx); n != 1 {
		t.Fatalf("old-day reset count=%d want 1", n)
	}
	c, _ := d.GetCredential(ctx, cred.ID)
	if c.Status != "ok" {
		t.Fatalf("status=%s", c.Status)
	}
}

func TestLendingSessionRoundTrip(t *testing.T) {
	ctx := context.Background()
	d, box := newPhase3bDB(t)
	cred := &Credential{Kind: "libby_card", Label: "PPLC", Priority: 10, Enabled: true, Settings: "{}"}
	if err := d.CreateCredential(ctx, cred); err != nil {
		t.Fatal(err)
	}
	wid := int64(235)
	s := &LendingSession{CredentialID: cred.ID, Source: "libby_card", Identity: "jwt-secret-token",
		Chip: "chip-1", CardID: "card-1", WebsiteID: &wid, ILS: "pinellas", Extra: "{}"}
	if err := d.PutSession(ctx, s, box); err != nil {
		t.Fatal(err)
	}
	got, err := d.GetSession(ctx, cred.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.Chip != "chip-1" || got.CardID != "card-1" || got.ILS != "pinellas" || got.WebsiteID == nil || *got.WebsiteID != 235 {
		t.Fatalf("session=%+v", got)
	}
	if strings.Contains(string(got.IdentityEnc), "jwt-secret-token") {
		t.Fatal("identity stored in plaintext")
	}
	if SessionIdentity(got, box) != "jwt-secret-token" {
		t.Fatal("decrypted identity mismatch")
	}
	// Upsert updates the same row.
	got.CardID = "card-2"
	if err := d.PutSession(ctx, got, box); err != nil {
		t.Fatal(err)
	}
	got2, _ := d.GetSession(ctx, cred.ID)
	if got2.CardID != "card-2" || got2.Chip != "chip-1" {
		t.Fatalf("upserted session=%+v", got2)
	}
	if err := d.DeleteSession(ctx, cred.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := d.GetSession(ctx, cred.ID); err != ErrNotExist {
		t.Fatalf("deleted session err=%v", err)
	}
}
