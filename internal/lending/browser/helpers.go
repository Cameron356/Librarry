package browser

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/Cameron356/librarry/internal/lending"
)

// ErrCaptcha is wrapped by LoginFailedError when the page shows an anti-bot
// challenge (hCaptcha, reCAPTCHA, Cloudflare). The fallback never tries to
// solve a captcha.
var ErrCaptcha = errors.New("captcha or browser challenge detected")

// ErrOffHostRedirect is wrapped by LoginFailedError when the browser is
// redirected off the libbyapp.com host (e.g. an external SSO/IdP page).
var ErrOffHostRedirect = errors.New("redirected off libbyapp.com")

// LoginFailedError is returned by the browser driver for card sign-in and
// flow failures that should be reported as a clean login_failed result. It
// always unwraps to lending.ErrLoginFailed so callers map it to login_failed.
type LoginFailedError struct {
	Reason     string
	UserAction bool
	Err        error
}

func (e *LoginFailedError) Error() string { return e.Reason }

// Unwrap exposes both lending.ErrLoginFailed and any specific cause
// (ErrCaptcha, ErrOffHostRedirect).
func (e *LoginFailedError) Unwrap() []error {
	errs := []error{lending.ErrLoginFailed}
	if e.Err != nil {
		errs = append(errs, e.Err)
	}
	return errs
}

// SignedInState is the coarse login state detected from page text.
type SignedInState int

const (
	SignInUnknown SignedInState = iota
	SignInRequired
	SignInDone
)

// NormalizeText lowercases, normalizes typographic ellipses/non-breaking
// spaces and collapses whitespace for robust UI label matching.
func NormalizeText(s string) string {
	s = strings.ReplaceAll(s, "\u00a0", " ")
	s = strings.ReplaceAll(s, "\u2026", "...")
	s = strings.ReplaceAll(s, "\u200b", "")
	s = strings.ReplaceAll(s, "\u2019", "'")
	return strings.ToLower(strings.Join(strings.Fields(s), " "))
}

// TextMatches reports whether got matches the wanted UI label. Matching is
// case-insensitive, whitespace-normalized, treats "Read With…" and
// "Read With..." as equal, and allows the wanted label to be a substring of
// the element text (e.g. "EPUB" matches "EPUB (Adobe)").
func TextMatches(want, got string) bool {
	w := strings.TrimSpace(strings.TrimSuffix(NormalizeText(want), "..."))
	g := strings.TrimSpace(strings.TrimSuffix(NormalizeText(got), "..."))
	if w == "" || g == "" {
		return false
	}
	if w == g {
		return true
	}
	return strings.Contains(g, w)
}

// DetectSignIn classifies the libbyapp.com page text into signed-in,
// sign-in-required, or unknown. Per the spec, a signed-in page shows
// "Library Card:" and a signed-out page shows "Sign In With My Card" /
// "ADD CARD".
func DetectSignIn(text string) SignedInState {
	t := NormalizeText(text)
	if strings.Contains(t, "library card:") {
		return SignInDone
	}
	if strings.Contains(t, "sign in with my card") ||
		strings.Contains(t, "add card") ||
		strings.Contains(t, "card number") {
		return SignInRequired
	}
	return SignInUnknown
}

// ScrubSecrets removes card numbers/PINs (and any other supplied secret
// values) from error and diagnostic strings. Values shorter than 3 runes are
// ignored to avoid destroying ordinary words.
func ScrubSecrets(msg string, secrets ...string) string {
	for _, s := range secrets {
		s = strings.TrimSpace(s)
		if len(s) < 3 {
			continue
		}
		msg = strings.ReplaceAll(msg, s, "••••")
		// Also scrub a digits-only rendition when the secret contains
		// separators (e.g. "1234 5678 9012" vs "123456789012").
		var digits strings.Builder
		for _, r := range s {
			if r >= '0' && r <= '9' {
				digits.WriteRune(r)
			}
		}
		if d := digits.String(); d != s && len(d) >= 3 {
			msg = strings.ReplaceAll(msg, d, "••••")
		}
	}
	return msg
}

var (
	reJWT    = regexp.MustCompile(`eyJ[A-Za-z0-9_-]+\.[A-Za-z0-9_-]+\.[A-Za-z0-9_-]+`)
	reUUID   = regexp.MustCompile(`^[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}$`)
	reSuffix = regexp.MustCompile(`[^a-zA-Z0-9_-]+`)
)

