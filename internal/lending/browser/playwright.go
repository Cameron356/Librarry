package browser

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
	"strings"
	"time"

	pw "github.com/mxschmitt/playwright-go"

	"github.com/Cameron356/librarry/internal/lending"
)

const (
	// LibbyBaseURL is the libbyapp.com origin used by the browser fallback.
	LibbyBaseURL = "https://libbyapp.com"
	// DefaultTimeoutSeconds mirrors lending.browser_timeout_seconds.
	DefaultTimeoutSeconds = 90
	maxACSMResponseBytes  = 16 << 20
)

// Driver is the Playwright-backed lending.Browser implementation. It uses a
// persistent Chromium profile per credential so a successful card sign-in is
// reused on later calls.
type Driver struct {
	Enabled        bool
	Binary         string // lending.browser_binary (executablePath override; "" = bundled chromium)
	ProfileDir     string // lending.browser_profile_dir base ("" = caller-supplied profile dir)
	Headless       bool
	TimeoutSeconds int

	// Optional test seams.
	HTTPClient      *http.Client
	Now             func() time.Time
	DriverDirectory string // PLAYWRIGHT_DRIVER_PATH override
}

// NewDriver builds the Playwright driver from lending.browser_* settings.
func NewDriver(binary, profileDir string, headless bool, timeoutSeconds int) *Driver {
	if timeoutSeconds <= 0 {
		timeoutSeconds = DefaultTimeoutSeconds
	}
	return &Driver{
		Enabled:        true,
		Binary:         strings.TrimSpace(binary),
		ProfileDir:     profileDir,
		Headless:       headless,
		TimeoutSeconds: timeoutSeconds,
	}
}

func (d *Driver) timeout() time.Duration {
	if d.TimeoutSeconds <= 0 {
		return DefaultTimeoutSeconds * time.Second
	}
	return time.Duration(d.TimeoutSeconds) * time.Second
}

func (d *Driver) now() time.Time {
	if d.Now != nil {
		return d.Now()
	}
	return time.Now()
}

// CheckOptions tunes Check (the `librarry browser-check` smoke test).
type CheckOptions struct {
	Binary          string
	TimeoutSeconds  int
	DriverDirectory string
}

// Check launches headless chromium, opens a data: URL and returns the browser
// version. It is used by `librarry browser-check` to smoke-test the image.
func Check(ctx context.Context, opts CheckOptions) (string, error) {
	timeout := opts.TimeoutSeconds
	if timeout <= 0 {
		timeout = 30
	}
	runOpts := &pw.RunOptions{}
	if opts.DriverDirectory != "" {
		runOpts.DriverDirectory = opts.DriverDirectory
	}
	p, err := pw.Run(runOpts)
	if err != nil {
		return "", wrapLaunchError(err)
	}
	defer func() { _ = p.Stop() }()
	launch := pw.BrowserTypeLaunchOptions{
		Headless: pw.Bool(true),
		Timeout:  pw.Float(float64(timeout) * 1000),
		Args:     chromiumArgs(),
	}
	if strings.TrimSpace(opts.Binary) != "" {
		launch.ExecutablePath = pw.String(strings.TrimSpace(opts.Binary))
	} else {
		launch.Channel = pw.String("chromium")
	}
	b, err := p.Chromium.Launch(launch)
	if err != nil {
		return "", wrapLaunchError(err)
	}
	defer func() { _ = b.Close() }()
	page, err := b.NewPage()
	if err != nil {
		return "", wrapLaunchError(err)
	}
	if _, err := page.Goto("data:text/html,<title>librarry-browser-check</title><h1>ok</h1>",
		pw.PageGotoOptions{Timeout: pw.Float(float64(timeout) * 1000)}); err != nil {
		return "", wrapLaunchError(err)
	}
	title, err := page.Title()
	if err != nil || title != "librarry-browser-check" {
		return "", fmt.Errorf("browser smoke page title=%q err=%v", title, err)
	}
	return b.Version(), nil
}

// InstallOptions tunes Install (`librarry browser-install`).
type InstallOptions struct {
	DriverDirectory string
	Browsers        []string // default ["chromium"]
	OnlyShell       bool     // download only chromium-headless-shell
	WithDeps        bool     // apt-get install OS dependencies (needs root)
}

// Install downloads the Playwright driver (node + CLI) and the chromium
// browser into the directories selected by PLAYWRIGHT_DRIVER_PATH and
// PLAYWRIGHT_BROWSERS_PATH (or the playwright-go defaults).
func Install(opts InstallOptions) error {
	browsers := opts.Browsers
	if len(browsers) == 0 {
		browsers = []string{"chromium"}
	}
	ro := &pw.RunOptions{
		Browsers:         browsers,
		OnlyInstallShell: opts.OnlyShell,
		NoInstallShell:   !opts.OnlyShell,
		WithDeps:         opts.WithDeps,
		Stdout:           os.Stdout,
		Stderr:           os.Stderr,
	}
	if opts.DriverDirectory != "" {
		ro.DriverDirectory = opts.DriverDirectory
	}
	return pw.Install(ro)
}

