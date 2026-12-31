package browser

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Cameron356/librarry/internal/lending"
)

func TestNormalizeTextAndMatches(t *testing.T) {
	if got := NormalizeText("  Read\tWith\u2026  Now "); got != "read with... now" {
		t.Fatalf("normalize=%q", got)
	}
	cases := []struct {
		want, got string
		ok        bool
	}{
		{"Read With…", "READ WITH...", true},
		{"Read With…", "Read With", true},
		{"EPUB", "EPUB", true},
		{"EPUB", "EPUB (Adobe)", true},
		{"Other Options…", "Other Options", true},
		{"Sign In With My Card", "Sign In With My Card", true},
		{"Skip Kindle", "Kindle", false},
		{"", "anything", false},
		{"EPUB", "", false},
	}
	for _, c := range cases {
		if got := TextMatches(c.want, c.got); got != c.ok {
			t.Errorf("TextMatches(%q,%q)=%v want %v", c.want, c.got, got, c.ok)
		}
	}
}

func TestDetectSignIn(t *testing.T) {
	if got := DetectSignIn("Library Card: Pinellas\nShelf"); got != SignInDone {
		t.Fatalf("signed in state=%v", got)
	}
	if got := DetectSignIn("Sign In With My Card"); got != SignInRequired {
		t.Fatalf("signed out state=%v", got)
	}
	if got := DetectSignIn("ADD CARD"); got != SignInRequired {
		t.Fatalf("add card state=%v", got)
	}
	if got := DetectSignIn("loading..."); got != SignInUnknown {
		t.Fatalf("unknown state=%v", got)
	}
}

func TestScrubSecrets(t *testing.T) {
	msg := `fill failed for card 1234 5678 9012 3456 pin 9876 at https://libbyapp.com?card=1234567890123456`
	out := ScrubSecrets(msg, "1234 5678 9012 3456", "9876")
	if strings.Contains(out, "1234") || strings.Contains(out, "5678") || strings.Contains(out, "9876") {
		t.Fatalf("secrets still present: %q", out)
	}
	if strings.Contains(out, "1234567890123456") {
		t.Fatalf("digit-only card still present: %q", out)
	}
	if !strings.Contains(out, "••••") {
		t.Fatalf("missing mask in %q", out)
	}
	// Short values are left alone.
	if got := ScrubSecrets("code 12 ok", "12"); got != "code 12 ok" {
		t.Fatalf("short scrub=%q", got)
	}
}

func TestScrubErrPreservesWrapping(t *testing.T) {
	secrets := []string{"1234567890123456", "4321"}
	err := &LoginFailedError{Reason: "bad card 1234567890123456 / 4321", Err: ErrCaptcha}
	got := scrubErr(err, secrets)
	if strings.Contains(got.Error(), "1234567890123456") || strings.Contains(got.Error(), "4321") {
		t.Fatalf("not scrubbed: %v", got)
	}
	if !errors.Is(got, lending.ErrLoginFailed) {
		t.Fatalf("lost login_failed wrapping: %v", got)
	}
	if !errors.Is(got, ErrCaptcha) {
		t.Fatalf("lost captcha wrapping: %v", got)
	}
}

