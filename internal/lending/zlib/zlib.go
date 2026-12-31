// Package zlib implements the Z-Library web-account lending provider
// (zlib_account): login, search and /dl downloads against the first reachable
// domain from zlib.domains. The existing phone CDP path (zlib_phone) remains
// the preferred route and is unchanged.
package zlib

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

const kind = "zlib_account"

func init() {
	lending.Register(kind, func(env *lending.Env, cred *lending.Cred) lending.Provider {
		return New(env, cred)
	})
}

// Provider is the Z-Library web account provider.
type Provider struct {
	env    *lending.Env
	cred   *lending.Cred
	http   *http.Client
	mu     sync.Mutex
	base   string
	logged bool
}

// New builds the provider.
func New(env *lending.Env, cred *lending.Cred) *Provider {
	return &Provider{env: env, cred: cred, http: env.Client()}
}

func (p *Provider) Kind() string { return kind }

func (p *Provider) Capabilities() lending.Capabilities {
	return lending.Capabilities{Search: true, Borrow: true, Download: true, Quota: true}
}

func (p *Provider) domains() []string {
	if p.env != nil && p.env.DB != nil {
		raw, err := p.env.DB.GetSetting(context.Background(), "zlib.domains")
		if err == nil && strings.TrimSpace(raw) != "" {
			out := []string{}
			if json.Unmarshal([]byte(raw), &out) == nil && len(out) > 0 {
				return out
			}
		}
	}
	return []string{"z-lib.sk", "z-library.sk"}
}

func (p *Provider) email() string    { return strings.TrimSpace(p.cred.Setting("email")) }
func (p *Provider) password() string { return p.cred.Secret("password") }

func (p *Provider) dailyLimit() int {
	if n := p.cred.SettingInt("daily_limit", 0); n > 0 {
		return n
	}
	return lending.QuotaLimit(p.env, p.cred, "zlib")
}

// pickBase probes zlib.domains "/" for the first reachable host.
func (p *Provider) pickBase(ctx context.Context) (string, error) {
	p.mu.Lock()
	if p.base != "" {
		b := p.base
		p.mu.Unlock()
		return b, nil
	}
	p.mu.Unlock()
	if p.env != nil && p.env.DB != nil {
		if v, err := p.env.DB.GetSetting(context.Background(), "lending.zlib_base"); err == nil {
			v = strings.Trim(strings.TrimSpace(v), `"`)
			if v != "" {
				p.mu.Lock()
				p.base = strings.TrimRight(v, "/")
				p.mu.Unlock()
				return strings.TrimRight(v, "/"), nil
			}
		}
	}
	var lastErr error
	for _, d := range p.domains() {
		base := d
		if !strings.HasPrefix(base, "http://") && !strings.HasPrefix(base, "https://") {
			base = "https://" + base
		}
		base = strings.TrimRight(base, "/")
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, base+"/", nil)
		if err != nil {
			lastErr = err
			continue
		}
		req.Header.Set("User-Agent", "Mozilla/5.0 (Librarry/1.0)")
		resp, err := p.http.Do(req)
		if err != nil {
			lastErr = err
			continue
		}
		io.Copy(io.Discard, resp.Body)
		resp.Body.Close()
		if resp.StatusCode < 500 {
			p.mu.Lock()
			p.base = base
			p.mu.Unlock()
			return base, nil
		}
		lastErr = fmt.Errorf("zlib %s HTTP %d", base, resp.StatusCode)
	}
	if lastErr == nil {
		lastErr = errors.New("no zlib domain reachable")
	}
	return "", lastErr
}

var csrfRe = regexp.MustCompile(`name=["']csrf_token["']\s+value=["']([^"']+)["']`)