// DriverInfo reports whether the Playwright driver and a bundled chromium are
// present without launching a browser (used by `librarry doctor`).
func DriverInfo(binary string) (ok bool, detail string) {
	if b := strings.TrimSpace(binary); b != "" {
		if st, err := os.Stat(b); err == nil && !st.IsDir() {
			return true, "browser_binary=" + b
		}
		return false, "browser_binary not found: " + b
	}
	d, err := pw.NewDriver(&pw.RunOptions{})
	if err != nil {
		return false, "playwright driver error: " + err.Error()
	}
	driverDir := os.Getenv("PLAYWRIGHT_DRIVER_PATH")
	if driverDir == "" {
		driverDir = filepath.Join(userHome(), ".cache", "ms-playwright-go", d.Version)
	}
	node := filepath.Join(driverDir, "node")
	if _, err := os.Stat(node); err != nil {
		return false, "playwright driver not installed in " + driverDir + " (run librarry browser-install)"
	}
	// The bundled browser is discovered lazily by Playwright; check the usual
	// cache/browsers path for a chromium-* directory.
	for _, base := range []string{os.Getenv("PLAYWRIGHT_BROWSERS_PATH"), filepath.Join(userHome(), ".cache", "ms-playwright")} {
		if base == "" {
			continue
		}
		entries, err := os.ReadDir(base)
		if err != nil {
			continue
		}
		n := 0
		for _, e := range entries {
			if e.IsDir() && strings.HasPrefix(e.Name(), "chromium") {
				n++
			}
		}
		if n > 0 {
			return true, fmt.Sprintf("driver=%s browsers=%s (%d chromium)", driverDir, base, n)
		}
	}
	return false, "playwright chromium not installed (run librarry browser-install)"
}

func userHome() string {
	if h, err := os.UserHomeDir(); err == nil {
		return h
	}
	return ""
}

func chromiumArgs() []string {
	return []string{
		"--no-sandbox",
		"--disable-dev-shm-usage",
		"--disable-blink-features=AutomationControlled",
	}
}

// runSession bundles the Playwright driver process and browser context/page.
type runSession struct {
	p    *pw.Playwright
	ctx  pw.BrowserContext
	page pw.Page
}

func (s *runSession) close() {
	if s == nil {
		return
	}
	if s.ctx != nil {
		_ = s.ctx.Close()
	}
	if s.p != nil {
		_ = s.p.Stop()
	}
}

func (d *Driver) launch(profileDir string) (*runSession, error) {
	if !d.Enabled {
		return nil, ErrBrowserUnavailable
	}
	if strings.TrimSpace(profileDir) == "" {
		return nil, errors.New("browser profile directory is empty")
	}
	if err := EnsureProfileDir(profileDir); err != nil {
		return nil, fmt.Errorf("browser profile dir: %w", err)
	}
	ro := &pw.RunOptions{}
	if d.DriverDirectory != "" {
		ro.DriverDirectory = d.DriverDirectory
	}
	p, err := pw.Run(ro)
	if err != nil {
		return nil, wrapLaunchError(err)
	}
	to := float64(d.timeout().Milliseconds())
	opts := pw.BrowserTypeLaunchPersistentContextOptions{
		Headless:        pw.Bool(d.Headless),
		Args:            chromiumArgs(),
		Timeout:         pw.Float(to),
		AcceptDownloads: pw.Bool(true),
		Viewport:        &pw.Size{Width: 1280, Height: 900},
		ExtraHttpHeaders: map[string]string{
			"User-Agent": "Mozilla/5.0 (X11; Linux x86_64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/131.0 Safari/537.36 Librarry/1.0",
		},
	}
	if d.Binary != "" {
		opts.ExecutablePath = pw.String(d.Binary)
	} else {
		opts.Channel = pw.String("chromium")
	}
	bctx, err := p.Chromium.LaunchPersistentContext(profileDir, opts)
	if err != nil {
		_ = p.Stop()
		return nil, wrapLaunchError(err)
	}
	bctx.SetDefaultTimeout(to)
	bctx.SetDefaultNavigationTimeout(to)
	if err := bctx.AddInitScript(pw.Script{Content: pw.String(XHRHookScript)}); err != nil {
		_ = bctx.Close()
		_ = p.Stop()
		return nil, fmt.Errorf("inject xhr hook: %w", err)
	}
	pages := bctx.Pages()
	var page pw.Page
	if len(pages) > 0 {
		page = pages[0]
	} else {
		page, err = bctx.NewPage()
		if err != nil {
			_ = bctx.Close()
			_ = p.Stop()
			return nil, wrapLaunchError(err)
		}
	}
	return &runSession{p: p, ctx: bctx, page: page}, nil
}

