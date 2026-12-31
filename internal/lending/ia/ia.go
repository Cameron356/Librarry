// Package ia implements the Internet Archive lending provider using the
// verified archive.org xauthn/loans endpoints plus Open Library search.
package ia

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/Cameron356/librarry/internal/lending"
	"github.com/Cameron356/librarry/internal/store"
)

const kind = "ia_account"

func init() {
	lending.Register(kind, func(env *lending.Env, cred *lending.Cred) lending.Provider {
		return New(env, cred)
	})
}

// Provider is the Internet Archive lending provider.
type Provider struct {
	env  *lending.Env
	cred *lending.Cred
	http *http.Client

	mu         sync.Mutex
	loggedIn   bool
	screenname string
	sessionCk  map[string]string
}

// New builds the provider bound to one credential.
func New(env *lending.Env, cred *lending.Cred) *Provider {
	return &Provider{env: env, cred: cred, http: env.Client()}
}

func (p *Provider) Kind() string { return kind }

func (p *Provider) Capabilities() lending.Capabilities {
	return lending.Capabilities{Search: true, Borrow: true, Download: true, Return: true, Quota: true}
}

func (p *Provider) base() string {
	if p.env != nil && p.env.DB != nil {
		if v, err := p.env.DB.GetSetting(context.Background(), "lending.ia_base"); err == nil && strings.TrimSpace(v) != "" {
			v = strings.Trim(strings.TrimSpace(v), `"`)
			if v != "" {
				return strings.TrimRight(v, "/")
			}
		}
	}
	return "https://archive.org"
}

func (p *Provider) olBase() string {
	if p.env != nil && p.env.DB != nil {
		if v, err := p.env.DB.GetSetting(context.Background(), "lending.openlibrary_base"); err == nil && strings.TrimSpace(v) != "" {
			v = strings.Trim(strings.TrimSpace(v), `"`)
			if v != "" {
				return strings.TrimRight(v, "/")
			}
		}
	}
	return "https://openlibrary.org"
}

func (p *Provider) email() string {
	return strings.TrimSpace(p.cred.Setting("username"))
}

func (p *Provider) password() string { return p.cred.Secret("password") }

func (p *Provider) loanDays() int {
	if n := p.cred.SettingInt("loan_days", 14); n > 0 {
		return n
	}
	return 14
}

func (p *Provider) setCookies(cookies map[string]string) {
	p.mu.Lock()
	p.sessionCk = cookies
	p.mu.Unlock()
	u, _ := url.Parse(p.base())
	for name, val := range cookies {
		if name == "" || val == "" {
			continue
		}
		p.http.Jar.SetCookies(u, []*http.Cookie{{Name: name, Value: val, Path: "/"}})
	}
}

// Login authenticates against archive.org xauthn (csrf fallback).
func (p *Provider) Login(ctx context.Context) error {
	p.mu.Lock()
	if p.loggedIn {
		p.mu.Unlock()
		return nil
	}
	p.mu.Unlock()
	email, pw := p.email(), p.password()
	if email == "" || pw == "" {
		return lending.ErrLoginFailed
	}
	form := url.Values{}
	form.Set("email", email)
	form.Set("password", pw)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost,
		p.base()+"/services/xauthn/?op=login", strings.NewReader(form.Encode()))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Accept", "application/json")
	req.Header.Set("Referer", p.base()+"/account/login")
	req.Header.Set("User-Agent", "Librarry/1.0 (librarry)")
	resp, err := p.http.Do(req)
	if err != nil {
		return err
	}
	raw, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	var body struct {
		Success bool   `json:"success"`
		Message string `json:"message"`
		Values  struct {
			Screenname string            `json:"screenname"`
			Cookies    map[string]string `json:"cookies"`
		} `json:"values"`
	}
	if resp.StatusCode == 200 && json.Unmarshal(raw, &body) == nil && body.Success {
		if len(body.Values.Cookies) == 0 && len(resp.Cookies()) > 0 {
			m := map[string]string{}
			for _, c := range resp.Cookies() {
				m[c.Name] = c.Value
			}
			body.Values.Cookies = m
		}
		p.setCookies(body.Values.Cookies)
		p.mu.Lock()
		p.loggedIn = true
		p.screenname = body.Values.Screenname
		p.mu.Unlock()
		return nil
	}
	if isBadLogin(resp.StatusCode, raw) {
		return lending.ErrLoginFailed
	}
	// Fallback: csrf-token + JSON login.
	if err := p.loginCSRF(ctx, email, pw); err != nil {
		return err
	}
	return nil
}

func isBadLogin(status int, raw []byte) bool {
	if status == http.StatusUnauthorized || status == http.StatusForbidden {
		return true
	}
	s := strings.ToLower(string(raw))
	return strings.Contains(s, "bad_login") || strings.Contains(s, "incorrect") ||
		strings.Contains(s, "authentication failed")
}

