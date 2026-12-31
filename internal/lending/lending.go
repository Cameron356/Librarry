// Package lending defines the Lending plugin contract, credential schemas,
// the provider registry and the priority chain used by the wanted engine.
package lending

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/cookiejar"
	"sync"
	"time"

	"github.com/Cameron356/librarry/internal/config"
	"github.com/Cameron356/librarry/internal/crypto"
	"github.com/Cameron356/librarry/internal/store"
)

// Capabilities describes what a provider can do.
type Capabilities struct {
	Search   bool
	Borrow   bool
	Download bool
	Return   bool
	Renew    bool
	Holds    bool
	Quota    bool
}

// Query is a catalog search request.
type Query struct {
	Title  string `json:"title,omitempty"`
	Author string `json:"author,omitempty"`
	Series string `json:"series,omitempty"`
	ISBN   string `json:"isbn,omitempty"`
	Limit  int    `json:"limit,omitempty"`
}

// Holding is one catalog search result.
type Holding struct {
	Source       string   `json:"source"`
	CredentialID int64    `json:"credential_id"`
	LibraryKey   string   `json:"library_key"`
	TitleID      string   `json:"title_id"`
	Title        string   `json:"title"`
	Author       string   `json:"author"`
	Series       string   `json:"series"`
	SeriesIndex  string   `json:"series_index,omitempty"`
	Year         string   `json:"year,omitempty"`
	ISBN         string   `json:"isbn,omitempty"`
	Format       string   `json:"format"`
	Formats      []string `json:"formats"`
	Available    bool     `json:"available"`
	Holdable     bool     `json:"holdable"`
	Owned        bool     `json:"owned"`
	WaitDays     int      `json:"wait_days"`
	Holds        int      `json:"holds"`
	Raw          string   `json:"raw,omitempty"`
}

// BorrowRequest asks a provider to borrow a title.
type BorrowRequest struct {
	TitleID string
	Format  string
	Days    int
}

// Loan is a provider-side loan.
type Loan struct {
	ExternalID string     `json:"external_id"`
	TitleID    string     `json:"title_id"`
	CardID     string     `json:"card_id,omitempty"`
	LibraryKey string     `json:"library_key,omitempty"`
	Format     string     `json:"format,omitempty"`
	Title      string     `json:"title,omitempty"`
	Author     string     `json:"author,omitempty"`
	BorrowedAt time.Time  `json:"borrowed_at"`
	ExpiresAt  *time.Time `json:"expires_at,omitempty"`
	Raw        string     `json:"raw,omitempty"`
}

// Artifact is a downloaded file or licence to be imported.
type Artifact struct {
	Kind        string `json:"kind"` // "acsm" | "epub" | "lcp_epub"
	File        string `json:"file"`
	License     []byte `json:"-"`
	Filename    string `json:"filename,omitempty"`
	DecryptHint string `json:"decrypt_hint,omitempty"`
}

// Hold is a provider-side hold.
type Hold struct {
	HoldID    string     `json:"hold_id"`
	TitleID   string     `json:"title_id"`
	Title     string     `json:"title"`
	Author    string     `json:"author"`
	CardID    string     `json:"card_id,omitempty"`
	Format    string     `json:"format,omitempty"`
	State     string     `json:"state"`
	Position  int        `json:"position"`
	WaitDays  int        `json:"wait_days"`
	ReadyAt   *time.Time `json:"ready_at,omitempty"`
	Library   string     `json:"library_key,omitempty"`
	ExtraJSON string     `json:"-"`
}

// Card is one library card linked to an account.
type Card struct {
	ID        string `json:"id"`
	Name      string `json:"name"`
	WebsiteID int64  `json:"website_id"`
}

// AccountState is the remote loan/hold/card snapshot from Sync.
type AccountState struct {
	Cards []Card `json:"cards"`
	Loans []Loan `json:"loans"`
	Holds []Hold `json:"holds"`
}

// QuotaInfo is the per-day quota summary.
type QuotaInfo struct {
	Limit int    `json:"limit"`
	Used  int    `json:"used"`
	Day   string `json:"day"`
}

// Provider is a lending source bound to one credential.
type Provider interface {
	Kind() string
	Capabilities() Capabilities
	Test(ctx context.Context, c *Cred) TestResult
	Search(ctx context.Context, q Query) ([]Holding, error)
	Borrow(ctx context.Context, r BorrowRequest) (*Loan, error)
	Download(ctx context.Context, l *Loan, opts DownloadOptions) (*Artifact, error)
	Return(ctx context.Context, l *Loan) error
	Renew(ctx context.Context, l *Loan, days int) (*Loan, error)
	Sync(ctx context.Context) (*AccountState, error)
	Holds(ctx context.Context) ([]Hold, error)
	PlaceHold(ctx context.Context, titleID, format string) (*Hold, error)
	CancelHold(ctx context.Context, h *Hold) error
	Quota(ctx context.Context) (*QuotaInfo, error)
}

