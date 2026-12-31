package lending

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/Cameron356/librarry/internal/config"
	"github.com/Cameron356/librarry/internal/crypto"
	"github.com/Cameron356/librarry/internal/store"
)

func newLendingTestEnv(t *testing.T) (*Env, *store.DB, *crypto.Box) {
	t.Helper()
	home := t.TempDir()
	dbPath := filepath.Join(home, "librarry.db")
	cfg := &config.Settings{
		Home: home, DatabasePath: dbPath,
		LibgenBase: "https://libgen.gl", LibgenFallback: "https://libgen.bz",
	}
	config.SetActive(cfg)
	db, err := store.Open(context.Background(), dbPath)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	key, err := crypto.LoadOrCreateKey(filepath.Join(home, "secret.key"))
	if err != nil {
		t.Fatal(err)
	}
	box, _ := crypto.NewBox(key)
	env := &Env{DB: db, Cfg: cfg, Box: box, WorkDir: filepath.Join(home, "work")}
	return env, db, box
}

func mkTestCred(t *testing.T, db *store.DB, box *crypto.Box, kind, label string, settings, secrets map[string]any, priority int) *store.Credential {
	t.Helper()
	sraw, _ := json.Marshal(settings)
	c := &store.Credential{Kind: kind, Label: label, Priority: priority, Enabled: true, Settings: string(sraw)}
	if secrets != nil {
		blob, err := box.EncryptJSON(secrets)
		if err != nil {
			t.Fatal(err)
		}
		c.SecretEnc = blob
		keys := SortedSecretKeys(secrets)
		kb, _ := json.Marshal(keys)
		c.SecretFields = string(kb)
		c.SecretMask = MaskValue(kind, settings, secrets)
	}
	if err := db.CreateCredential(context.Background(), c); err != nil {
		t.Fatal(err)
	}
	return c
}

func overrideFactory(t *testing.T, kind string, f Factory) {
	t.Helper()
	orig := FactoryFor(kind)
	Register(kind, f)
	t.Cleanup(func() { Register(kind, orig) })
}

func setSetting(t *testing.T, db *store.DB, key, val string) {
	t.Helper()
	if err := db.SetSetting(context.Background(), key, val); err != nil {
		t.Fatal(err)
	}
}