// Login logs in to the first working domain.
func (p *Provider) Login(ctx context.Context) error {
	p.mu.Lock()
	if p.logged {
		p.mu.Unlock()
		return nil
	}
	p.mu.Unlock()
	base, err := p.pickBase(ctx)
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, base+"/", nil)
	if err != nil {
		return err
	}
	req.Header.Set("User-Agent", "Mozilla/5.0 (Librarry/1.0)")
	resp, err := p.http.Do(req)
	if err != nil {
		return err
	}
	raw, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	csrf := ""
	if m := csrfRe.FindSubmatch(raw); len(m) == 2 {
		csrf = string(m[1])
	}
	form := url.Values{}
	form.Set("email", p.email())
	form.Set("password", p.password())
	if csrf != "" {
		form.Set("csrf_token", csrf)
	}
	lreq, err := http.NewRequestWithContext(ctx, http.MethodPost, base+"/login", strings.NewReader(form.Encode()))
	if err != nil {
		return err
	}
	lreq.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	lreq.Header.Set("User-Agent", "Mozilla/5.0 (Librarry/1.0)")
	lreq.Header.Set("Referer", base+"/")
	lresp, err := p.http.Do(lreq)
	if err != nil {
		return err
	}
	lraw, _ := io.ReadAll(lresp.Body)
	lresp.Body.Close()
	if lresp.StatusCode == http.StatusUnauthorized || lresp.StatusCode == http.StatusForbidden {
		return lending.ErrLoginFailed
	}
	if lresp.StatusCode >= 300 && lresp.StatusCode < 400 {
		loc := lresp.Header.Get("Location")
		if strings.Contains(strings.ToLower(loc), "login") {
			return lending.ErrLoginFailed
		}
	}
	if lresp.StatusCode != 200 && lresp.StatusCode != 302 {
		return fmt.Errorf("zlib login HTTP %d", lresp.StatusCode)
	}
	s := strings.ToLower(string(lraw))
	if strings.Contains(s, "incorrect") || strings.Contains(s, "wrong") || strings.Contains(s, "invalid") && strings.Contains(s, "email") {
		return lending.ErrLoginFailed
	}
	p.mu.Lock()
	p.logged = true
	p.mu.Unlock()
	return nil
}

// Test logs in and reports quota.
func (p *Provider) Test(ctx context.Context, c *lending.Cred) lending.TestResult {
	quota := lending.QuotaFor(p.env, p.cred, "zlib")
	if quota.Limit == 0 {
		quota.Limit = p.dailyLimit()
	}
	if err := p.Login(ctx); err != nil {
		if errors.Is(err, lending.ErrLoginFailed) {
			return lending.TestResult{OK: false, Status: "login_failed", Message: "wrong email or password", Quota: quota}
		}
		return lending.TestResult{OK: false, Status: "error", Message: lending.Scrub(p.cred, err.Error()), Quota: quota}
	}
	return lending.TestResult{OK: true, Status: "ok", Message: "logged in", Quota: quota}
}

type bookResult struct {
	ID     string
	Title  string
	Author string
	Year   string
	Format string
	Ext    string
}

var (
	bookHrefRe = regexp.MustCompile(`href=["']/book/(\d+)(?:/([^"']+))?["']`)
	titleRe    = regexp.MustCompile(`(?is)<h3[^>]*>(.*?)</h3>`)
	authorRe   = regexp.MustCompile(`(?is)<div class="authors"[^>]*>(.*?)</div>`)
	extRe      = regexp.MustCompile(`(?i)\b(epub|pdf|mobi|azw3)\b`)
	tagRe      = regexp.MustCompile(`<[^>]+>`)
)

func stripTags(s string) string {
	return strings.TrimSpace(tagRe.ReplaceAllString(s, " "))
}