func wrapLaunchError(err error) error {
	if err == nil {
		return nil
	}
	msg := strings.ToLower(err.Error())
	for _, marker := range []string{
		"please install the driver",
		"executable doesn't exist",
		"executable does not exist",
		"headless_shell",
		"chromium",
		"browsertype.launch",
		"driver",
	} {
		if strings.Contains(msg, marker) {
			return fmt.Errorf("%w: %v", ErrBrowserUnavailable, err)
		}
	}
	return err
}

// AcquireLibby implements lending.Browser: it signs in to libbyapp.com with
// the card on a persistent profile and returns a session carrying the profile
// and library metadata (plus any chip identity found in local storage).
func (d *Driver) AcquireLibby(ctx context.Context, key string, cred *lending.Cred, profileDir string) (*lending.Session, error) {
	secrets := credSecretValues(cred)
	if !d.Enabled {
		return nil, ErrBrowserUnavailable
	}
	username, pin := "", ""
	if cred != nil {
		username = cred.Secret("username")
		pin = cred.Secret("pin")
	}
	if strings.TrimSpace(username) == "" || strings.TrimSpace(pin) == "" {
		return nil, scrubErr(&LoginFailedError{Reason: "missing card number or PIN for browser sign-in"}, secrets)
	}
	sess, err := d.launch(profileDir)
	if err != nil {
		return nil, scrubErr(err, secrets)
	}
	defer sess.close()
	deadline := time.Now().Add(d.timeout())
	if err := d.signInPage(ctx, sess.page, key, username, pin, deadline); err != nil {
		err = d.maybeScreenshot(err, sess.page, profileDir, credLabel(cred))
		return nil, scrubErr(err, secrets)
	}
	identity, chip, cardID := ExtractSessionState(d.localStorage(sess.page))
	out := &lending.Session{
		Source: kindName, Identity: identity, Chip: chip, CardID: cardID,
		Extra: map[string]any{
			"profile_dir": profileDir,
			"library_key": key,
			"cred_id":     credIDString(cred),
		},
	}
	if cred != nil {
		if wid := cred.SettingInt("website_id", 0); wid > 0 {
			out.WebsiteID = int64(wid)
		}
		if ils := cred.Setting("ils"); ils != "" {
			out.ILS = ils
		}
	}
	return out, nil
}

const kindName = "libby_card"

// DownloadLibbyACSM implements lending.Browser. It runs the shelf → loan tile
// → Read With → Other Options → EPUB flow, captures the fulfil href from the
// injected XHR hook, closes the browser, and fetches the .acsm with plain HTTP.
func (d *Driver) DownloadLibbyACSM(ctx context.Context, sess *lending.Session, titleID string) ([]byte, error) {
	profileDir, key, username, pin, label := d.sessionContext(sess)
	return d.downloadACSM(ctx, profileDir, key, username, pin, label, titleID)
}

// DownloadLibbyACSMCred implements lending.LibbyCredBrowser. libby.Download
// calls it when it has the credential so the driver can sign in if the
// persistent profile is not yet logged in to libbyapp.com.
func (d *Driver) DownloadLibbyACSMCred(ctx context.Context, sess *lending.Session, titleID string, cred *lending.Cred, profileDir string) ([]byte, error) {
	secrets := credSecretValues(cred)
	if !d.Enabled {
		return nil, ErrBrowserUnavailable
	}
	key := ""
	username, pin := "", ""
	label := credLabel(cred)
	if cred != nil {
		key = cred.Setting("library_key")
		username = cred.Secret("username")
		pin = cred.Secret("pin")
	}
	if strings.TrimSpace(profileDir) == "" {
		profileDir = d.profileDirFor(sess, credIDString(cred))
	}
	data, err := d.downloadFlow(ctx, profileDir, key, username, pin, label, titleID)
	if err != nil {
		return nil, scrubErr(err, secrets)
	}
	return data, nil
}

func (d *Driver) sessionContext(sess *lending.Session) (profileDir, key, username, pin, label string) {
	label = "session"
	if sess == nil {
		return "", "", "", "", label
	}
	if sess.Extra != nil {
		profileDir = extraString(sess.Extra, "profile_dir")
		key = extraString(sess.Extra, "library_key")
		username = extraString(sess.Extra, "username")
		pin = extraString(sess.Extra, "pin")
		if id := extraString(sess.Extra, "cred_id"); id != "" {
			label = id
		}
	}
	if profileDir == "" {
		profileDir = d.profileDirFor(sess, label)
	}
	return profileDir, key, username, pin, label
}