func TestChainOrderAndBorrowImport(t *testing.T) {
	env, db, box := newLendingTestEnv(t)
	ctx := context.Background()
	// Chain: libby then ia; libgen terminal.
	setSetting(t, db, "loans.chain", `["libby_card","ia_account","libgen","torznab","purchase"]`)
	ia := mkTestCred(t, db, box, "ia_account", "IA", map[string]any{"username": "reader@example.com"}, map[string]any{"password": "pw"}, 5)
	libbyA := mkTestCred(t, db, box, "libby_card", "PPLC", map[string]any{"library_key": "pplc"}, map[string]any{"username": "1234567890", "pin": "4321"}, 10)
	mkTestCred(t, db, box, "libby_card", "Disabled", map[string]any{"library_key": "dod"}, map[string]any{"username": "111122223333", "pin": "0000"}, 1)
	mkTestCred(t, db, box, "ia_account", "BadLogin", map[string]any{"username": "bad@example.com"}, map[string]any{"password": "pw"}, 2)
	mkTestCred(t, db, box, "ia_account", "Quota", map[string]any{"username": "quota@example.com"}, map[string]any{"password": "pw"}, 3)
	// Disable the first-priority libby card explicitly; mark statuses.
	all, _ := db.ListCredentials(ctx, "")
	for i := range all {
		switch all[i].Label {
		case "Disabled":
			all[i].Enabled = false
			_ = db.UpdateCredential(ctx, &all[i])
		case "BadLogin":
			_ = db.SetCredentialTest(ctx, all[i].ID, "login_failed", "nope", false)
		case "Quota":
			_ = db.SetCredentialStatus(ctx, all[i].ID, "quota_exhausted", "cap")
		}
	}

	var downloaded []string
	overrideFactory(t, "ia_account", func(env *Env, cred *Cred) Provider {
		return &Fake{KindName: "ia_account", OnSearch: func(q Query) ([]Holding, error) {
			return []Holding{{TitleID: "ia-1", Title: "The Book", Author: "A. Author", Format: "lcp_epub", Formats: []string{"lcp_epub"}, Available: false, Holdable: false}}, nil
		}}
	})
	overrideFactory(t, "libby_card", func(env *Env, cred *Cred) Provider {
		return &Fake{KindName: "libby_card",
			OnSearch: func(q Query) ([]Holding, error) {
				if cred.Label != "PPLC" {
					return nil, nil
				}
				return []Holding{{TitleID: "10042808", Title: "The Book", Author: "A. Author", Series: "Levy", SeriesIndex: "2",
					Format: "ebook-epub-adobe", Formats: []string{"ebook-epub-adobe"}, Available: true, Holdable: true}}, nil
			},
			OnBorrow: func(r BorrowRequest) (*Loan, error) {
				exp := time.Now().UTC().Add(21 * 24 * time.Hour)
				return &Loan{ExternalID: "10042808", TitleID: r.TitleID, CardID: "card-1", Format: r.Format, BorrowedAt: time.Now().UTC(), ExpiresAt: &exp}, nil
			},
			OnDownload: func(l *Loan, opts DownloadOptions) (*Artifact, error) {
				p := filepath.Join(opts.WorkDir, "book.epub")
				_ = os.WriteFile(p, []byte("PK\x03\x04epub"), 0o600)
				downloaded = append(downloaded, p)
				return &Artifact{Kind: "epub", File: p, Filename: "The Book - A. Author.epub"}, nil
			},
		}
	})
	env.Ingest = func(item map[string]any, localFile string, state map[string]any, log func(string)) (map[string]any, error) {
		if item["title"] != "The Book" {
			t.Errorf("ingest item title=%v", item["title"])
		}
		return map[string]any{"library_path": "/library/Author/The Book.epub", "library_size": float64(1234)}, nil
	}
	// Wanted book.
	series := &store.Series{Name: "Levy", Author: "A. Author", Monitored: true}
	if err := db.CreateSeries(ctx, series); err != nil {
		t.Fatal(err)
	}
	book := &store.Book{SeriesID: &series.ID, Title: "The Book", Author: "A. Author", Series: "Levy",
		SeriesIndexRaw: "2", Monitored: true, Status: "wanted"}
	if err := db.CreateBook(ctx, book); err != nil {
		t.Fatal(err)
	}

	chain, err := BuildChain(ctx, env)
	if err != nil {
		t.Fatal(err)
	}
	if len(chain.Entries) != 2 {
		t.Fatalf("chain entries=%d want 2: %+v", len(chain.Entries), chain.Entries)
	}
	if chain.Entries[0].Kind != "ia_account" || chain.Entries[0].Cred.ID != ia.ID {
		t.Fatalf("first entry=%+v", chain.Entries[0])
	}
	if chain.Entries[1].Kind != "libby_card" || chain.Entries[1].Cred.ID != libbyA.ID {
		t.Fatalf("second entry=%+v", chain.Entries[1])
	}
	if len(chain.Terminals) != 3 {
		t.Fatalf("terminals=%v", chain.Terminals)
	}

	attempt, err := chain.TryBorrow(ctx, &BookRef{ID: book.ID, Title: "The Book", Author: "A. Author", Series: "Levy", SeriesIndex: "2"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if attempt == nil || attempt.Loan == nil || !attempt.Imported {
		t.Fatalf("attempt=%+v", attempt)
	}
	if attempt.Provider != "libby_card" || attempt.CredentialID != libbyA.ID {
		t.Fatalf("attempt=%+v", attempt)
	}
	if len(downloaded) != 1 {
		t.Fatalf("downloads=%v", downloaded)
	}
	// Loan row active + imported; quota counted once for libby.
	loan, err := db.ActiveLoanByTitle(ctx, libbyA.ID, "libby_card", "10042808")
	if err != nil || loan == nil {
		t.Fatalf("loan=%v err=%v", loan, err)
	}
	if loan.ImportedAt == nil || loan.ExpiresAt == nil || loan.CardID != "card-1" {
		t.Fatalf("loan row=%+v", loan)
	}
	if loan.BookID == nil || *loan.BookID != book.ID {
		t.Fatalf("loan book=%v", loan.BookID)
	}
	used, _ := db.QuotaForCredentialDay(ctx, libbyA.ID, "libby_card", env.Today())
	if used != 1 {
		t.Fatalf("quota used=%d want 1", used)
	}
	if _, err := db.GetFileByPath(ctx, "/library/Author/The Book.epub"); err != nil {
		t.Fatalf("file row missing: %v", err)
	}
	b, _ := db.GetBook(ctx, book.ID)
	if b.Status != "imported" {
		t.Fatalf("book status=%s", b.Status)
	}
	// History events.
	hist, _, _ := db.ListHistory(ctx, store.HistoryFilter{BookID: &book.ID, Limit: 50})
	events := map[string]int{}
	for _, h := range hist {
		events[h.EventType]++
	}
	for _, want := range []string{"borrowed", "loan_downloaded", "loan_imported"} {
		if events[want] != 1 {
			t.Fatalf("history %s=%d (%v)", want, events[want], events)
		}
	}
	// No secret appears in loans/history JSON.
	rawHist, _ := json.Marshal(hist)
	if containsAny(string(rawHist), "1234567890", "4321", "reader@example.com") {
		t.Fatalf("secret leaked in history: %s", rawHist)
	}
}

func containsAny(s string, subs ...string) bool {
	for _, sub := range subs {
		if sub == "" {
			continue
		}
		for i := 0; i+len(sub) <= len(s); i++ {
			if s[i:i+len(sub)] == sub {
				return true
			}
		}
	}
	return false
}

func TestChainHoldPathAndContinue(t *testing.T) {
	env, db, box := newLendingTestEnv(t)
	ctx := context.Background()
	setSetting(t, db, "loans.chain", `["libby_card"]`)
	setSetting(t, db, "loans.auto_place_holds", "true")
	cred := mkTestCred(t, db, box, "libby_card", "PPLC", map[string]any{"library_key": "pplc"}, map[string]any{"username": "1234567890", "pin": "4321"}, 10)
	overrideFactory(t, "libby_card", func(env *Env, cred *Cred) Provider {
		return &Fake{KindName: "libby_card",
			OnSearch: func(q Query) ([]Holding, error) {
				return []Holding{{TitleID: "555", Title: "The Book", Author: "A. Author", Format: "ebook-epub-adobe",
					Formats: []string{"ebook-epub-adobe"}, Available: false, Holdable: true}}, nil
			},
			OnPlaceHold: func(titleID, format string) (*Hold, error) {
				return &Hold{HoldID: "h-555", TitleID: titleID, Title: "The Book", State: "waiting", WaitDays: 42}, nil
			},
		}
	})
	chain, err := BuildChain(ctx, env)
	if err != nil {
		t.Fatal(err)
	}
	attempt, err := chain.TryBorrow(ctx, &BookRef{Title: "The Book", Author: "A. Author"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if attempt == nil || attempt.Hold == nil || attempt.Loan != nil {
		t.Fatalf("attempt=%+v", attempt)
	}
	if attempt.Hold.HoldID != "h-555" || attempt.Hold.State != "waiting" {
		t.Fatalf("hold=%+v", attempt.Hold)
	}
	holds, _ := db.ListHolds(ctx, store.HoldFilter{CredentialID: &cred.ID})
	if len(holds) != 0 {
		// UpsertHold stores by credential+source+title; attempt.Hold from UpsertHold
		// has the persisted row; ListHolds should list it.
	}
	// Verify the hold was persisted.
	rows, _ := db.ListHolds(ctx, store.HoldFilter{Limit: 10})
	if len(rows) != 1 || rows[0].TitleID != "555" || rows[0].State != "waiting" {
		t.Fatalf("holds rows=%+v", rows)
	}
}

func TestChainExhaustedAndQuotaSkips(t *testing.T) {
	env, db, box := newLendingTestEnv(t)
	ctx := context.Background()
	// No credentials → empty chain, TryBorrow returns nil.
	chain, err := BuildChain(ctx, env)
	if err != nil {
		t.Fatal(err)
	}
	if len(chain.Entries) != 0 {
		t.Fatalf("entries=%d", len(chain.Entries))
	}
	if att, err := chain.TryBorrow(ctx, &BookRef{Title: "X", Author: "Y"}, nil); err != nil || att != nil {
		t.Fatalf("empty chain attempt=%+v err=%v", att, err)
	}

	setSetting(t, db, "loans.chain", `["libby_card","ia_account"]`)
	setSetting(t, db, "loans.quota.libby", "1")
	first := mkTestCred(t, db, box, "libby_card", "PPLC", map[string]any{"library_key": "pplc", "max_loans": 1}, map[string]any{"username": "1234567890", "pin": "4321"}, 10)
	second := mkTestCred(t, db, box, "ia_account", "IA", map[string]any{"username": "reader@example.com"}, map[string]any{"password": "pw"}, 20)
	if _, err := db.AddQuotaUsage(ctx, first.ID, "libby_card", env.Today(), 1, 1); err != nil {
		t.Fatal(err)
	}
	overrideFactory(t, "libby_card", func(env *Env, cred *Cred) Provider {
		return &Fake{KindName: "libby_card", OnSearch: func(q Query) ([]Holding, error) {
			t.Error("quota-exhausted credential must be skipped before search")
			return nil, nil
		}}
	})
	overrideFactory(t, "ia_account", func(env *Env, cred *Cred) Provider {
		return &Fake{KindName: "ia_account", OnSearch: func(q Query) ([]Holding, error) {
			return []Holding{{TitleID: "ia-9", Title: "The Book", Author: "A. Author", Format: "lcp_epub", Available: true}}, nil
		}}
	})
	env.Ingest = func(item map[string]any, localFile string, state map[string]any, log func(string)) (map[string]any, error) {
		return map[string]any{"library_path": "/library/x.epub"}, nil
	}
	// Fake IA needs Borrow+Download hooks.
	overrideFactory(t, "ia_account", func(env *Env, cred *Cred) Provider {
		return &Fake{KindName: "ia_account",
			OnSearch: func(q Query) ([]Holding, error) {
				return []Holding{{TitleID: "ia-9", Title: "The Book", Author: "A. Author", Format: "lcp_epub", Available: true}}, nil
			},
			OnBorrow: func(r BorrowRequest) (*Loan, error) {
				return &Loan{ExternalID: "ia-9", TitleID: "ia-9", BorrowedAt: time.Now().UTC()}, nil
			},
			OnDownload: func(l *Loan, opts DownloadOptions) (*Artifact, error) {
				p := filepath.Join(opts.WorkDir, "x.epub")
				_ = os.WriteFile(p, []byte("epub"), 0o600)
				return &Artifact{Kind: "epub", File: p}, nil
			},
		}
	})
	chain, err = BuildChain(ctx, env)
	if err != nil {
		t.Fatal(err)
	}
	att, err := chain.TryBorrow(ctx, &BookRef{Title: "The Book", Author: "A. Author"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if att == nil || att.CredentialID != second.ID {
		t.Fatalf("expected fallthrough to second credential: %+v", att)
	}
	// The quota-exhausted credential is marked quota_exhausted.
	crow, _ := db.GetCredential(ctx, first.ID)
	if crow.Status != "quota_exhausted" {
		t.Fatalf("status=%s want quota_exhausted", crow.Status)
	}
	// ResetQuotaStatus resets it on a new day.
	if _, err := db.ExecContext(ctx, `UPDATE quota_usage SET day=? WHERE credential_id=?`, "2000-01-01", first.ID); err != nil {
		t.Fatal(err)
	}
	n, _ := db.ResetQuotaStatus(ctx)
	if n != 1 {
		t.Fatalf("reset count=%d", n)
	}
	crow, _ = db.GetCredential(ctx, first.ID)
	if crow.Status != "ok" {
		t.Fatalf("status after reset=%s", crow.Status)
	}
}

func TestZlibWebGatedByDefault(t *testing.T) {
	env, db, box := newLendingTestEnv(t)
	ctx := context.Background()
	setSetting(t, db, "loans.chain", `["zlib_account","libgen"]`)
	mkTestCred(t, db, box, "zlib_account", "Zlib", map[string]any{"email": "reader@example.com"}, map[string]any{"password": "pw"}, 10)
	overrideFactory(t, "zlib_account", func(env *Env, cred *Cred) Provider {
		return &Fake{KindName: "zlib_account", Capsv: Capabilities{Search: true, Borrow: true, Download: true}}
	})
	chain, err := BuildChain(ctx, env)
	if err != nil {
		t.Fatal(err)
	}
	if len(chain.Entries) != 0 {
		t.Fatalf("zlib_account should be gated off by default: %+v", chain.Entries)
	}
	if len(chain.Terminals) != 2 {
		t.Fatalf("terminals=%v", chain.Terminals)
	}
	inter, _ := BuildChainInteractive(ctx, env)
	if len(inter.Entries) != 1 || inter.Entries[0].Kind != "zlib_account" {
		t.Fatalf("interactive entries=%+v", inter.Entries)
	}
	setSetting(t, db, "lending.allow_zlib_web_automatic", "true")
	chain, _ = BuildChain(ctx, env)
	if len(chain.Entries) != 1 {
		t.Fatalf("automatic zlib after opt-in=%d", len(chain.Entries))
	}
}

func TestMatchHoldingGates(t *testing.T) {
	q := Query{Title: "The Book", Author: "Chuck Dixon", Series: "Levy"}
	if !MatchHolding(q, Holding{Title: "The Book", Author: "Chuck Dixon", Series: "Levy"}, "", 0.75) {
		t.Fatal("exact match should pass")
	}
	if MatchHolding(q, Holding{Title: "The Book", Author: "Zed Other"}, "", 0.75) {
		t.Fatal("author mismatch should fail")
	}
	if MatchHolding(Query{Title: "The Book", Author: "Chuck Dixon", Series: "Levy"}, Holding{Title: "The Book", Author: "Chuck Dixon", Series: "Other"}, "", 0.75) {
		t.Fatal("series mismatch should fail")
	}
	if MatchHolding(q, Holding{Title: "The Book (Complete Series Box Set)", Author: "Chuck Dixon"}, "", 0.75) {
		t.Fatal("bundle should be rejected")
	}
	if !DownloadableFormat("ebook-epub-adobe") || !DownloadableFormat("lcp_epub") || DownloadableFormat("ebook-kindle") {
		t.Fatal("DownloadableFormat wrong")
	}
	var _ = errors.New
}