// parseSearch extracts book cards from a Z-Library search HTML page.
func parseSearch(html string) []bookResult {
	out := []bookResult{}
	seen := map[string]bool{}
	locs := bookHrefRe.FindAllStringSubmatchIndex(html, -1)
	for _, loc := range locs {
		id := html[loc[2]:loc[3]]
		if seen[id] {
			continue
		}
		seen[id] = true
		// Look ahead in the card chunk for title/author.
		start := loc[1]
		end := start + 3000
		if end > len(html) {
			end = len(html)
		}
		chunk := html[start:end]
		br := bookResult{ID: id, Format: "epub", Ext: "epub"}
		if m := titleRe.FindStringSubmatch(chunk); len(m) == 2 {
			br.Title = stripTags(m[1])
		}
		if m := authorRe.FindStringSubmatch(chunk); len(m) == 2 {
			br.Author = stripTags(m[1])
		}
		if m := extRe.FindStringSubmatch(chunk); len(m) == 2 {
			br.Ext = strings.ToLower(m[1])
			if br.Ext != "epub" {
				// Only epub is offered by the lending chain.
				continue
			}
		}
		if br.Title == "" {
			continue
		}
		out = append(out, br)
	}
	return out
}

// Search queries /s/<query>.
func (p *Provider) Search(ctx context.Context, q lending.Query) ([]lending.Holding, error) {
	base, err := p.pickBase(ctx)
	if err != nil {
		return nil, err
	}
	query := strings.TrimSpace(q.Title + " " + q.Author)
	if query == "" {
		return nil, nil
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, base+"/s/"+url.PathEscape(query), nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", "Mozilla/5.0 (Librarry/1.0)")
	resp, err := p.http.Do(req)
	if err != nil {
		return nil, err
	}
	raw, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode == 429 {
		return nil, &lending.BorrowError{Code: "quota_exhausted", Message: "Z-Library rate limited"}
	}
	if resp.StatusCode != 200 {
		return nil, fmt.Errorf("zlib search HTTP %d", resp.StatusCode)
	}
	results := parseSearch(string(raw))
	limit := q.Limit
	if limit <= 0 {
		limit = 10
	}
	out := []lending.Holding{}
	want := store.TitleNorm(q.Title)
	for _, r := range results {
		if len(out) >= limit {
			break
		}
		if want != "" && store.TitleNorm(r.Title) != want {
			// Recall fallback handled by the chain gate; keep candidates too.
			if !recallAtLeast(q.Title, r.Title, 0.75) {
				continue
			}
		}
		if q.Author != "" && r.Author != "" {
			surname := authorSurname(q.Author)
			if surname != "" && !strings.Contains(strings.ToLower(r.Author), surname) {
				continue
			}
		}
		rawSubset, _ := json.Marshal(map[string]any{"id": r.ID, "title": r.Title, "author": r.Author, "ext": r.Ext})
		out = append(out, lending.Holding{
			Source: "zlib", LibraryKey: "z-lib", TitleID: r.ID, Title: r.Title, Author: r.Author,
			Year: r.Year, Format: "epub", Formats: []string{"epub"}, Available: true,
			Holdable: false, Raw: string(rawSubset),
		})
	}
	return out, nil
}

func recallAtLeast(want, got string, gate float64) bool {
	wt := strings.Fields(strings.ToLower(store.TitleNorm(want)))
	gt := map[string]bool{}
	for _, t := range strings.Fields(strings.ToLower(store.TitleNorm(got))) {
		gt[t] = true
	}
	if len(wt) == 0 {
		return false
	}
	n := 0
	for _, t := range wt {
		if gt[t] {
			n++
		}
	}
	return float64(n)/float64(len(wt)) >= gate
}

func authorSurname(a string) string {
	f := strings.Fields(a)
	if len(f) == 0 {
		return ""
	}
	return strings.ToLower(f[len(f)-1])
}

var dlIDRe = regexp.MustCompile(`/dl/(\d+)`)

func bookIDFromTitleID(titleID string) string {
	if m := dlIDRe.FindStringSubmatch(titleID); len(m) == 2 {
		return m[1]
	}
	// titleID may be "bookid/slug"
	if i := strings.Index(titleID, "/"); i > 0 {
		return titleID[:i]
	}
	return titleID
}

// Borrow reserves quota and returns a pseudo-loan (Z-Library is a download
// source, not a loan).
func (p *Provider) Borrow(ctx context.Context, r lending.BorrowRequest) (*lending.Loan, error) {
	if lending.QuotaExhausted(p.env, p.cred, "zlib") {
		return nil, &lending.BorrowError{Code: "quota_exhausted", Message: "daily zlib limit reached"}
	}
	day := p.env.Today()
	if p.env.DB != nil && p.cred != nil {
		if used, lim := p.env.DB.QuotaForDay(ctx, p.cred.ID, "zlib", day); lim > 0 && used >= lim {
			return nil, &lending.BorrowError{Code: "quota_exhausted", Message: "daily zlib limit reached"}
		}
	}
	id := bookIDFromTitleID(r.TitleID)
	return &lending.Loan{
		ExternalID: id, TitleID: id, LibraryKey: "z-lib", Format: "epub",
		BorrowedAt: p.env.Clock(), ExpiresAt: nil,
	}, nil
}

// Download fetches /dl/<id> and increments quota usage on success.
func (p *Provider) Download(ctx context.Context, l *lending.Loan, opts lending.DownloadOptions) (*lending.Artifact, error) {
	if err := p.Login(ctx); err != nil {
		return nil, err
	}
	base, err := p.pickBase(ctx)
	if err != nil {
		return nil, err
	}
	id := firstNonEmpty(l.TitleID, l.ExternalID)
	id = bookIDFromTitleID(id)
	if id == "" {
		return nil, errors.New("zlib: missing book id")
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, base+"/dl/"+url.PathEscape(id), nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", "Mozilla/5.0 (Librarry/1.0)")
	req.Header.Set("Referer", base+"/")
	resp, err := p.http.Do(req)
	if err != nil {
		return nil, err
	}
	raw, rerr := io.ReadAll(resp.Body)
	resp.Body.Close()
	if rerr != nil {
		return nil, rerr
	}
	if resp.StatusCode == 429 {
		return nil, &lending.BorrowError{Code: "quota_exhausted", Message: "Z-Library daily download limit reached"}
	}
	if resp.StatusCode != 200 {
		return nil, fmt.Errorf("zlib download HTTP %d", resp.StatusCode)
	}
	ct := strings.ToLower(resp.Header.Get("Content-Type"))
	if strings.Contains(ct, "text/html") {
		low := strings.ToLower(string(raw))
		if strings.Contains(low, "limit") || strings.Contains(low, "quota") {
			return nil, &lending.BorrowError{Code: "quota_exhausted", Message: "Z-Library daily download limit reached"}
		}
		return nil, errors.New("zlib download returned HTML instead of a file")
	}
	dir := opts.WorkDir
	if dir == "" {
		dir = filepath.Join(os.TempDir(), "librarry-zlib-"+id)
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, err
	}
	ext := "epub"
	if cd := resp.Header.Get("Content-Disposition"); strings.Contains(strings.ToLower(cd), ".pdf") {
		ext = "pdf"
	}
	name := firstNonEmpty(l.Title, id)
	path := filepath.Join(dir, name+"."+ext)
	if err := os.WriteFile(path, raw, 0o600); err != nil {
		return nil, err
	}
	limit := int64(p.dailyLimit())
	if p.env != nil && p.env.DB != nil && p.cred != nil {
		_, _ = p.env.DB.AddQuotaUsage(ctx, p.cred.ID, "zlib", p.env.Today(), 1, limit)
	}
	return &lending.Artifact{Kind: ext, File: path, Filename: name + "." + ext}, nil
}

// Return is a no-op for Z-Library downloads.
func (p *Provider) Return(ctx context.Context, l *lending.Loan) error { return nil }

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
	q := lending.QuotaFor(p.env, p.cred, "zlib")
	if q.Limit == 0 {
		q.Limit = p.dailyLimit()
	}
	return q, nil
}

func firstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if v != "" {
			return v
		}
	}
	return ""
}

var _ = time.Now