// ExtractSessionState pulls best-effort chip identity/chip id/card id from
// libbyapp local storage key/value pairs. Missing values return empty
// strings; callers fall back to the chip API session.
func ExtractSessionState(kv map[string]string) (identity, chip, cardID string) {
	for k, v := range kv {
		key := strings.ToLower(k)
		val := strings.TrimSpace(v)
		if val == "" {
			continue
		}
		if identity == "" {
			if m := reJWT.FindString(val); m != "" {
				identity = m
			}
		}
		if chip == "" && reUUID.MatchString(val) && strings.Contains(key, "chip") {
			chip = val
		}
		if cardID == "" {
			var obj map[string]any
			if json.Unmarshal([]byte(val), &obj) == nil {
				cardID = findCardID(obj)
			}
		}
		if chip == "" && strings.Contains(key, "chip") && reUUID.MatchString(val) {
			chip = val
		}
	}
	return identity, chip, cardID
}

func findCardID(v any) string {
	switch t := v.(type) {
	case map[string]any:
		for _, key := range []string{"cardId", "card_id", "cardID"} {
			if s, ok := t[key].(string); ok && s != "" {
				return s
			}
			if n, ok := t[key].(float64); ok && n > 0 {
				return fmt.Sprintf("%.0f", n)
			}
		}
		for _, child := range t {
			if id := findCardID(child); id != "" {
				return id
			}
		}
	case []any:
		for _, child := range t {
			if id := findCardID(child); id != "" {
				return id
			}
		}
	}
	return ""
}

// DLEntry mirrors one record from window.__dl in the injected XHR hook.
type DLEntry struct {
	U      string          `json:"u"`
	M      string          `json:"m,omitempty"`
	Status int             `json:"status"`
	Resp   json.RawMessage `json:"resp"`
}

// FulfillURLRe matches the fulfil XHR endpoint (/card/<id>/loan/<id>/fulfill/...).
var FulfillURLRe = regexp.MustCompile(`(?i)/fulfill(/|$|\?)`)

// ParseDLEntries parses the JSON array returned by
// JSON.stringify(window.__dl || []).
func ParseDLEntries(raw string) ([]DLEntry, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" || raw == "null" {
		return nil, nil
	}
	var out []DLEntry
	if err := json.Unmarshal([]byte(raw), &out); err != nil {
		return nil, err
	}
	return out, nil
}

// FulfillHrefFromResp extracts fulfill.href from an XHR response body. The
// body may be a JSON string containing JSON (XMLHttpRequest.responseText) or
// already-decoded JSON (responseType=json).
func FulfillHrefFromResp(raw json.RawMessage) (string, bool) {
	body := strings.TrimSpace(string(raw))
	if body == "" || body == "null" {
		return "", false
	}
	for i := 0; i < 3; i++ {
		if strings.HasPrefix(body, `"`) {
			var s string
			if err := json.Unmarshal([]byte(body), &s); err != nil {
				return "", false
			}
			body = strings.TrimSpace(s)
			continue
		}
		break
	}
	if body == "" {
		return "", false
	}
	var parsed struct {
		Fulfill struct {
			Href string `json:"href"`
		} `json:"fulfill"`
	}
	if err := json.Unmarshal([]byte(body), &parsed); err != nil {
		return "", false
	}
	if strings.TrimSpace(parsed.Fulfill.Href) == "" {
		return "", false
	}
	return strings.TrimSpace(parsed.Fulfill.Href), true
}

// FulfillHrefFromDL finds the most recent successful /fulfill request in the
// window.__dl JSON array and returns its signed .acsm href.
func FulfillHrefFromDL(raw string) (string, bool) {
	entries, err := ParseDLEntries(raw)
	if err != nil {
		return "", false
	}
	for i := len(entries) - 1; i >= 0; i-- {
		e := entries[i]
		if !FulfillURLRe.MatchString(e.U) {
			continue
		}
		if e.Status != 0 && (e.Status < 200 || e.Status >= 300) {
			continue
		}
		if href, ok := FulfillHrefFromResp(e.Resp); ok {
			return href, true
		}
	}
	return "", false
}

// IsCaptchaText reports whether page text/HTML contains an anti-bot challenge
// marker. Deliberately uses specific widget markers rather than the bare word
// "captcha" so normal sign-in forms do not false-positive.
func IsCaptchaText(text string) bool {
	t := strings.ToLower(text)
	for _, marker := range []string{
		"hcaptcha", "h-captcha", "g-recaptcha", "recaptcha/api", "recaptcha/enterprise",
		"cf-challenge", "challenge-platform", "challenges.cloudflare.com",
		"cf-turnstile", "turnstile/v0",
	} {
		if strings.Contains(t, marker) {
			return true
		}
	}
	return false
}

// HostAllowed reports whether rawURL belongs to libbyapp.com (or a subdomain).
// Non-HTTP(S) URLs (about:, data:) are allowed for local diagnostics/tests.
func HostAllowed(rawURL string) bool {
	rawURL = strings.TrimSpace(rawURL)
	if rawURL == "" {
		return true
	}
	u, err := url.Parse(rawURL)
	if err != nil {
		return false
	}
	switch strings.ToLower(u.Scheme) {
	case "", "about", "data", "blob":
		return true
	case "http", "https":
	default:
		return true
	}
	host := strings.ToLower(u.Hostname())
	return host == "libbyapp.com" || strings.HasSuffix(host, ".libbyapp.com")
}