func (d *Driver) profileDirFor(sess *lending.Session, label string) string {
	id := label
	if id == "" || id == "session" {
		if sess != nil && sess.CardID != "" {
			id = sess.CardID
		} else {
			id = "session"
		}
	}
	if base := strings.TrimSpace(d.ProfileDir); base != "" {
		return filepath.Join(base, "libby-"+id)
	}
	return filepath.Join(os.TempDir(), "librarry-libby-"+id)
}

func (d *Driver) downloadACSM(ctx context.Context, profileDir, key, username, pin, label, titleID string) ([]byte, error) {
	if strings.TrimSpace(titleID) == "" {
		return nil, errors.New("browser download: missing title id")
	}
	sess, err := d.launch(profileDir)
	if err != nil {
		return nil, err
	}
	page := sess.page
	deadline := time.Now().Add(d.timeout())
	href, ferr := d.downloadFlowPage(ctx, page, key, username, pin, titleID, deadline)
	if ferr != nil {
		ferr = d.maybeScreenshot(ferr, page, profileDir, label)
		sess.close()
		return nil, ferr
	}
	// Close the browser before touching the single-use signed href.
	sess.close()
	return d.fetchHref(ctx, href)
}

func (d *Driver) downloadFlow(ctx context.Context, profileDir, key, username, pin, label, titleID string) ([]byte, error) {
	if strings.TrimSpace(titleID) == "" {
		return nil, errors.New("browser download: missing title id")
	}
	sess, err := d.launch(profileDir)
	if err != nil {
		return nil, err
	}
	page := sess.page
	deadline := time.Now().Add(d.timeout())
	href, ferr := d.downloadFlowPage(ctx, page, key, username, pin, titleID, deadline)
	if ferr != nil {
		ferr = d.maybeScreenshot(ferr, page, profileDir, label)
		sess.close()
		return nil, ferr
	}
	sess.close()
	return d.fetchHref(ctx, href)
}

// ---- page helpers ----

func (d *Driver) gotoPage(ctx context.Context, page pw.Page, rawURL string, deadline time.Time) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	to := remainingMillis(deadline, d.timeout())
	if to <= 0 {
		return errors.New("browser navigation timed out")
	}
	_, err := page.Goto(rawURL, pw.PageGotoOptions{
		WaitUntil: pw.WaitUntilStateDomcontentloaded,
		Timeout:   pw.Float(to),
	})
	if err != nil {
		return err
	}
	return d.checkBlocked(page)
}

func (d *Driver) checkBlocked(page pw.Page) error {
	text, html, curURL := readPage(page)
	return ClassifyBlocked(text+" "+html, curURL)
}

func readPage(page pw.Page) (text, html, curURL string) {
	v, err := page.Evaluate(`() => ({
		text: document.body ? (document.body.innerText || '') : '',
		html: document.body ? (document.body.innerHTML || '') : '',
		url: location.href || ''
	})`)
	if err != nil {
		return "", "", page.URL()
	}
	m, ok := v.(map[string]any)
	if !ok {
		return "", "", page.URL()
	}
	return asStr(m["text"]), asStr(m["html"]), asStr(m["url"])
}

func (d *Driver) localStorage(page pw.Page) map[string]string {
	out := map[string]string{}
	v, err := page.Evaluate(`() => {
		const o = {};
		try {
			for (let i = 0; i < window.localStorage.length; i++) {
				const k = window.localStorage.key(i);
				o[k] = window.localStorage.getItem(k) || '';
			}
		} catch (e) {}
		return o;
	}`)
	if err != nil {
		return out
	}
	if m, ok := v.(map[string]any); ok {
		for k, val := range m {
			out[k] = asStr(val)
		}
	}
	return out
}

func (d *Driver) waitState(ctx context.Context, page pw.Page, deadline time.Time) (SignedInState, error) {
	for {
		if err := ctx.Err(); err != nil {
			return SignInUnknown, err
		}
		if err := d.checkBlocked(page); err != nil {
			return SignInUnknown, err
		}
		text, _, _ := readPage(page)
		st := DetectSignIn(text)
		if st == SignInDone || st == SignInRequired {
			return st, nil
		}
		if time.Now().After(deadline) {
			return SignInUnknown, nil
		}
		time.Sleep(150 * time.Millisecond)
	}
}