func TestFulfillHrefFromDL(t *testing.T) {
	href := "https://fulfill.contentreserve.com/Book_123_456.acsm?Token=abc&Signature=xyz"
	// response stored as responseText string (common XHR default)
	dlString := `[
		{"u":"https://sentry.libbyapp.com/chip/sync","m":"GET","status":200,"resp":"{}"},
		{"u":"https://sentry.libbyapp.com/card/c1/loan/t1/fulfill/ebook-epub-adobe","m":"POST","status":200,
		 "resp":"{\"fulfill\":{\"href\":\"` + href + `\"}}"}
	]`
	if got, ok := FulfillHrefFromDL(dlString); !ok || got != href {
		t.Fatalf("href=%q ok=%v", got, ok)
	}
	// response as already-decoded JSON object (responseType=json)
	dlObject := `[
		{"u":"/card/c1/loan/t1/fulfill/ebook-epub-adobe","status":201,
		 "resp":{"fulfill":{"href":"https://example.test/x.acsm"}}}
	]`
	if got, ok := FulfillHrefFromDL(dlObject); !ok || got != "https://example.test/x.acsm" {
		t.Fatalf("object resp href=%q ok=%v", got, ok)
	}
	// non-fulfill URLs, error statuses and malformed entries are ignored.
	dlBad := `[
		{"u":"https://sentry.libbyapp.com/chip/sync","status":200,"resp":"{\"fulfill\":{\"href\":\"https://bad\"}}"},
		{"u":"/card/c1/loan/t1/fulfill/ebook-epub-adobe","status":500,"resp":"{\"fulfill\":{\"href\":\"https://err\"}}"},
		{"u":"/card/c1/loan/t1/fulfill/ebook-epub-adobe","status":200,"resp":"not-json"},
		{"u":"/card/c1/loan/t1/fulfill/ebook-epub-adobe","status":200,"resp":""}
	]`
	if got, ok := FulfillHrefFromDL(dlBad); ok || got != "" {
		t.Fatalf("expected no href, got %q", got)
	}
	if _, ok := FulfillHrefFromDL("not json"); ok {
		t.Fatal("malformed dl should not yield href")
	}
	if got, ok := FulfillHrefFromDL(""); ok || got != "" {
		t.Fatalf("empty dl=%q", got)
	}
	// nested stringified JSON (double-encoded) also parses.
	dbl := `[{"u":"/fulfill/x","status":200,"resp":"\"{\\\"fulfill\\\":{\\\"href\\\":\\\"https://double\\\"}}\""}]`
	if got, ok := FulfillHrefFromDL(dbl); !ok || got != "https://double" {
		t.Fatalf("double encoded href=%q ok=%v", got, ok)
	}
}

func TestClassifyBlocked(t *testing.T) {
	if err := ClassifyBlocked("Library Card: ok", "https://libbyapp.com/shelf"); err != nil {
		t.Fatalf("clean page flagged: %v", err)
	}
	cases := []struct {
		name, text, url string
		want            error
	}{
		{"hcaptcha", "please solve <div class='h-captcha'>", "https://libbyapp.com/library/pplc", ErrCaptcha},
		{"recaptcha", "g-recaptcha widget", "https://libbyapp.com/library/pplc", ErrCaptcha},
		{"cf-challenge", "Checking your browser... cf-challenge", "https://libbyapp.com/library/pplc", ErrCaptcha},
		{"cf-turnstile", "cf-turnstile", "https://libbyapp.com/library/pplc", ErrCaptcha},
		{"off-host", "Library Card: ok", "https://login.example-idp.com/oauth", ErrOffHostRedirect},
	}
	for _, c := range cases {
		err := ClassifyBlocked(c.text, c.url)
		if err == nil {
			t.Errorf("%s: expected error", c.name)
			continue
		}
		if !errors.Is(err, lending.ErrLoginFailed) {
			t.Errorf("%s: not login_failed: %v", c.name, err)
		}
		if !errors.Is(err, c.want) {
			t.Errorf("%s: cause=%v want %v", c.name, err, c.want)
		}
		var lf *LoginFailedError
		if !errors.As(err, &lf) || !lf.UserAction {
			t.Errorf("%s: expected UserAction=true err=%#v", c.name, err)
		}
		if strings.Contains(err.Error(), "1234567890123456") {
			t.Errorf("%s: leaked secret", c.name)
		}
	}
	// The bare word "captcha" in normal page text is not a widget marker.
	if err := ClassifyBlocked("Enable captcha in library settings", "https://libbyapp.com/library/pplc"); err != nil {
		t.Fatalf("bare captcha word false positive: %v", err)
	}
}

func TestHostAllowed(t *testing.T) {
	ok := []string{
		"https://libbyapp.com/library/pplc",
		"https://www.libbyapp.com/shelf",
		"https://sentry.libbyapp.com/chip",
		"about:blank",
		"data:text/html,hi",
		"",
	}
	for _, u := range ok {
		if !HostAllowed(u) {
			t.Errorf("HostAllowed(%q)=false want true", u)
		}
	}
	bad := []string{
		"https://login.example.com/oauth",
		"https://libbyapp.com.evil.example/",
		"http://overdrive.com/",
	}
	for _, u := range bad {
		if HostAllowed(u) {
			t.Errorf("HostAllowed(%q)=true want false", u)
		}
		if !IsOffHostURL(u) {
			t.Errorf("IsOffHostURL(%q)=false want true", u)
		}
	}
}

func TestXHRHookScript(t *testing.T) {
	for _, needle := range []string{"XMLHttpRequest.prototype.open", "XMLHttpRequest.prototype.send", "window.__dl", "readystatechange", "status", "resp"} {
		if !strings.Contains(XHRHookScript, needle) {
			t.Errorf("hook script missing %q", needle)
		}
	}
}