// DownloadOptions tunes a Download call.
type DownloadOptions struct {
	WorkDir string
	Format  string
}

// ErrUnsupported is returned when a provider cannot perform an operation.
var ErrUnsupported = errors.New("lending: unsupported by this source")

// ErrLoginFailed is returned when a provider rejects the stored credentials.
var ErrLoginFailed = errors.New("lending: login failed")

// BorrowError is a structured borrow refusal (chain falls through).
type BorrowError struct {
	Code    string
	Message string
}

func (e *BorrowError) Error() string {
	if e.Message != "" {
		return e.Code + ": " + e.Message
	}
	return e.Code
}

// TestResult is the response shape of POST /credential/{id}/test.
type TestResult struct {
	OK      bool           `json:"ok"`
	Status  string         `json:"status"`
	Message string         `json:"message"`
	Details map[string]any `json:"details,omitempty"`
	Quota   *QuotaInfo     `json:"quota,omitempty"`
}

// Session is the cached provider session (e.g. Libby chip identity).
type Session struct {
	Source    string
	Chip      string
	Identity  string
	CardID    string
	WebsiteID int64
	ILS       string
	Extra     map[string]any
}

// Cred is the decrypted credential passed to providers.
type Cred struct {
	ID         int64
	Kind       string
	Label      string
	Settings   map[string]any
	Secrets    map[string]any
	Priority   int
	Session    *Session
	Credential *store.Credential
}

// Setting returns a string setting (or "").
func (c *Cred) Setting(key string) string {
	if c == nil || c.Settings == nil {
		return ""
	}
	return asString(c.Settings[key])
}

// SettingInt returns an int setting or def.
func (c *Cred) SettingInt(key string, def int) int {
	if c == nil || c.Settings == nil {
		return def
	}
	if v, ok := asInt(c.Settings[key]); ok {
		return v
	}
	return def
}

// Secret returns a secret value as string.
func (c *Cred) Secret(key string) string {
	if c == nil || c.Secrets == nil {
		return ""
	}
	return asString(c.Secrets[key])
}

func asString(v any) string {
	switch t := v.(type) {
	case nil:
		return ""
	case string:
		return t
	case json.Number:
		return t.String()
	case float64:
		if t == float64(int64(t)) {
			return jsonIntString(int64(t))
		}
	}
	b, _ := json.Marshal(v)
	return string(b)
}

func jsonIntString(n int64) string {
	if n == 0 {
		return "0"
	}
	neg := n < 0
	if neg {
		n = -n
	}
	var buf [20]byte
	i := len(buf)
	for n > 0 {
		i--
		buf[i] = byte('0' + n%10)
		n /= 10
	}
	if neg {
		i--
		buf[i] = '-'
	}
	return string(buf[i:])
}

func asInt(v any) (int, bool) {
	switch t := v.(type) {
	case int:
		return t, true
	case int64:
		return int(t), true
	case float64:
		return int(t), true
	case json.Number:
		n, err := t.Int64()
		if err != nil {
			return 0, false
		}
		return int(n), true
	case string:
		var n int
		if _, err := fmtSscan(t, &n); err == nil {
			return n, true
		}
	}
	return 0, false
}

func asBool(v any) bool {
	switch t := v.(type) {
	case bool:
		return t
	case string:
		return t == "true" || t == "1"
	case float64:
		return t != 0
	}
	return false
}

// Browser is the injectable headless-browser fallback (Playwright in production).
type Browser interface {
	// AcquireLibby signs in to libbyapp.com with the card and returns a session.
	AcquireLibby(ctx context.Context, key string, cred *Cred, profileDir string) (*Session, error)
	// DownloadLibbyACSM runs the manual borrow/shelf/Read With/Other Options/EPUB
	// flow and returns the fetched .acsm bytes.
	DownloadLibbyACSM(ctx context.Context, sess *Session, titleID string) ([]byte, error)
}

// LibbyCredBrowser is an optional extension implemented by browser drivers that
// can also sign in during DownloadLibbyACSM using the credential (needed when
// the persistent profile has not been signed in to libbyapp.com yet).
type LibbyCredBrowser interface {
	DownloadLibbyACSMCred(ctx context.Context, sess *Session, titleID string, cred *Cred, profileDir string) ([]byte, error)
}