// signInPage implements the spec's sign-in flow:
// /library/{key} → (not signed in) Sign In With My Card → card number + PIN
// → Next → Sign In → Skip Kindle.
func (d *Driver) signInPage(ctx context.Context, page pw.Page, key, username, pin string, deadline time.Time) error {
	rawURL := strings.TrimRight(LibbyBaseURL, "/") + "/library/" + url.PathEscape(strings.TrimSpace(key))
	if err := d.gotoPage(ctx, page, rawURL, deadline); err != nil {
		return err
	}
	state, err := d.waitState(ctx, page, deadline)
	if err != nil {
		return err
	}
	if state == SignInDone {
		d.skipKindle(ctx, page)
		return nil
	}
	// Click "Sign In With My Card" if present (signed-out landing page).
	if _, cerr := d.clickLabels(ctx, page, []string{"Sign In With My Card"}, minDuration(deadline, 8*time.Second)); cerr == nil {
		// fall through to member form
	}
	if err := d.checkBlocked(page); err != nil {
		return err
	}
	cardLoc, cerr := d.waitAny(ctx, page, cardNumberSelectors(), minTime(deadline, 15*time.Second))
	if cerr != nil {
		if berr := d.checkBlocked(page); berr != nil {
			return berr
		}
		// A library chooser may appear after "Sign In With My Card"; if the card
		// form is still missing, try clicking the first sign-in/member option.
		if _, ok := d.clickLabels(ctx, page, []string{"Sign In"}, minDuration(deadline, 4*time.Second)); ok == nil {
			cardLoc, cerr = d.waitAny(ctx, page, cardNumberSelectors(), minTime(deadline, 10*time.Second))
		}
		if cerr != nil {
			return &LoginFailedError{Reason: "sign-in form not found on libbyapp.com"}
		}
	}
	if err := cardLoc.Fill(strings.TrimSpace(username), pw.LocatorFillOptions{Timeout: pw.Float(remainingMillis(deadline, d.timeout()))}); err != nil {
		return fmt.Errorf("fill card number: %w", err)
	}
	if err := d.checkBlocked(page); err != nil {
		return err
	}
	pinLoc, perr := d.waitAny(ctx, page, pinSelectors(), minTime(deadline, 1200*time.Millisecond))
	if perr != nil {
		// Fill the card number then click Next to reveal the PIN step.
		if _, ok := d.clickLabels(ctx, page, []string{"Next"}, minTime(deadline, 6*time.Second)); ok != nil {
			return fmt.Errorf("advance to PIN step: %w", ok)
		}
		pinLoc, perr = d.waitAny(ctx, page, pinSelectors(), minTime(deadline, 10*time.Second))
		if perr != nil {
			return &LoginFailedError{Reason: "PIN field not found on libbyapp.com"}
		}
	}
	if err := pinLoc.Fill(strings.TrimSpace(pin), pw.LocatorFillOptions{Timeout: pw.Float(remainingMillis(deadline, d.timeout()))}); err != nil {
		return fmt.Errorf("fill PIN: %w", err)
	}
	if err := d.checkBlocked(page); err != nil {
		return err
	}
	if _, err := d.clickLabels(ctx, page, []string{"Sign In", "Log In", "Next"}, minTime(deadline, 8*time.Second)); err != nil {
		// Try pressing Enter in the PIN field as a fallback submit.
		_ = pinLoc.Press("Enter", pw.LocatorPressOptions{Timeout: pw.Float(remainingMillis(deadline, d.timeout()))})
	}
	// Wait for the signed-in state, captcha, off-host redirect, or rejection.
	if err := d.waitForSignIn(ctx, page, deadline); err != nil {
		return err
	}
	d.skipKindle(ctx, page)
	return nil
}

func (d *Driver) waitForSignIn(ctx context.Context, page pw.Page, deadline time.Time) error {
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		if err := d.checkBlocked(page); err != nil {
			return err
		}
		text, html, _ := readPage(page)
		if DetectSignIn(text) == SignInDone {
			return nil
		}
		lower := NormalizeText(text)
		for _, marker := range []string{
			"incorrect", "invalid card", "invalid pin", "not recognized", "try again",
			"could not sign in", "unable to sign in",
		} {
			if strings.Contains(lower, marker) {
				return &LoginFailedError{Reason: "library rejected the card or PIN"}
			}
		}
		if IsCaptchaText(text + " " + html) {
			return ClassifyBlocked(text+" "+html, page.URL())
		}
		if time.Now().After(deadline) {
			return &LoginFailedError{Reason: "sign-in did not complete on libbyapp.com"}
		}
		time.Sleep(250 * time.Millisecond)
	}
}

func (d *Driver) skipKindle(ctx context.Context, page pw.Page) {
	if err := ctx.Err(); err != nil {
		return
	}
	_, _ = d.clickLabels(ctx, page, []string{"Skip Kindle", "Skip for Now"}, time.Now().Add(1500*time.Millisecond))
}