func TestEnsureProfileDirAndDiagnosticsPath(t *testing.T) {
	base := t.TempDir()
	profile := filepath.Join(base, "libby-7")
	if err := EnsureProfileDir(profile); err != nil {
		t.Fatal(err)
	}
	st, err := os.Stat(profile)
	if err != nil {
		t.Fatal(err)
	}
	if st.Mode().Perm() != 0o700 {
		t.Fatalf("profile perms=%o want 700", st.Mode().Perm())
	}
	if err := EnsureProfileDir(""); err == nil {
		t.Fatal("empty profile dir should error")
	}
	ts := time.Date(2027, 1, 2, 3, 4, 5, 0, time.UTC)
	p := DiagnosticsPath(profile, "7", ts)
	want := filepath.Join(base, "diagnostics", "libby-7-20270102-030405.png")
	if p != want {
		t.Fatalf("diag path=%q want %q", p, want)
	}
	if got := DiagnosticsPath(profile, "", ts); filepath.Base(got) != "libby-session-20270102-030405.png" {
		t.Fatalf("default label=%q", got)
	}
	if got := DiagnosticsDir(profile); got != filepath.Join(base, "diagnostics") {
		t.Fatalf("diag dir=%q", got)
	}
}

func TestExtractSessionState(t *testing.T) {
	jwt := "eyJhbGciOiJIUzI1NiJ9.eyJzdWIiOiIxMjMifQ.signatureabc"
	kv := map[string]string{
		"libby.identity": `"` + jwt + `"`,
		"libby.chip":     "11111111-2222-3333-4444-555555555555",
		"libby.data":     `{"user":{"cardId":"card-99"}}`,
	}
	id, chip, card := ExtractSessionState(kv)
	if id != jwt {
		t.Fatalf("identity=%q", id)
	}
	if chip != "11111111-2222-3333-4444-555555555555" {
		t.Fatalf("chip=%q", chip)
	}
	if card != "card-99" {
		t.Fatalf("card=%q", card)
	}
	// Missing values are empty, not panics.
	if id, chip, card := ExtractSessionState(map[string]string{"x": "y"}); id != "" || chip != "" || card != "" {
		t.Fatalf("unexpected %q %q %q", id, chip, card)
	}
}

func TestDriverDisabledAndMissingCreds(t *testing.T) {
	d := &Driver{Enabled: false}
	_, err := d.AcquireLibby(context.Background(), "pplc", &lending.Cred{}, t.TempDir())
	if !errors.Is(err, ErrBrowserUnavailable) {
		t.Fatalf("disabled err=%v", err)
	}
	if _, err := d.DownloadLibbyACSM(context.Background(), &lending.Session{}, "t1"); !errors.Is(err, ErrBrowserUnavailable) {
		t.Fatalf("disabled download err=%v", err)
	}
	// Enabled but missing card/PIN fails cleanly as login_failed.
	d2 := &Driver{Enabled: true, TimeoutSeconds: 5}
	cred := &lending.Cred{Secrets: map[string]any{"username": "1234567890123456"}}
	_, err = d2.AcquireLibby(context.Background(), "pplc", cred, filepath.Join(t.TempDir(), "libby-1"))
	if !errors.Is(err, lending.ErrLoginFailed) {
		t.Fatalf("missing pin err=%v", err)
	}
	if strings.Contains(err.Error(), "1234567890123456") {
		t.Fatalf("card leaked: %v", err)
	}
}

func TestNewDispatch(t *testing.T) {
	b := New(false, "", "", true, 90)
	if _, ok := b.(*Stub); !ok {
		t.Fatalf("disabled New = %T want *Stub", b)
	}
	b2 := New(true, "/usr/bin/chromium", "/tmp/p", false, 45)
	d, ok := b2.(*Driver)
	if !ok {
		t.Fatalf("enabled New = %T want *Driver", b2)
	}
	if !d.Enabled || d.Binary != "/usr/bin/chromium" || d.ProfileDir != "/tmp/p" || d.Headless || d.TimeoutSeconds != 45 {
		t.Fatalf("driver=%+v", d)
	}
	stub := NewStub(true, "", "", true, 90)
	if _, err := stub.AcquireLibby(context.Background(), "k", nil, ""); !errors.Is(err, ErrBrowserUnavailable) {
		t.Fatalf("stub err=%v", err)
	}
}