// ACSMRequest is one ACSM fulfilment request.
type ACSMRequest struct {
	LoanID      int64
	Path        string
	Title       string
	Author      string
	Series      string
	Num         string
	Filename    string
	WorkDir     string
	IngestFresh bool
}

// ACSMResult is the outcome of fulfilling an .acsm file.
type ACSMResult struct {
	Status string `json:"status"` // "pending" | "importing" | "disabled" | "imported"
	Path   string `json:"path,omitempty"`
}

// ACSMFulfiller fulfils an .acsm artifact into an epub/pdf.
type ACSMFulfiller interface {
	Fulfill(ctx context.Context, req *ACSMRequest, log func(string)) (*ACSMResult, error)
}

// LCPUnlocker decrypts an LCP-encrypted epub with the account passphrase.
type LCPUnlocker interface {
	Unlock(ctx context.Context, epubPath string, license []byte, passphrase string, outPath string) error
}

// IngestFunc imports a local file through the ssh/ingest pipeline.
type IngestFunc func(item map[string]any, localFile string, state map[string]any, log func(string)) (map[string]any, error)

// Env is the shared runtime environment passed to every provider.
type Env struct {
	HTTP    *http.Client
	DB      *store.DB
	Cfg     *config.Settings
	Box     *crypto.Box
	Browser Browser
	ACSM    ACSMFulfiller
	LCP     LCPUnlocker
	Ingest  IngestFunc
	Notify  NotifyFunc
	Now     func() time.Time
	WorkDir string
	Log     func(format string, args ...any)

	mu sync.Map // credID int64 -> *sync.Mutex
}

// Clock returns the environment clock.
func (e *Env) Clock() time.Time {
	if e != nil && e.Now != nil {
		return e.Now().UTC()
	}
	return time.Now().UTC()
}

// Today returns the UTC YYYY-MM-DD for quota accounting.
func (e *Env) Today() string { return e.Clock().Format("2006-01-02") }

// LockCred locks the per-credential mutex and returns the unlock func.
func (e *Env) LockCred(credID int64) func() {
	v, _ := e.mu.LoadOrStore(credID, &sync.Mutex{})
	m := v.(*sync.Mutex)
	m.Lock()
	return m.Unlock
}

// Client returns a fresh HTTP client with a cookie jar and the configured timeout.
func (e *Env) Client() *http.Client {
	timeout := 30 * time.Second
	if e.DB != nil {
		if n := e.DB.SettingInt(context.Background(), "lending.http_timeout_seconds", 30); n > 0 {
			timeout = time.Duration(n) * time.Second
		}
	}
	c := &http.Client{Timeout: timeout, Jar: newJar()}
	if e.HTTP != nil {
		c.Transport = e.HTTP.Transport
		if e.HTTP.Timeout > 0 {
			c.Timeout = e.HTTP.Timeout
		}
	}
	return c
}

func (e *Env) logf(format string, args ...any) {
	if e != nil && e.Log != nil {
		e.Log(format, args...)
	}
}

// NewCred builds a Cred from a stored credential row.
func (e *Env) NewCred(row *store.Credential) (*Cred, error) {
	c := &Cred{ID: row.ID, Kind: row.Kind, Label: row.Label, Priority: row.Priority, Credential: row}
	c.Settings = map[string]any{}
	if row.Settings != "" {
		_ = json.Unmarshal([]byte(row.Settings), &c.Settings)
	}
	if len(row.SecretEnc) > 0 && e.Box != nil {
		secrets := map[string]any{}
		if err := e.Box.DecryptJSON(row.SecretEnc, &secrets); err == nil {
			c.Secrets = secrets
		}
	}
	if c.Secrets == nil {
		c.Secrets = map[string]any{}
	}
	if e.DB != nil {
		if srow, err := e.DB.GetSession(context.Background(), row.ID); err == nil {
			sess := &Session{
				Source: srow.Source, Chip: srow.Chip, CardID: srow.CardID,
				Identity: store.SessionIdentity(srow, e.Box), ILS: srow.ILS,
			}
			if srow.WebsiteID != nil {
				sess.WebsiteID = *srow.WebsiteID
			}
			if srow.Extra != "" {
				_ = json.Unmarshal([]byte(srow.Extra), &sess.Extra)
			}
			c.Session = sess
		}
	}
	return c, nil
}

// Tester is the seam the API uses for POST /credential/{id}/test.
type Tester interface {
	TestCredential(ctx context.Context, c *Cred) TestResult
}

func newJar() http.CookieJar {
	j, _ := cookiejar.New(nil)
	return j
}

func fmtSscan(s string, out *int) (int, error) {
	return fmt.Sscan(s, out)
}