// downloadFlowPage runs the shelf → loan tile → Read With → Other Options →
// EPUB → XHR fulfil capture flow and returns the signed fulfil href.
func (d *Driver) downloadFlowPage(ctx context.Context, page pw.Page, key, username, pin, titleID string, deadline time.Time) (string, error) {
	// Open the library page first (or the shelf directly if the key is unknown)
	// so a persisted profile is recognized as signed in.
	if strings.TrimSpace(key) != "" {
		rawURL := strings.TrimRight(LibbyBaseURL, "/") + "/library/" + url.PathEscape(strings.TrimSpace(key))
		if err := d.gotoPage(ctx, page, rawURL, deadline); err != nil {
			return "", err
		}
	} else {
		if err := d.gotoPage(ctx, page, strings.TrimRight(LibbyBaseURL, "/")+"/shelf", deadline); err != nil {
			return "", err
		}
	}
	state, err := d.waitState(ctx, page, deadline)
	if err != nil {
		return "", err
	}
	if state != SignInDone {
		if strings.TrimSpace(username) == "" || strings.TrimSpace(pin) == "" {
			return "", &LoginFailedError{Reason: "browser profile is not signed in to libbyapp.com"}
		}
		if strings.TrimSpace(key) == "" {
			return "", &LoginFailedError{Reason: "library key missing for browser sign-in"}
		}
		if err := d.signInPage(ctx, page, key, username, pin, deadline); err != nil {
			return "", err
		}
	}
	// Go to the shelf and find the loan tile for titleID.
	if err := d.gotoPage(ctx, page, strings.TrimRight(LibbyBaseURL, "/")+"/shelf", deadline); err != nil {
		return "", err
	}
	if err := d.checkBlocked(page); err != nil {
		return "", err
	}
	tileSelectors := titleTileSelectors(titleID)
	tile, terr := d.waitAny(ctx, page, tileSelectors, minTime(deadline, 15*time.Second))
	if terr != nil {
		// Some shelf layouts expose the loan as a button/card carrying the title
		// id in a data attribute on a child; try a JS lookup for any element
		// whose attributes include the title id.
		if sel := d.findTitleElementViaJS(page, titleID); sel != "" {
			tile = page.Locator(sel).First()
		}
		if tile == nil {
			if berr := d.checkBlocked(page); berr != nil {
				return "", berr
			}
			return "", &LoginFailedError{Reason: "loan tile for title " + titleID + " not found on the Libby shelf"}
		}
	}
	if err := tile.Click(pw.LocatorClickOptions{Timeout: pw.Float(remainingMillis(deadline, d.timeout()))}); err != nil {
		return "", fmt.Errorf("open loan tile: %w", err)
	}
	if err := d.checkBlocked(page); err != nil {
		return "", err
	}
	// Title page / loan actions: Read With… → Other Options… → EPUB.
	if _, err := d.clickLabels(ctx, page, []string{"Read With...", "Read With", "Read"}, minTime(deadline, 15*time.Second)); err != nil {
		// Already-open actions sheet may show "Other Options..." directly; keep going
		// only if that label is present.
		if _, ok := d.clickLabels(ctx, page, []string{"Other Options...", "Other Options"}, minTime(deadline, 3*time.Second)); ok != nil {
			return "", fmt.Errorf("Read With action: %w", err)
		}
	}
	if _, err := d.clickLabels(ctx, page, []string{"Other Options...", "Other Options"}, minTime(deadline, 10*time.Second)); err != nil {
		// Some layouts list EPUB directly after Read With.
		if _, ok := d.clickLabels(ctx, page, []string{"EPUB", "Download EPUB"}, minTime(deadline, 3*time.Second)); ok != nil {
			return "", fmt.Errorf("Other Options action: %w", err)
		}
	}
	if err := d.checkBlocked(page); err != nil {
		return "", err
	}
	if _, err := d.clickLabels(ctx, page, []string{"EPUB", "Download EPUB"}, minTime(deadline, 12*time.Second)); err != nil {
		return "", fmt.Errorf("EPUB action: %w", err)
	}
	// Poll the injected XHR hook for the fulfil response.
	for {
		if err := ctx.Err(); err != nil {
			return "", err
		}
		raw, rerr := d.readDL(page)
		if rerr == nil {
			if href, ok := FulfillHrefFromDL(raw); ok {
				return href, nil
			}
		}
		if time.Now().After(deadline) {
			if berr := d.checkBlocked(page); berr != nil {
				return "", berr
			}
			return "", &LoginFailedError{Reason: "fulfil response not captured for title " + titleID}
		}
		time.Sleep(200 * time.Millisecond)
	}
}