func (p *Provider) loginCSRF(ctx context.Context, email, pw string) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, p.base()+"/services/csrf-token", nil)
	if err != nil {
		return err
	}
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", "Librarry/1.0 (librarry)")
	resp, err := p.http.Do(req)
	if err != nil {
		return err
	}
	raw, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	var tok struct {
		Value struct {
			Token string `json:"token"`
		} `json:"value"`
	}
	if err := json.Unmarshal(raw, &tok); err != nil || tok.Value.Token == "" {
		return lending.ErrLoginFailed
	}
	body, _ := json.Marshal(map[string]any{"username": email, "password": pw, "t": tok.Value.Token})
	req2, err := http.NewRequestWithContext(ctx, http.MethodPost, p.base()+"/services/account/login/", strings.NewReader(string(body)))
	if err != nil {
		return err
	}
	req2.Header.Set("Content-Type", "application/json")
	req2.Header.Set("Accept", "application/json")
	req2.Header.Set("X-Csrf-Token", tok.Value.Token)
	req2.Header.Set("User-Agent", "Librarry/1.0 (librarry)")
	resp2, err := p.http.Do(req2)
	if err != nil {
		return err
	}
	raw2, _ := io.ReadAll(resp2.Body)
	resp2.Body.Close()
	if resp2.StatusCode == 200 && !isBadLogin(resp2.StatusCode, raw2) {
		ck := map[string]string{}
		for _, c := range resp2.Cookies() {
			ck[c.Name] = c.Value
		}
		p.setCookies(ck)
		p.mu.Lock()
		p.loggedIn = true
		p.mu.Unlock()
		return nil
	}
	return lending.ErrLoginFailed
}

func (p *Provider) canBorrow() bool {
	return p.loggedIn
}

// Test performs the xauthn login only (never borrows).
func (p *Provider) Test(ctx context.Context, c *lending.Cred) lending.TestResult {
	start := p.env.Clock()
	err := p.Login(ctx)
	elapsed := p.env.Clock().Sub(start).Milliseconds()
	quota := lending.QuotaFor(p.env, p.cred, "ia")
	res := lending.TestResult{Quota: quota}
	_ = elapsed
	if err != nil {
		if errors.Is(err, lending.ErrLoginFailed) {
			res.OK = false
			res.Status = "login_failed"
			res.Message = "wrong email or password"
		} else {
			res.OK = false
			res.Status = "error"
			res.Message = lending.Scrub(p.cred, err.Error())
		}
		return res
	}
	res.OK = true
	res.Status = "ok"
	res.Message = fmt.Sprintf("logged in to archive.org (%s)", p.email())
	p.mu.Lock()
	sn := p.screenname
	p.mu.Unlock()
	res.Details = map[string]any{"screenname": sn}
	return res
}

// ---- search ----

type olDoc struct {
	Title        string   `json:"title"`
	AuthorName   []string `json:"author_name"`
	FirstPublish int      `json:"first_publish_year"`
	EbookAccess  string   `json:"ebook_access"`
	IA           []string `json:"ia"`
	ISBN         []string `json:"isbn"`
}

type metadataResp struct {
	Metadata struct {
		Title      string   `json:"title"`
		Creator    any      `json:"creator"`
		Collection []string `json:"collection"`
	} `json:"metadata"`
}

// Search finds borrowable IA scans via Open Library, confirmed against the
// IA metadata endpoint (collection must contain "inlibrary").
func (p *Provider) Search(ctx context.Context, q lending.Query) ([]lending.Holding, error) {
	limit := q.Limit
	if limit <= 0 {
		limit = 10
	}
	query := strings.TrimSpace(q.Title + " " + q.Author)
	if query == "" && q.ISBN != "" {
		query = q.ISBN
	}
	if query == "" {
		return nil, nil
	}
	u := p.olBase() + "/search.json?q=" + url.QueryEscape(query) +
		"&fields=title,author_name,first_publish_year,ebook_access,ia,isbn&limit=" + fmt.Sprint(limit*2)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", "Librarry/1.0 (librarry)")
	resp, err := p.http.Do(req)
	if err != nil {
		return nil, err
	}
	raw, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != 200 {
		return nil, fmt.Errorf("openlibrary HTTP %d", resp.StatusCode)
	}
	var sr struct {
		Docs []olDoc `json:"docs"`
	}
	if err := json.Unmarshal(raw, &sr); err != nil {
		return nil, err
	}
	out := []lending.Holding{}
	for _, d := range sr.Docs {
		if len(out) >= limit {
			break
		}
		if strings.ToLower(d.EbookAccess) != "borrowable" {
			continue
		}
		for _, id := range d.IA {
			if ctx.Err() != nil {
				return out, ctx.Err()
			}
			meta, merr := p.fetchMetadata(ctx, id)
			if merr != nil {
				continue
			}
			if !containsFold(meta.Metadata.Collection, "inlibrary") {
				continue
			}
			title := meta.Metadata.Title
			if title == "" {
				title = d.Title
			}
			author := creatorString(meta.Metadata.Creator)
			if author == "" && len(d.AuthorName) > 0 {
				author = strings.Join(d.AuthorName, ", ")
			}
			isbn := ""
			if len(d.ISBN) > 0 {
				isbn = d.ISBN[0]
			}
			rawSubset, _ := json.Marshal(map[string]any{
				"identifier": id, "title": title, "creator": author,
				"collection": meta.Metadata.Collection, "ebook_access": d.EbookAccess,
			})
			out = append(out, lending.Holding{
				Source: "ia", LibraryKey: "archive.org", TitleID: id, Title: title, Author: author,
				Year: fmt.Sprint(d.FirstPublish), ISBN: isbn, Format: "lcp_epub",
				Formats: []string{"lcp_epub", "lcp_pdf"}, Available: true, Holdable: false,
				Raw: string(rawSubset),
			})
			break
		}
	}
	return out, nil
}

