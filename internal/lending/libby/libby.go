// Package libby implements the Libby / OverDrive lending provider using the
// Thunder catalog API (public) plus the sentry.libbyapp.com chip identity API,
// with an injectable headless-browser fallback for card link and ACSM fulfil.
package libby

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/Cameron356/librarry/internal/config"
	"github.com/Cameron356/librarry/internal/lending"
	"github.com/Cameron356/librarry/internal/store"
)

const kind = "libby_card"

func init() {
	lending.Register(kind, func(env *lending.Env, cred *lending.Cred) lending.Provider {
		return New(env, cred)
	})
}

type libMeta struct {
	Key           string `json:"key"`
	Name          string `json:"name"`
	WebsiteID     int64  `json:"website_id"`
	FulfillmentID string `json:"fulfillment_id"`
	IsConsortium  bool   `json:"is_consortium"`
}

type mediaItem struct {
	ID           string `json:"id"`
	Title        string `json:"title"`
	Subtitle     string `json:"subtitle"`
	Series       string `json:"series"`
	SeriesNumber string `json:"seriesNumber"`
	IsAvailable  bool   `json:"isAvailable"`
	IsHoldable   bool   `json:"isHoldable"`
	IsOwned      bool   `json:"isOwned"`
	WaitDays     int    `json:"estimatedWaitDays"`
	HoldsCount   int    `json:"holdsCount"`
	PublishDate  string `json:"publishDate"`
	ReserveID    string `json:"reserveId"`
	Isbn         string `json:"isbn"`
	Creators     []struct {
		Name string `json:"name"`
		Role string `json:"role"`
	} `json:"creators"`
	Formats []struct {
		ID   string `json:"id"`
		Name string `json:"name"`
	} `json:"formats"`
	Type struct {
		ID   string `json:"id"`
		Name string `json:"name"`
	} `json:"type"`
}

type authForm struct {
	Type        string `json:"type"`
	ILSName     string `json:"ilsName"`
	DisplayName string `json:"displayName"`
	Local       struct {
		Username struct {
			Enabled bool `json:"enabled"`
		} `json:"username"`
		Password struct {
			Enabled bool `json:"enabled"`
		} `json:"password"`
	} `json:"local"`
	AlwaysRequireCaptcha bool `json:"alwaysRequireCaptcha"`
}

type syncCard struct {
	ID         string `json:"id"`
	Name       string `json:"name"`
	WebsiteID  int64  `json:"websiteId"`
	WebsiteID2 int64  `json:"website_id"`
}

type syncLoan struct {
	ID       string `json:"id"`
	CardID   string `json:"cardId"`
	Title    string `json:"title"`
	Author   string `json:"author"`
	Expires  string `json:"expires"`
	IsLocked bool   `json:"isLockedIn"`
	Type     struct {
		ID string `json:"id"`
	} `json:"type"`
	Formats []struct {
		ID string `json:"id"`
	} `json:"formats"`
	Book struct {
		Title  string `json:"title"`
		Author string `json:"author"`
	} `json:"book"`
}

type syncHold struct {
	ID        string `json:"id"`
	CardID    string `json:"cardId"`
	TitleID   string `json:"titleId"`
	Title     string `json:"title"`
	Author    string `json:"author"`
	Format    string `json:"format"`
	Available bool   `json:"available"`
	Ready     bool   `json:"ready"`
	WaitDays  int    `json:"estimatedWaitDays"`
	Expires   string `json:"expires"`
	Type      struct {
		ID string `json:"id"`
	} `json:"type"`
}

type syncResponse struct {
	Result string     `json:"result"`
	Cards  []syncCard `json:"cards"`
	Loans  []syncLoan `json:"loans"`
	Holds  []syncHold `json:"holds"`
}

// Provider is the Libby lending provider bound to one card credential.
type Provider struct {
	env  *lending.Env
	cred *lending.Cred
	http *http.Client

	mu       sync.Mutex
	identity string
	chip     string
	cardID   string
	lib      *libMeta
	linked   bool
}

// New builds the provider.
func New(env *lending.Env, cred *lending.Cred) *Provider {
	p := &Provider{env: env, cred: cred, http: env.Client()}
	if cred.Session != nil {
		p.identity = cred.Session.Identity
		p.chip = cred.Session.Chip
		p.cardID = cred.Session.CardID
		if cred.Session.WebsiteID > 0 {
			p.lib = &libMeta{Key: cred.Setting("library_key"), WebsiteID: cred.Session.WebsiteID}
		}
	}
	return p
}

func (p *Provider) Kind() string { return kind }

func (p *Provider) Capabilities() lending.Capabilities {
	return lending.Capabilities{Search: true, Borrow: true, Download: true, Return: true, Renew: true, Holds: true, Quota: true}
}

func (p *Provider) setting(key, def string) string {
	if p.env != nil && p.env.DB != nil {
		if raw, err := p.env.DB.GetSetting(context.Background(), key); err == nil {
			raw = strings.TrimSpace(raw)
			if raw != "" {
				var s string
				if json.Unmarshal([]byte(raw), &s) == nil && s != "" {
					return s
				}
				if !strings.HasPrefix(raw, `"`) {
					return raw
				}
			}
		}
	}
	return def
}

func (p *Provider) thunder() string {
	return strings.TrimRight(p.setting("libby.thunder_base", "https://thunder.api.overdrive.com"), "/")
}

func (p *Provider) sentry() string {
	return strings.TrimRight(p.setting("libby.sentry_base", "https://sentry.libbyapp.com"), "/")
}

func (p *Provider) libraryKey() string {
	return strings.ToLower(strings.TrimSpace(p.cred.Setting("library_key")))
}