// IsOffHostURL reports whether rawURL is an HTTP(S) URL outside libbyapp.com.
func IsOffHostURL(rawURL string) bool {
	rawURL = strings.TrimSpace(rawURL)
	if rawURL == "" {
		return false
	}
	u, err := url.Parse(rawURL)
	if err != nil {
		return false
	}
	if u.Scheme != "http" && u.Scheme != "https" {
		return false
	}
	return !HostAllowed(rawURL)
}

// ClassifyBlocked inspects the current URL and page text and returns a clean
// login_failed error for captcha/challenge or off-host redirects. It returns
// nil when the page looks usable.
func ClassifyBlocked(pageText, rawURL string) error {
	if IsOffHostURL(rawURL) {
		host := ""
		if u, err := url.Parse(rawURL); err == nil {
			host = u.Hostname()
		}
		return &LoginFailedError{
			Reason:     "browser redirected off libbyapp.com" + hostPart(host, " to "),
			UserAction: true,
			Err:        ErrOffHostRedirect,
		}
	}
	if IsCaptchaText(pageText) {
		return &LoginFailedError{
			Reason:     "captcha or browser challenge detected; manual sign-in is required",
			UserAction: true,
			Err:        ErrCaptcha,
		}
	}
	return nil
}

func hostPart(host, prefix string) string {
	if host == "" {
		return ""
	}
	return prefix + host
}

// EnsureProfileDir creates the persistent browser profile directory with 0700
// permissions (creating it 0700 when new and tightening an existing dir).
func EnsureProfileDir(dir string) error {
	if strings.TrimSpace(dir) == "" {
		return errors.New("browser profile directory is empty")
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	return os.Chmod(dir, 0o700)
}

// DiagnosticsDir returns the directory where failure screenshots are written
// for a profile dir. Profile dirs look like "<base>/libby-<credID>"; the
// diagnostics dir is "<base>/diagnostics" (otherwise "<profile>/diagnostics").
func DiagnosticsDir(profileDir string) string {
	clean := filepath.Clean(profileDir)
	base := filepath.Base(clean)
	if strings.HasPrefix(base, "libby-") {
		return filepath.Join(filepath.Dir(clean), "diagnostics")
	}
	return filepath.Join(clean, "diagnostics")
}

// DiagnosticsPath builds the screenshot path for a failure:
// <base>/diagnostics/libby-<label>-<YYYYMMDD-HHMMSS>.png.
func DiagnosticsPath(profileDir, label string, ts time.Time) string {
	label = reSuffix.ReplaceAllString(strings.TrimSpace(label), "_")
	if label == "" {
		label = "session"
	}
	name := fmt.Sprintf("libby-%s-%s.png", label, ts.UTC().Format("20060102-150405"))
	return filepath.Join(DiagnosticsDir(profileDir), name)
}

// XHRHookScript wraps XMLHttpRequest.open/send and stashes every request in
// window.__dl as {u, m, status, resp}. Injected via AddInitScript so it runs
// before libbyapp's SPA loads.
const XHRHookScript = `(() => {
  window.__dl = window.__dl || [];
  if (window.__dlHooked) { return; }
  window.__dlHooked = true;
  const origOpen = XMLHttpRequest.prototype.open;
  const origSend = XMLHttpRequest.prototype.send;
  XMLHttpRequest.prototype.open = function(method, url) {
    this.__dlMethod = String(method || 'GET');
    this.__dlUrl = String(url || '');
    return origOpen.apply(this, arguments);
  };
  XMLHttpRequest.prototype.send = function() {
    const xhr = this;
    const rec = { u: xhr.__dlUrl || '', m: xhr.__dlMethod || 'GET', status: 0, resp: '' };
    try { window.__dl.push(rec); } catch (e) {}
    let captured = false;
    const capture = () => {
      if (captured) { return; }
      captured = true;
      try { rec.status = xhr.status; } catch (e) {}
      try {
        const rt = xhr.responseType;
        if (rt === '' || rt === 'text') {
          rec.resp = xhr.responseText || '';
        } else if (rt === 'json') {
          rec.resp = xhr.response === null || xhr.response === undefined ? '' : JSON.stringify(xhr.response);
        } else if (rt === 'arraybuffer' && xhr.response) {
          rec.resp = '';
        } else {
          rec.resp = typeof xhr.responseText === 'string' ? xhr.responseText : '';
        }
      } catch (e) {}
    };
    xhr.addEventListener('readystatechange', function() {
      if (xhr.readyState === 4) { capture(); }
    });
    xhr.addEventListener('loadend', capture);
    return origSend.apply(this, arguments);
  };
})();`