func (p *Provider) fetchMetadata(ctx context.Context, id string) (*metadataResp, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, p.base()+"/metadata/"+url.PathEscape(id), nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", "Librarry/1.0 (librarry)")
	resp, err := p.http.Do(req)
	if err != nil {
		return nil, err
	}
	raw, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != 200 {
		return nil, fmt.Errorf("ia metadata HTTP %d", resp.StatusCode)
	}
	var m metadataResp
	if err := json.Unmarshal(raw, &m); err != nil {
		return nil, err
	}
	return &m, nil
}

func creatorString(v any) string {
	switch t := v.(type) {
	case string:
		return t
	case []any:
		parts := []string{}
		for _, x := range t {
			if s, ok := x.(string); ok {
				parts = append(parts, s)
			}
		}
		return strings.Join(parts, ", ")
	}
	return ""
}

func containsFold(list []string, s string) bool {
	for _, x := range list {
		if strings.EqualFold(x, s) {
			return true
		}
	}
	return false
}

// ---- borrow / license / download ----

func (p *Provider) loanURL(action, id string) string {
	return p.base() + "/services/loans/loan/?action=" + url.QueryEscape(action) +
		"&identifier=" + url.QueryEscape(id)
}

// Borrow borrows the IA scan and fetches its LCPL license.
func (p *Provider) Borrow(ctx context.Context, r lending.BorrowRequest) (*lending.Loan, error) {
	if !p.canBorrow() {
		if err := p.Login(ctx); err != nil {
			return nil, err
		}
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, p.loanURL("borrow_book", r.TitleID), nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", "Librarry/1.0 (librarry)")
	resp, err := p.http.Do(req)
	if err != nil {
		return nil, err
	}
	raw, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	text := strings.ToLower(string(raw))
	if resp.StatusCode == 401 || resp.StatusCode == 403 {
		return nil, lending.ErrLoginFailed
	}
	if strings.Contains(text, "not available to borrow") || strings.Contains(text, "not available") {
		return nil, &lending.BorrowError{Code: "not_available", Message: "not available to borrow at this time"}
	}
	if strings.Contains(text, "loan limit") || strings.Contains(text, "too many") || strings.Contains(text, "limit reached") {
		return nil, &lending.BorrowError{Code: "loan_limit", Message: "lending limit reached"}
	}
	if resp.StatusCode != 200 || strings.Contains(text, "error") && !strings.Contains(text, "success") {
		return nil, fmt.Errorf("ia borrow failed: HTTP %d", resp.StatusCode)
	}

	now := p.env.Clock()
	expires := now.Add(time.Duration(p.loanDays()) * 24 * time.Hour)
	if lic, lerr := p.fetchLicense(ctx, r.TitleID); lerr == nil {
		if t := licenseEnd(lic); t != nil {
			expires = *t
		}
	}
	e := expires
	return &lending.Loan{
		ExternalID: r.TitleID, TitleID: r.TitleID, LibraryKey: "archive.org",
		Format: "lcp_epub", BorrowedAt: now, ExpiresAt: &e,
	}, nil
}

// fetchLicense fetches the LCPL JSON for a borrowed book.
func (p *Provider) fetchLicense(ctx context.Context, id string) ([]byte, error) {
	u := p.loanURL("borrow_book", id) + "&format=lcp_epub&opds=1&redirect=1"
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", "Librarry/1.0 (librarry)")
	resp, err := p.http.Do(req)
	if err != nil {
		return nil, err
	}
	raw, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != 200 {
		return nil, fmt.Errorf("ia license HTTP %d", resp.StatusCode)
	}
	return raw, nil
}

var rightsEndRe = regexp.MustCompile(`"end"\s*:\s*"([^"]+)"`)

// licenseEnd extracts rights.end from an LCPL JSON document.
func licenseEnd(lic []byte) *time.Time {
	var doc struct {
		Rights struct {
			End string `json:"end"`
		} `json:"rights"`
	}
	if err := json.Unmarshal(lic, &doc); err == nil && doc.Rights.End != "" {
		for _, layout := range []string{time.RFC3339, "2006-01-02T15:04:05Z", "2006-01-02T15:04:05"} {
			if t, err := time.Parse(layout, doc.Rights.End); err == nil {
				u := t.UTC()
				return &u
			}
		}
	}
	return nil
}

// Download fetches the LCPL license and the _lcp.epub, then decrypts with the
// account email (lowercased) as the LCP passphrase.
func (p *Provider) Download(ctx context.Context, l *lending.Loan, opts lending.DownloadOptions) (*lending.Artifact, error) {
	id := l.TitleID
	if id == "" {
		id = l.ExternalID
	}
	if id == "" {
		return nil, errors.New("ia: missing title id")
	}
	lic, err := p.fetchLicense(ctx, id)
	if err != nil {
		return nil, err
	}
	if len(lic) == 0 {
		return nil, errors.New("ia: empty license")
	}
	dir := opts.WorkDir
	if dir == "" {
		dir = filepath.Join(os.TempDir(), "librarry-ia-"+id)
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, err
	}
	lcpPath := filepath.Join(dir, id+"_lcp.epub")
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, p.base()+"/download/"+url.PathEscape(id)+"/"+url.PathEscape(id)+"_lcp.epub", nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", "Librarry/1.0 (librarry)")
	resp, err := p.http.Do(req)
	if err != nil {
		return nil, err
	}
	raw, rerr := io.ReadAll(resp.Body)
	resp.Body.Close()
	if rerr != nil {
		return nil, rerr
	}
	if resp.StatusCode != 200 {
		return nil, fmt.Errorf("ia download HTTP %d", resp.StatusCode)
	}
	if err := os.WriteFile(lcpPath, raw, 0o600); err != nil {
		return nil, err
	}
	if p.env.LCP == nil {
		return nil, errors.New("lcp unlocker not configured")
	}
	passphrase := strings.ToLower(strings.TrimSpace(p.email()))
	outPath := filepath.Join(dir, id+".epub")
	if err := p.env.LCP.Unlock(ctx, lcpPath, lic, passphrase, outPath); err != nil {
		return nil, err
	}
	title := l.Title
	if title == "" {
		title = id
	}
	return &lending.Artifact{
		Kind: "epub", File: outPath,
		Filename: title + ".epub", DecryptHint: "ia_email",
	}, nil
}

// Return returns the IA loan.
func (p *Provider) Return(ctx context.Context, l *lending.Loan) error {
	if !p.canBorrow() {
		if err := p.Login(ctx); err != nil {
			return err
		}
	}
	id := l.TitleID
	if id == "" {
		id = l.ExternalID
	}
	form := url.Values{}
	form.Set("action", "return_loan")
	form.Set("identifier", id)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, p.base()+"/services/loans/loan/", strings.NewReader(form.Encode()))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", "Librarry/1.0 (librarry)")
	resp, err := p.http.Do(req)
	if err != nil {
		return err
	}
	raw, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode == 401 || resp.StatusCode == 403 {
		return lending.ErrLoginFailed
	}
	if resp.StatusCode != 200 {
		return fmt.Errorf("ia return HTTP %d", resp.StatusCode)
	}
	s := strings.ToLower(string(raw))
	if strings.Contains(s, `"success":false`) || strings.Contains(s, "error") && !strings.Contains(s, "success\":true") {
		if strings.Contains(s, "no loan") || strings.Contains(s, "not borrowed") || strings.Contains(s, "no active") {
			return nil // already gone
		}
		return fmt.Errorf("ia return failed")
	}
	return nil
}

func (p *Provider) Renew(ctx context.Context, l *lending.Loan, days int) (*lending.Loan, error) {
	return nil, lending.ErrUnsupported
}

func (p *Provider) Sync(ctx context.Context) (*lending.AccountState, error) {
	return &lending.AccountState{}, nil
}

func (p *Provider) Holds(ctx context.Context) ([]lending.Hold, error) {
	return nil, lending.ErrUnsupported
}

func (p *Provider) PlaceHold(ctx context.Context, titleID, format string) (*lending.Hold, error) {
	return nil, lending.ErrUnsupported
}

func (p *Provider) CancelHold(ctx context.Context, h *lending.Hold) error {
	return lending.ErrUnsupported
}

func (p *Provider) Quota(ctx context.Context) (*lending.QuotaInfo, error) {
	return lending.QuotaFor(p.env, p.cred, "ia"), nil
}

var _ = store.Now