func (p *Provider) aliases() map[string]string {
	out := map[string]string{"pinellas": "pplc", "clearwater": "pplc"}
	if p.env != nil && p.env.DB != nil {
		if raw, err := p.env.DB.GetSetting(context.Background(), "libby.library_aliases"); err == nil && raw != "" {
			m := map[string]string{}
			if json.Unmarshal([]byte(raw), &m) == nil {
				for k, v := range m {
					out[strings.ToLower(k)] = strings.ToLower(v)
				}
			}
		}
	}
	return out
}

// ResolveLibrary looks up the library key via Thunder (with aliases on 404).
func (p *Provider) ResolveLibrary(ctx context.Context) (*libMeta, error) {
	p.mu.Lock()
	if p.lib != nil && p.lib.Name != "" {
		m := p.lib
		p.mu.Unlock()
		return m, nil
	}
	p.mu.Unlock()
	key := p.libraryKey()
	if key == "" {
		return nil, errors.New("unknown library key")
	}
	meta, status, err := p.fetchLibrary(ctx, key)
	if err != nil && status == http.StatusNotFound {
		if alias, ok := p.aliases()[key]; ok && alias != key {
			meta, status, err = p.fetchLibrary(ctx, alias)
		}
	}
	if err != nil {
		if status == http.StatusNotFound {
			return nil, errors.New("unknown library key")
		}
		return nil, err
	}
	p.mu.Lock()
	p.lib = meta
	p.mu.Unlock()
	return meta, nil
}

func (p *Provider) fetchLibrary(ctx context.Context, key string) (*libMeta, int, error) {
	u := p.thunder() + "/v2/libraries/" + url.PathEscape(key)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return nil, 0, err
	}
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", "Librarry/1.0 (librarry)")
	resp, err := p.http.Do(req)
	if err != nil {
		return nil, 0, err
	}
	raw, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != 200 {
		return nil, resp.StatusCode, fmt.Errorf("thunder library HTTP %d", resp.StatusCode)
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
		return nil, resp.StatusCode, err
	}
	keyOut := body.ID
	if body.PreferredKey != "" {
		keyOut = body.PreferredKey
	}
	return &libMeta{Key: keyOut, Name: body.Name, WebsiteID: body.WebsiteID,
		FulfillmentID: body.FulfillmentID, IsConsortium: body.IsConsortium}, resp.StatusCode, nil
}

// ---- chip identity ----

func (p *Provider) doSentry(ctx context.Context, method, path string, body any, bearer string) (int, []byte, error) {
	var rdr io.Reader
	if body != nil {
		raw, _ := json.Marshal(body)
		rdr = bytes.NewReader(raw)
	}
	req, err := http.NewRequestWithContext(ctx, method, p.sentry()+path, rdr)
	if err != nil {
		return 0, nil, err
	}
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", "Librarry/1.0 (librarry)")
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if bearer != "" {
		req.Header.Set("Authorization", "Bearer "+bearer)
	}
	resp, err := p.http.Do(req)
	if err != nil {
		return 0, nil, err
	}
	raw, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	return resp.StatusCode, raw, nil
}

func (p *Provider) ensureIdentity(ctx context.Context) error {
	p.mu.Lock()
	if p.identity != "" {
		p.mu.Unlock()
		return nil
	}
	p.mu.Unlock()
	status, raw, err := p.doSentry(ctx, http.MethodPost, "/chip?client=dewey", nil, "")
	if err != nil {
		return err
	}
	if status != 200 {
		return fmt.Errorf("libby chip HTTP %d", status)
	}
	var body struct {
		Chip     string `json:"chip"`
		Identity string `json:"identity"`
	}
	if err := json.Unmarshal(raw, &body); err != nil || body.Identity == "" {
		return errors.New("libby chip: empty identity")
	}
	p.mu.Lock()
	p.identity, p.chip = body.Identity, body.Chip
	p.mu.Unlock()
	return nil
}