func (d *Driver) readDL(page pw.Page) (string, error) {
	v, err := page.Evaluate(`() => JSON.stringify(window.__dl || [])`)
	if err != nil {
		return "", err
	}
	return asStr(v), nil
}

func (d *Driver) findTitleElementViaJS(page pw.Page, titleID string) string {
	// Find a anchor/button/div whose attributes mention the title id and whose
	// class suggests a shelf tile, returning a unique CSS selector data hook.
	v, err := page.Evaluate(`(titleID) => {
		const all = Array.from(document.querySelectorAll('a,button,[role="link"],[data-title-id],[href]'));
		for (const el of all) {
			const attrs = (el.getAttribute('href') || '') + ' ' + (el.getAttribute('data-title-id') || '') + ' ' + (el.id || '') + ' ' + (el.className || '');
			if (attrs.includes(titleID)) {
				el.setAttribute('data-librarry-tile', titleID);
				return '[data-librarry-tile="' + titleID + '"]';
			}
		}
		return '';
	}`, titleID)
	if err != nil {
		return ""
	}
	return asStr(v)
}

func (d *Driver) clickLabels(ctx context.Context, page pw.Page, labels []string, deadline time.Time) (pw.Locator, error) {
	selectors := labelSelectors(labels)
	loc, err := d.waitAny(ctx, page, selectors, deadline)
	if err != nil {
		return nil, err
	}
	to := remainingMillis(deadline, d.timeout())
	if err := loc.Click(pw.LocatorClickOptions{Timeout: pw.Float(to)}); err != nil {
		return loc, err
	}
	return loc, nil
}

func (d *Driver) waitAny(ctx context.Context, page pw.Page, selectors []string, deadline time.Time) (pw.Locator, error) {
	for {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if loc := firstVisible(page, selectors); loc != nil {
			return loc, nil
		}
		if time.Now().After(deadline) {
			return nil, fmt.Errorf("timeout waiting for %s", strings.Join(selectors, " | "))
		}
		time.Sleep(120 * time.Millisecond)
	}
}

func firstVisible(page pw.Page, selectors []string) pw.Locator {
	frames := page.Frames()
	if len(frames) == 0 {
		frames = []pw.Frame{page.MainFrame()}
	}
	for _, fr := range frames {
		for _, sel := range selectors {
			loc := fr.Locator(sel).First()
			n, err := loc.Count()
			if err != nil || n == 0 {
				continue
			}
			if vis, err := loc.IsVisible(); err == nil && vis {
				return loc
			}
		}
	}
	// Fallback to the main page locator namespace.
	for _, sel := range selectors {
		loc := page.Locator(sel).First()
		n, err := loc.Count()
		if err != nil || n == 0 {
			continue
		}
		if vis, err := loc.IsVisible(); err == nil && vis {
			return loc
		}
	}
	return nil
}

// ---- selectors ----

func cardNumberSelectors() []string {
	return []string{
		`input[placeholder="card number" i]`,
		`input[placeholder*="card number" i]`,
		`input[placeholder*="card" i]`,
		`input[name="cardNumber" i]`,
		`input[name*="card" i]`,
		`input[id*="card" i]`,
	}
}

func pinSelectors() []string {
	return []string{
		`input[placeholder="PIN" i]`,
		`input[placeholder*="pin" i]`,
		`input[type="password"]`,
		`input[name="pin" i]`,
		`input[id*="pin" i]`,
	}
}

func titleTileSelectors(titleID string) []string {
	id := escapeCSSString(titleID)
	return []string{
		fmt.Sprintf(`a[href*="%s"]`, id),
		fmt.Sprintf(`[data-title-id="%s"]`, id),
		fmt.Sprintf(`[data-titleid="%s"]`, id),
		fmt.Sprintf(`[data-testid*="%s"]`, id),
		fmt.Sprintf(`[id*="%s"]`, id),
	}
}

func labelSelectors(labels []string) []string {
	var out []string
	for _, l := range labels {
		q := strings.ReplaceAll(l, `"`, `\"`)
		out = append(out,
			`button:has-text("`+q+`")`,
			`[role="button"]:has-text("`+q+`")`,
			`a:has-text("`+q+`")`,
			`input[type="submit"][value="`+q+`" i]`,
			`text="`+q+`"`,
		)
	}
	return out
}