func (p *Provider) syncSnapshot(ctx context.Context) (*syncResponse, error) {
	if err := p.ensureIdentity(ctx); err != nil {
		return nil, err
	}
	p.mu.Lock()
	identity := p.identity
	p.mu.Unlock()
	status, raw, err := p.doSentry(ctx, http.MethodGet, "/chip/sync", nil, identity)
	if err != nil {
		return nil, err
	}
	if status == 401 || status == 403 {
		return nil, lending.ErrLoginFailed
	}
	if status != 200 {
		return nil, fmt.Errorf("libby chip/sync HTTP %d", status)
	}
	var out syncResponse
	if err := json.Unmarshal(raw, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

func (p *Provider) saveSession(ctx context.Context) {
	if p.env == nil || p.env.DB == nil || p.cred == nil {
		return
	}
	p.mu.Lock()
	s := &lending.Session{Source: kind, Chip: p.chip, Identity: p.identity, CardID: p.cardID, ILS: p.cred.Setting("ils")}
	if p.lib != nil {
		s.WebsiteID = p.lib.WebsiteID
	}
	p.mu.Unlock()
	if p.cred.Session != nil && p.cred.Session.ILS != "" {
		s.ILS = p.cred.Session.ILS
	}
	row := &store.LendingSession{
		CredentialID: p.cred.ID, Source: kind, Identity: s.Identity, Chip: s.Chip,
		CardID: s.CardID, ILS: s.ILS, Extra: "{}",
	}
	if s.WebsiteID > 0 {
		wid := s.WebsiteID
		row.WebsiteID = &wid
	}
	_ = p.env.DB.PutSession(ctx, row, p.env.Box)
	p.cred.Session = s
}

func (p *Provider) pickForm(forms []authForm, meta *libMeta) *authForm {
	var locals []authForm
	for _, f := range forms {
		if strings.EqualFold(f.Type, "Local") && f.Local.Username.Enabled && f.Local.Password.Enabled {
			locals = append(locals, f)
		}
	}
	cands := locals
	if len(cands) == 0 {
		for _, f := range forms {
			if strings.EqualFold(f.Type, "External") || f.ILSName != "" {
				cands = append(cands, f)
			}
		}
	}
	if len(cands) == 0 {
		return nil
	}
	pick := func(match func(authForm) bool) *authForm {
		for i := range cands {
			if match(cands[i]) {
				f := cands[i]
				return &f
			}
		}
		return nil
	}
	if ils := strings.ToLower(strings.TrimSpace(p.cred.Setting("ils"))); ils != "" {
		if f := pick(func(a authForm) bool { return strings.ToLower(a.ILSName) == ils }); f != nil {
			return f
		}
	}
	if f := pick(func(a authForm) bool { return strings.ToLower(a.ILSName) == strings.ToLower(p.libraryKey()) }); f != nil {
		return f
	}
	if meta != nil {
		if f := pick(func(a authForm) bool { return strings.ToLower(a.ILSName) == strings.ToLower(meta.FulfillmentID) }); f != nil {
			return f
		}
		if f := pick(func(a authForm) bool { return strings.ToLower(a.ILSName) == strings.ToLower(meta.Key) }); f != nil {
			return f
		}
	}
	if len(locals) == 1 {
		f := locals[0]
		return &f
	}
	f := cands[0]
	return &f
}

// linkResult carries the link-flow outcome for Test.
type linkResult struct {
	Library  *libMeta
	ILS      string
	External bool
	Browser  bool
	Snapshot *syncResponse
}

func (p *Provider) link(ctx context.Context) (*linkResult, error) {
	meta, err := p.ResolveLibrary(ctx)
	if err != nil {
		return nil, err
	}
	if err := p.ensureIdentity(ctx); err != nil {
		return nil, err
	}
	// Reuse stored session if chip/sync still lists its card.
	if p.cardID != "" {
		if snap, serr := p.syncSnapshot(ctx); serr == nil {
			for _, c := range snap.Cards {
				if c.ID == p.cardID {
					p.linked = true
					return &linkResult{Library: meta, ILS: p.cred.Setting("ils"), Snapshot: snap}, nil
				}
			}
		}
	}
	wid := meta.WebsiteID
	if wid == 0 && p.cred.SettingInt("website_id", 0) > 0 {
		wid = int64(p.cred.SettingInt("website_id", 0))
	}
	status, raw, err := p.doSentry(ctx, http.MethodGet, fmt.Sprintf("/auth/forms/%d", wid), nil, "")
	if err != nil {
		return nil, err
	}
	if status != 200 {
		return nil, fmt.Errorf("libby auth/forms HTTP %d", status)
	}
	var formsResp struct {
		Forms   []authForm `json:"forms"`
		Captcha struct {
			Key     string `json:"key"`
			Enabled bool   `json:"enabled"`
		} `json:"captcha"`
	}
	if err := json.Unmarshal(raw, &formsResp); err != nil {
		return nil, err
	}
	form := p.pickForm(formsResp.Forms, meta)
	if form == nil {
		return nil, lending.ErrLoginFailed
	}
	ils := form.ILSName
	external := strings.EqualFold(form.Type, "External")
	username := p.cred.Secret("username")
	pin := p.cred.Secret("pin")
	p.mu.Lock()
	identity := p.identity
	p.mu.Unlock()

	linkBody := map[string]any{"ils": ils, "username": username, "password": pin}
	lstatus, lraw, lerr := p.doSentry(ctx, http.MethodPost, fmt.Sprintf("/auth/link/%d", wid), linkBody, identity)
	if lerr != nil {
		return nil, lerr
	}
	if lstatus == 200 {
		// Find the linked card id from chip/sync (prefer matching websiteId).
		snap, serr := p.syncSnapshot(ctx)
		if serr != nil {
			return nil, serr
		}
		cardID := ""
		for _, c := range snap.Cards {
			if c.WebsiteID == wid || c.WebsiteID2 == wid {
				cardID = c.ID
				break
			}
		}
		if cardID == "" && len(snap.Cards) > 0 {
			cardID = snap.Cards[0].ID
		}
		if cardID == "" {
			var lb struct {
				CardID string `json:"cardId"`
			}
			if json.Unmarshal(lraw, &lb) == nil && lb.CardID != "" {
				cardID = lb.CardID
			}
		}
		if cardID == "" {
			return nil, errors.New("libby link succeeded but no card was found")
		}
		p.mu.Lock()
		p.cardID = cardID
		p.linked = true
		p.mu.Unlock()
		p.saveSession(ctx)
		return &linkResult{Library: meta, ILS: ils, External: external, Snapshot: snap}, nil
	}
	// 401/403 or External/captcha: browser fallback when available.
	if lstatus == 401 || lstatus == 403 || external || formsResp.Captcha.Enabled {
		if res, berr := p.browserAcquire(ctx, meta); berr == nil {
			return res, nil
		}
		if lstatus == 401 || lstatus == 403 {
			return nil, lending.ErrLoginFailed
		}
		return &linkResult{Library: meta, ILS: ils, External: external, Browser: true}, lending.ErrLoginFailed
	}
	return nil, fmt.Errorf("libby auth/link HTTP %d", lstatus)
}

// browserProfileDir returns <profile base>/libby-<credID> (0700 created by the
// driver on launch).
func (p *Provider) browserProfileDir() string {
	profile := ""
	if p.env != nil && p.env.DB != nil {
		profile = p.env.DB.SettingString(context.Background(), "lending.browser_profile_dir", "")
	}
	if profile == "" && p.env != nil && p.env.Cfg != nil {
		profile = p.env.Cfg.Home
	}
	if profile == "" {
		profile = os.TempDir()
	}
	return filepath.Join(profile, fmt.Sprintf("libby-%d", p.cred.ID))
}

func (p *Provider) browserAcquire(ctx context.Context, meta *libMeta) (*linkResult, error) {
	if p.env == nil || p.env.Browser == nil {
		return nil, errors.New("browser fallback unavailable")
	}
	profile := p.browserProfileDir()
	key := p.libraryKey()
	if meta != nil && meta.Key != "" {
		key = meta.Key
	}
	sess, err := p.env.Browser.AcquireLibby(ctx, key, p.cred, profile)
	if err != nil {
		return nil, err
	}
	if sess == nil {
		return nil, errors.New("browser returned no session")
	}
	p.mu.Lock()
	if sess.Identity != "" {
		p.identity = sess.Identity
	}
	if sess.Chip != "" {
		p.chip = sess.Chip
	}
	if sess.CardID != "" {
		p.cardID = sess.CardID
	}
	if sess.WebsiteID > 0 && p.lib != nil {
		p.lib.WebsiteID = sess.WebsiteID
	}
	p.linked = true
	p.mu.Unlock()
	p.saveSession(ctx)
	snap, _ := p.syncSnapshot(ctx)
	if p.cardIDNow() == "" && snap != nil && len(snap.Cards) > 0 {
		pick := ""
		for _, c := range snap.Cards {
			if sess.WebsiteID > 0 && (c.WebsiteID == sess.WebsiteID || c.WebsiteID2 == sess.WebsiteID) {
				pick = c.ID
				break
			}
		}
		if pick == "" {
			pick = snap.Cards[0].ID
		}
		if pick != "" {
			p.mu.Lock()
			if p.cardID == "" {
				p.cardID = pick
			}
			p.mu.Unlock()
			p.saveSession(ctx)
		}
	}
	return &linkResult{Library: meta, ILS: p.cred.Setting("ils"), Browser: true, Snapshot: snap}, nil
}

func (p *Provider) ensureLinked(ctx context.Context) error {
	p.mu.Lock()
	if p.linked {
		p.mu.Unlock()
		return nil
	}
	p.mu.Unlock()
	if _, err := p.link(ctx); err != nil {
		if errors.Is(err, lending.ErrLoginFailed) {
			return err
		}
		// A missing card is a login failure for provider operations.
		return fmt.Errorf("libby session unavailable: %w", err)
	}
	return nil
}

// ---- Test ----

// Test runs the libby_card credential test flow (§1.5).
func (p *Provider) Test(ctx context.Context, c *lending.Cred) lending.TestResult {
	quota := lending.QuotaFor(p.env, p.cred, "libby")
	meta, err := p.ResolveLibrary(ctx)
	if err != nil {
		msg := lending.Scrub(p.cred, err.Error())
		status := "error"
		if strings.Contains(msg, "unknown library key") {
			status = "error"
		}
		return lending.TestResult{OK: false, Status: status, Message: msg, Quota: quota}
	}
	res, lerr := p.link(ctx)
	if lerr != nil {
		if errors.Is(lerr, lending.ErrLoginFailed) {
			return lending.TestResult{OK: false, Status: "login_failed",
				Message: "library rejected the card or PIN",
				Details: map[string]any{"library": libDict(meta), "user_action_required": true}, Quota: quota}
		}
		return lending.TestResult{OK: false, Status: "error", Message: lending.Scrub(p.cred, lerr.Error()),
			Details: map[string]any{"library": libDict(meta)}, Quota: quota}
	}
	snap := res.Snapshot
	if snap == nil {
		snap, _ = p.syncSnapshot(ctx)
	}
	p.persistLibraryMeta(meta, res.ILS)
	cards, loans, holds := 0, 0, 0
	if snap != nil {
		cards, loans, holds = len(snap.Cards), len(snap.Loans), len(snap.Holds)
	}
	renewable := 0
	if snap != nil {
		for _, l := range snap.Loans {
			if !l.IsLocked {
				renewable++
			}
		}
	}
	message := fmt.Sprintf("linked %s — card %s", meta.Name, lending.MaskSecret(p.cred.Secret("username")))
	return lending.TestResult{
		OK: true, Status: "ok", Message: message, Quota: quota,
		Details: map[string]any{
			"library": libDict(meta), "ils": res.ILS, "cards": cards, "loans": loans,
			"holds": holds, "renewable": renewable,
			"website_id": meta.WebsiteID,
		},
	}
}

func libDict(m *libMeta) map[string]any {
	if m == nil {
		return map[string]any{}
	}
	return map[string]any{"key": m.Key, "name": m.Name, "website_id": m.WebsiteID, "fulfillment_id": m.FulfillmentID}
}

// persistLibraryMeta auto-fills settings.website_id / ils after a successful
// library resolution when they are empty. It merges into the fresh DB row so a
// stale in-memory copy never clobbers other settings.
func (p *Provider) persistLibraryMeta(meta *libMeta, ils string) {
	if p.env == nil || p.env.DB == nil || p.cred == nil || meta == nil || meta.WebsiteID <= 0 {
		return
	}
	row, err := p.env.DB.GetCredential(context.Background(), p.cred.ID)
	if err != nil || row == nil {
		return
	}
	settings := map[string]any{}
	if row.Settings != "" {
		_ = json.Unmarshal([]byte(row.Settings), &settings)
	}
	changed := false
	if v, ok := settingIntAny(settings["website_id"]); !ok || v == 0 {
		settings["website_id"] = meta.WebsiteID
		changed = true
	}
	if s, _ := settings["ils"].(string); strings.TrimSpace(s) == "" && ils != "" {
		settings["ils"] = ils
		changed = true
	}
	if !changed {
		return
	}
	raw, _ := json.Marshal(settings)
	row.Settings = string(raw)
	if err := p.env.DB.UpdateCredential(context.Background(), row); err != nil {
		return
	}
	p.cred.Settings = settings
	p.cred.Credential = row
}

func settingIntAny(v any) (int, bool) {
	switch t := v.(type) {
	case float64:
		return int(t), true
	case int:
		return t, true
	case int64:
		return int(t), true
	case json.Number:
		n, err := t.Int64()
		if err != nil {
			return 0, false
		}
		return int(n), true
	}
	return 0, false
}

// ---- search ----

// Search queries the public Thunder catalog.
func (p *Provider) Search(ctx context.Context, q lending.Query) ([]lending.Holding, error) {
	key := p.libraryKey()
	if key == "" {
		return nil, errors.New("unknown library key")
	}
	limit := q.Limit
	if limit <= 0 {
		limit = 10
	}
	if limit > 40 {
		limit = 40
	}
	query := strings.TrimSpace(q.Title + " " + q.Author)
	if query == "" && q.ISBN != "" {
		query = q.ISBN
	}
	if query == "" {
		return nil, nil
	}
	pages := 1
	if limit > 20 {
		pages = 2
	}
	out := []lending.Holding{}
	seen := map[string]bool{}
	for page := 1; page <= pages; page++ {
		perPage := limit
		if page == 2 {
			perPage = limit - 20
			if perPage <= 0 {
				break
			}
		}
		u := fmt.Sprintf("%s/v2/libraries/%s/media?query=%s&mediaType=ebook&limit=%d&page=%d",
			p.thunder(), url.PathEscape(key), url.QueryEscape(query), perPage, page)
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
		if resp.StatusCode == 404 {
			// Try the configured alias before failing.
			if alias, ok := p.aliases()[key]; ok && alias != key {
				key = alias
				page--
				continue
			}
			return nil, errors.New("unknown library key")
		}
		if resp.StatusCode != 200 {
			return nil, fmt.Errorf("thunder media HTTP %d", resp.StatusCode)
		}
		var body struct {
			TotalItems int         `json:"totalItems"`
			Items      []mediaItem `json:"items"`
		}
		if err := json.Unmarshal(raw, &body); err != nil {
			return nil, err
		}
		for _, it := range body.Items {
			if len(out) >= limit {
				break
			}
			if seen[it.ID] {
				continue
			}
			seen[it.ID] = true
			h := mapHolding(it, key)
			if h == nil {
				continue
			}
			out = append(out, *h)
		}
	}
	return out, nil
}

func mapHolding(it mediaItem, key string) *lending.Holding {
	formats := []string{}
	hasOpen, hasAdobe, hasKindleOnly := false, false, false
	for _, f := range it.Formats {
		formats = append(formats, f.ID)
		switch f.ID {
		case "ebook-epub-open":
			hasOpen = true
		case "ebook-epub-adobe":
			hasAdobe = true
		case "ebook-kindle", "ebook-overdrive", "ebook-kobo":
			hasKindleOnly = true
		}
	}
	preferred := ""
	switch {
	case hasOpen:
		preferred = "ebook-epub-open"
	case hasAdobe:
		preferred = "ebook-epub-adobe"
	case hasKindleOnly:
		// No downloadable file format.
		return nil
	default:
		return nil
	}
	author := ""
	for _, c := range it.Creators {
		if strings.EqualFold(c.Role, "Author") {
			author = c.Name
			break
		}
	}
	if author == "" && len(it.Creators) > 0 {
		author = it.Creators[0].Name
	}
	rawSubset, _ := json.Marshal(map[string]any{
		"id": it.ID, "title": it.Title, "subtitle": it.Subtitle, "series": it.Series,
		"seriesNumber": it.SeriesNumber, "isAvailable": it.IsAvailable, "isHoldable": it.IsHoldable,
		"isOwned": it.IsOwned, "holdsCount": it.HoldsCount, "estimatedWaitDays": it.WaitDays,
		"reserveId": it.ReserveID, "formats": formats, "type": it.Type.Name,
	})
	return &lending.Holding{
		Source: "libby", LibraryKey: key, TitleID: it.ID, Title: it.Title, Author: author,
		Series: it.Series, SeriesIndex: it.SeriesNumber, Year: yearOf(it.PublishDate),
		ISBN: it.Isbn, Format: preferred, Formats: formats,
		Available: it.IsAvailable, Holdable: it.IsHoldable, Owned: it.IsOwned,
		WaitDays: it.WaitDays, Holds: it.HoldsCount, Raw: string(rawSubset),
	}
}

func yearOf(date string) string {
	if len(date) >= 4 {
		return date[:4]
	}
	return date
}

// ---- borrow / renew / return ----

func parseLibbyTime(s string) *time.Time {
	s = strings.TrimSpace(s)
	if s == "" {
		return nil
	}
	for _, layout := range []string{time.RFC3339, time.RFC3339Nano, "2006-01-02T15:04:05.000Z", "2006-01-02"} {
		if t, err := time.Parse(layout, s); err == nil {
			u := t.UTC()
			return &u
		}
	}
	return nil
}

func (p *Provider) cardIDNow() string {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.cardID
}

// Borrow places a loan on the card.
func (p *Provider) Borrow(ctx context.Context, r lending.BorrowRequest) (*lending.Loan, error) {
	if err := p.ensureLinked(ctx); err != nil {
		return nil, err
	}
	cardID := p.cardIDNow()
	format := r.Format
	if format == "" {
		format = "ebook-epub-adobe"
	}
	days := r.Days
	if days <= 0 {
		days = p.cred.SettingInt("loan_days", 21)
	}
	body := map[string]any{"period": days, "units": "days", "lucky_day": nil, "title_format": format}
	p.mu.Lock()
	identity := p.identity
	p.mu.Unlock()
	status, raw, err := p.doSentry(ctx, http.MethodPost,
		fmt.Sprintf("/card/%s/loan/%s", url.PathEscape(cardID), url.PathEscape(r.TitleID)), body, identity)
	if err != nil {
		return nil, err
	}
	if status == 401 || status == 403 {
		return nil, lending.ErrLoginFailed
	}
	if status != 200 && status != 201 {
		code := "borrow_failed"
		msg := strings.ToLower(string(raw))
		switch {
		case strings.Contains(msg, "not_available") || strings.Contains(msg, "not available"):
			code = "not_available"
		case strings.Contains(msg, "loan_limit") || strings.Contains(msg, "limit"):
			code = "loan_limit"
		case strings.Contains(msg, "already"):
			code = "already_borrowed"
		}
		msgOut := ""
		var eb struct {
			Result  string `json:"result"`
			Message string `json:"message"`
		}
		if json.Unmarshal(raw, &eb) == nil {
			if eb.Message != "" {
				msgOut = eb.Message
			} else if eb.Result != "" {
				msgOut = eb.Result
			}
		}
		if msgOut == "" {
			msgOut = fmt.Sprintf("HTTP %d", status)
		}
		return nil, &lending.BorrowError{Code: code, Message: msgOut}
	}
	var resp struct {
		ID      string `json:"id"`
		CardID  string `json:"cardId"`
		Expires string `json:"expires"`
		Formats []struct {
			ID string `json:"id"`
		} `json:"formats"`
		Type struct {
			ID string `json:"id"`
		} `json:"type"`
		TitleID string `json:"titleId"`
	}
	_ = json.Unmarshal(raw, &resp)
	id := resp.ID
	if id == "" {
		id = resp.TitleID
	}
	if id == "" {
		id = r.TitleID
	}
	if resp.CardID != "" {
		cardID = resp.CardID
	}
	now := p.env.Clock()
	loan := &lending.Loan{
		ExternalID: id, TitleID: r.TitleID, CardID: cardID,
		LibraryKey: p.libraryKey(), Format: format, BorrowedAt: now,
	}
	if exp := parseLibbyTime(resp.Expires); exp != nil {
		loan.ExpiresAt = exp
	} else {
		e := now.Add(time.Duration(days) * 24 * time.Hour)
		loan.ExpiresAt = &e
	}
	loan.Raw = string(raw)
	return loan, nil
}

// Renew extends a loan (PUT same URL/body).
func (p *Provider) Renew(ctx context.Context, l *lending.Loan, days int) (*lending.Loan, error) {
	if err := p.ensureLinked(ctx); err != nil {
		return nil, err
	}
	cardID := firstNonEmpty(l.CardID, p.cardIDNow())
	titleID := firstNonEmpty(l.TitleID, l.ExternalID)
	if days <= 0 {
		days = p.cred.SettingInt("loan_days", 21)
	}
	format := l.Format
	if format == "" {
		format = "ebook-epub-adobe"
	}
	body := map[string]any{"period": days, "units": "days", "lucky_day": nil, "title_format": format}
	p.mu.Lock()
	identity := p.identity
	p.mu.Unlock()
	status, raw, err := p.doSentry(ctx, http.MethodPut,
		fmt.Sprintf("/card/%s/loan/%s", url.PathEscape(cardID), url.PathEscape(titleID)), body, identity)
	if err != nil {
		return nil, err
	}
	if status == 401 || status == 403 {
		return nil, lending.ErrLoginFailed
	}
	if status == 409 || status == 422 || status == 400 {
		return nil, &lending.BorrowError{Code: "not_renewable", Message: "library refused renewal"}
	}
	if status != 200 {
		msg := strings.ToLower(string(raw))
		if strings.Contains(msg, "not_renewable") || strings.Contains(msg, "cannot renew") || strings.Contains(msg, "hold") {
			return nil, &lending.BorrowError{Code: "not_renewable", Message: "library refused renewal"}
		}
		return nil, fmt.Errorf("libby renew HTTP %d", status)
	}
	out := *l
	var resp struct {
		Expires string `json:"expires"`
	}
	if json.Unmarshal(raw, &resp) == nil && resp.Expires != "" {
		out.ExpiresAt = parseLibbyTime(resp.Expires)
	}
	if out.ExpiresAt == nil {
		e := p.env.Clock().Add(time.Duration(days) * 24 * time.Hour)
		out.ExpiresAt = &e
	}
	return &out, nil
}

// Return returns a loan.
func (p *Provider) Return(ctx context.Context, l *lending.Loan) error {
	if err := p.ensureLinked(ctx); err != nil {
		return err
	}
	cardID := firstNonEmpty(l.CardID, p.cardIDNow())
	titleID := firstNonEmpty(l.TitleID, l.ExternalID)
	if cardID == "" || titleID == "" {
		return errors.New("libby return: missing card or title id")
	}
	p.mu.Lock()
	identity := p.identity
	p.mu.Unlock()
	status, raw, err := p.doSentry(ctx, http.MethodDelete,
		fmt.Sprintf("/card/%s/loan/%s", url.PathEscape(cardID), url.PathEscape(titleID)), nil, identity)
	if err != nil {
		return err
	}
	if status == 401 || status == 403 {
		return lending.ErrLoginFailed
	}
	if status == 200 || status == 204 {
		return nil
	}
	s := strings.ToLower(string(raw))
	if status == 404 || strings.Contains(s, "not_found") || strings.Contains(s, "no loan") || strings.Contains(s, "not borrowed") {
		return nil // already gone
	}
	return fmt.Errorf("libby return HTTP %d", status)
}

// ---- holds ----

// Holds reads chip/sync holds.
func (p *Provider) Holds(ctx context.Context) ([]lending.Hold, error) {
	if err := p.ensureLinked(ctx); err != nil {
		return nil, err
	}
	snap, err := p.syncSnapshot(ctx)
	if err != nil {
		return nil, err
	}
	return mapHolds(snap), nil
}

func mapHolds(snap *syncResponse) []lending.Hold {
	out := []lending.Hold{}
	if snap == nil {
		return out
	}
	loanIDs := map[string]bool{}
	for _, l := range snap.Loans {
		loanIDs[l.ID] = true
	}
	for _, h := range snap.Holds {
		state := "waiting"
		if h.Available || h.Ready || loanIDs[h.ID] || loanIDs[h.TitleID] {
			state = "ready"
		}
		titleID := firstNonEmpty(h.TitleID, h.ID)
		format := firstNonEmpty(h.Format, h.Type.ID)
		hold := lending.Hold{
			HoldID: h.ID, TitleID: titleID, Title: h.Title, Author: h.Author,
			CardID: h.CardID, Format: format, State: state, WaitDays: h.WaitDays,
		}
		if state == "ready" {
			if t := parseLibbyTime(h.Expires); t != nil {
				hold.ReadyAt = t
			}
		}
		out = append(out, hold)
	}
	return out
}

// PlaceHold places a hold.
func (p *Provider) PlaceHold(ctx context.Context, titleID, format string) (*lending.Hold, error) {
	if err := p.ensureLinked(ctx); err != nil {
		return nil, err
	}
	cardID := p.cardIDNow()
	body := map[string]any{"days_to_suspend": 0, "email_address": ""}
	p.mu.Lock()
	identity := p.identity
	p.mu.Unlock()
	status, raw, err := p.doSentry(ctx, http.MethodPost,
		fmt.Sprintf("/card/%s/hold/%s", url.PathEscape(cardID), url.PathEscape(titleID)), body, identity)
	if err != nil {
		return nil, err
	}
	if status == 401 || status == 403 {
		return nil, lending.ErrLoginFailed
	}
	if status == 409 {
		return nil, &lending.BorrowError{Code: "hold_exists", Message: "hold already exists"}
	}
	if status != 200 && status != 201 {
		return nil, fmt.Errorf("libby hold HTTP %d", status)
	}
	var resp struct {
		ID       string `json:"id"`
		CardID   string `json:"cardId"`
		TitleID  string `json:"titleId"`
		WaitDays int    `json:"estimatedWaitDays"`
		Expires  string `json:"expires"`
		Format   string `json:"format"`
		Type     struct {
			ID string `json:"id"`
		} `json:"type"`
	}
	_ = json.Unmarshal(raw, &resp)
	hold := &lending.Hold{
		HoldID: firstNonEmpty(resp.ID, titleID), TitleID: firstNonEmpty(resp.TitleID, titleID),
		CardID: firstNonEmpty(resp.CardID, cardID), Format: firstNonEmpty(resp.Format, resp.Type.ID, format),
		State: "waiting", WaitDays: resp.WaitDays, Library: p.libraryKey(),
	}
	if resp.Expires != "" {
		hold.ReadyAt = parseLibbyTime(resp.Expires)
	}
	return hold, nil
}

// CancelHold cancels a hold.
func (p *Provider) CancelHold(ctx context.Context, h *lending.Hold) error {
	if err := p.ensureLinked(ctx); err != nil {
		return err
	}
	cardID := firstNonEmpty(h.CardID, p.cardIDNow())
	holdID := firstNonEmpty(h.HoldID, h.TitleID)
	if cardID == "" || holdID == "" {
		return errors.New("libby cancel hold: missing card or hold id")
	}
	p.mu.Lock()
	identity := p.identity
	p.mu.Unlock()
	status, raw, err := p.doSentry(ctx, http.MethodDelete,
		fmt.Sprintf("/card/%s/hold/%s", url.PathEscape(cardID), url.PathEscape(holdID)), nil, identity)
	if err != nil {
		return err
	}
	if status == 401 || status == 403 {
		return lending.ErrLoginFailed
	}
	if status == 200 || status == 204 || status == 404 {
		return nil
	}
	s := strings.ToLower(string(raw))
	if strings.Contains(s, "not_found") {
		return nil
	}
	return fmt.Errorf("libby cancel hold HTTP %d", status)
}

// Sync returns cards, loans and holds from chip/sync.
func (p *Provider) Sync(ctx context.Context) (*lending.AccountState, error) {
	if err := p.ensureLinked(ctx); err != nil {
		return nil, err
	}
	snap, err := p.syncSnapshot(ctx)
	if err != nil {
		return nil, err
	}
	state := &lending.AccountState{Cards: []lending.Card{}, Loans: []lending.Loan{}, Holds: mapHolds(snap)}
	for _, c := range snap.Cards {
		wid := c.WebsiteID
		if wid == 0 {
			wid = c.WebsiteID2
		}
		state.Cards = append(state.Cards, lending.Card{ID: c.ID, Name: c.Name, WebsiteID: wid})
	}
	for _, l := range snap.Loans {
		titleID := firstNonEmpty(l.ID, l.TitleIDOf())
		title := firstNonEmpty(l.Title, l.Book.Title)
		author := firstNonEmpty(l.Author, l.Book.Author)
		format := l.Type.ID
		if len(l.Formats) > 0 && format == "" {
			format = l.Formats[0].ID
		}
		loan := lending.Loan{
			ExternalID: firstNonEmpty(l.ID, l.TitleIDOf()), TitleID: titleID,
			CardID: firstNonEmpty(l.CardID, p.cardIDNow()), LibraryKey: p.libraryKey(),
			Format: format, Title: title, Author: author,
			BorrowedAt: p.env.Clock(), ExpiresAt: parseLibbyTime(l.Expires),
		}
		state.Loans = append(state.Loans, loan)
	}
	return state, nil
}

func (l syncLoan) TitleIDOf() string { return l.ID }

// ---- download ----

// Download fetches an ACSM (epub-adobe) or open-book epub artifact.
func (p *Provider) Download(ctx context.Context, l *lending.Loan, opts lending.DownloadOptions) (*lending.Artifact, error) {
	if err := p.ensureLinked(ctx); err != nil {
		return nil, err
	}
	cardID := firstNonEmpty(l.CardID, p.cardIDNow())
	titleID := firstNonEmpty(l.TitleID, l.ExternalID)
	format := firstNonEmpty(opts.Format, l.Format, "ebook-epub-adobe")
	if cardID == "" || titleID == "" {
		return nil, errors.New("libby download: missing card or title id")
	}
	dir := opts.WorkDir
	if dir == "" {
		dir = filepath.Join(os.TempDir(), "librarry-libby-"+titleID)
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, err
	}
	fileName := lending.ACSMFileName(l.Title, l.Author)
	if format == "ebook-epub-open" {
		fileName = strings.TrimSuffix(fileName, ".acsm") + ".epub"
	}

	// API fulfil path.
	href, status, raw, err := p.fulfillHref(ctx, cardID, titleID, format)
	if err == nil && href != "" {
		data, ferr := p.fetchHref(ctx, href)
		if ferr != nil {
			return nil, ferr
		}
		path := filepath.Join(dir, fileName)
		if werr := os.WriteFile(path, data, 0o600); werr != nil {
			return nil, werr
		}
		if format == "ebook-epub-open" {
			return &lending.Artifact{Kind: "epub", File: path, Filename: fileName}, nil
		}
		return &lending.Artifact{Kind: "acsm", File: path, Filename: fileName}, nil
	}

	// Browser fallback when chip-bound (403 missing_chip) or API fulfil fails.
	missingChip := status == 403
	if err != nil && !missingChip {
		return nil, err
	}
	if p.env == nil || p.env.Browser == nil {
		if err != nil {
			return nil, err
		}
		return nil, errors.New("libby fulfill refused (missing_chip) and browser fallback unavailable")
	}
	p.mu.Lock()
	sess := &lending.Session{Source: kind, Chip: p.chip, Identity: p.identity, CardID: cardID, WebsiteID: 0}
	if p.lib != nil {
		sess.WebsiteID = p.lib.WebsiteID
	}
	p.mu.Unlock()
	var acsm []byte
	var berr error
	if cb, ok := p.env.Browser.(lending.LibbyCredBrowser); ok {
		acsm, berr = cb.DownloadLibbyACSMCred(ctx, sess, titleID, p.cred, p.browserProfileDir())
	} else {
		acsm, berr = p.env.Browser.DownloadLibbyACSM(ctx, sess, titleID)
	}
	if berr != nil {
		return nil, fmt.Errorf("browser fallback failed: %s (%s)", lending.Scrub(p.cred, berr.Error()), lending.Scrub(p.cred, string(raw)))
	}
	if len(acsm) == 0 {
		return nil, errors.New("browser fallback returned no acsm")
	}
	path := filepath.Join(dir, lending.ACSMFileName(l.Title, l.Author))
	if werr := os.WriteFile(path, acsm, 0o600); werr != nil {
		return nil, werr
	}
	return &lending.Artifact{Kind: "acsm", File: path, Filename: lending.ACSMFileName(l.Title, l.Author)}, nil
}

// fulfillHref asks the sentry fulfil endpoint for the signed ACM catalogue
// URL. It never retries: the href is single-use.
func (p *Provider) fulfillHref(ctx context.Context, cardID, titleID, format string) (string, int, []byte, error) {
	p.mu.Lock()
	identity := p.identity
	p.mu.Unlock()
	path := fmt.Sprintf("/card/%s/loan/%s/fulfill/%s", url.PathEscape(cardID), url.PathEscape(titleID), url.PathEscape(format))
	status, raw, err := p.doSentry(ctx, http.MethodPost, path, map[string]any{}, identity)
	if err != nil {
		return "", 0, nil, err
	}
	if status != 200 {
		return "", status, raw, fmt.Errorf("libby fulfill HTTP %d", status)
	}
	var body struct {
		Fulfill struct {
			Href string `json:"href"`
		} `json:"fulfill"`
	}
	if err := json.Unmarshal(raw, &body); err != nil {
		return "", status, raw, err
	}
	if body.Fulfill.Href == "" {
		return "", status, raw, errors.New("libby fulfill returned no href")
	}
	return body.Fulfill.Href, status, raw, nil
}

// fetchHref downloads a signed fulfilment URL once with a plain client.
func (p *Provider) fetchHref(ctx context.Context, href string) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, href, nil)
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
		return nil, fmt.Errorf("libby fulfill download HTTP %d", resp.StatusCode)
	}
	return raw, nil
}

// Quota returns today's libby quota info.
func (p *Provider) Quota(ctx context.Context) (*lending.QuotaInfo, error) {
	return lending.QuotaFor(p.env, p.cred, "libby"), nil
}

func firstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if v != "" {
			return v
		}
	}
	return ""
}

var _ = config.NormalizeAuthor