func escapeCSSString(s string) string {
	return strings.ReplaceAll(strings.ReplaceAll(s, `\`, `\\`), `"`, `\"`)
}

// ---- fetch / diagnostics / misc ----

func (d *Driver) fetchHref(ctx context.Context, href string) ([]byte, error) {
	u, err := url.Parse(href)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") {
		return nil, errors.New("fulfil href is not an HTTP URL")
	}
	client := d.HTTPClient
	if client == nil {
		client = &http.Client{Timeout: 60 * time.Second}
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, href, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", "Librarry/1.0 (librarry)")
	req.Header.Set("Accept", "application/vnd.adobe.adept+xml, application/xml;q=0.9, */*;q=0.8")
	resp, err := client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("fetch acsm: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("fetch acsm: HTTP %d", resp.StatusCode)
	}
	data, err := readLimited(resp, maxACSMResponseBytes)
	if err != nil {
		return nil, fmt.Errorf("fetch acsm: %w", err)
	}
	if len(data) == 0 {
		return nil, errors.New("fetch acsm: empty response")
	}
	lower := strings.ToLower(strings.TrimSpace(string(data)))
	if strings.HasPrefix(lower, "<!doctype html") || strings.HasPrefix(lower, "<html") {
		return nil, errors.New("fetch acsm: server returned HTML instead of an .acsm")
	}
	return data, nil
}

func readLimited(resp *http.Response, max int64) ([]byte, error) {
	body, err := ioReadAllLimit(resp, max)
	return body, err
}

func (d *Driver) maybeScreenshot(err error, page pw.Page, profileDir, label string) error {
	if err == nil || page == nil {
		return err
	}
	diag := DiagnosticsPath(profileDir, label, d.now())
	png, serr := page.Screenshot(pw.PageScreenshotOptions{
		Type:     pw.ScreenshotTypePng,
		FullPage: pw.Bool(true),
		Timeout:  pw.Float(5000),
	})
	if serr != nil || len(png) == 0 {
		return err
	}
	if merr := os.MkdirAll(filepath.Dir(diag), 0o700); merr != nil {
		return err
	}
	if werr := os.WriteFile(diag, png, 0o600); werr != nil {
		return err
	}
	return fmt.Errorf("%w (diagnostics screenshot: %s)", err, diag)
}

func scrubErr(err error, secrets []string) error {
	if err == nil {
		return nil
	}
	msg := ScrubSecrets(err.Error(), secrets...)
	if msg == err.Error() {
		return err
	}
	return &scrubbedError{msg: msg, err: err}
}

type scrubbedError struct {
	msg string
	err error
}

func (e *scrubbedError) Error() string { return e.msg }
func (e *scrubbedError) Unwrap() error { return e.err }

func credSecretValues(cred *lending.Cred) []string {
	if cred == nil {
		return nil
	}
	out := make([]string, 0, len(cred.Secrets))
	for _, v := range cred.Secrets {
		out = append(out, asStr(v))
	}
	return out
}

func credLabel(cred *lending.Cred) string {
	if cred == nil || cred.ID <= 0 {
		return "session"
	}
	return fmt.Sprintf("%d", cred.ID)
}

func credIDString(cred *lending.Cred) string {
	if cred == nil || cred.ID <= 0 {
		return ""
	}
	return fmt.Sprintf("%d", cred.ID)
}

func extraString(m map[string]any, key string) string {
	if m == nil {
		return ""
	}
	return strings.TrimSpace(asStr(m[key]))
}

func asStr(v any) string {
	switch t := v.(type) {
	case nil:
		return ""
	case string:
		return t
	case json.Number:
		return t.String()
	case float64:
		if t == float64(int64(t)) {
			return fmt.Sprintf("%d", int64(t))
		}
		return fmt.Sprintf("%v", t)
	default:
		b, _ := json.Marshal(v)
		return string(b)
	}
}

func remainingMillis(deadline time.Time, max time.Duration) float64 {
	rem := time.Until(deadline)
	if rem <= 0 {
		return 1
	}
	if max > 0 && rem > max {
		rem = max
	}
	ms := rem.Milliseconds()
	if ms < 1 {
		ms = 1
	}
	return float64(ms)
}

func minDuration(deadline time.Time, max time.Duration) time.Time {
	t := time.Now().Add(max)
	if t.After(deadline) {
		return deadline
	}
	return t
}

func minTime(deadline time.Time, d time.Duration) time.Time {
	return minDuration(deadline, d)
}

// ioReadAllLimit reads at most max bytes from resp regardless of Content-Length.
func ioReadAllLimit(resp *http.Response, max int64) ([]byte, error) {
	if max <= 0 {
		max = maxACSMResponseBytes
	}
	limited := &io.LimitedReader{R: resp.Body, N: max + 1}
	data, err := io.ReadAll(limited)
	if err != nil {
		return nil, err
	}
	if int64(len(data)) > max {
		return nil, fmt.Errorf("response exceeds %d bytes", max)
	}
	return data, nil
}
