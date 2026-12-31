// Package browser implements the headless-browser fallback for Libby card
// sign-in and ACSM fulfilment (docs/PHASE3B-SPEC.md §2.3/§2.8). The production
// driver is Playwright (chromium via playwright-go); Stub stays for tests and
// for the disabled/missing-browser path.
package browser

import (
	"context"
	"errors"

	"github.com/Cameron356/librarry/internal/lending"
)

// ErrBrowserUnavailable is returned when no headless browser is available
// (disabled, or the Playwright driver/browser is not installed). Callers get a
// clean login_failed fallback error instead of a crash.
var ErrBrowserUnavailable = errors.New("lending browser fallback unavailable (headless driver not installed)")

// Stub is the fallback Browser: it never launches a browser and reports
// ErrBrowserUnavailable. It is used when lending.browser_enabled is false or
// as an injected fake in tests.
type Stub struct {
	// Enabled mirrors lending.browser_enabled.
	Enabled bool
	// Binary is lending.browser_binary (system chromium/chrome path).
	Binary string
	// ProfileDir is lending.browser_profile_dir.
	ProfileDir string
	// Headless mirrors lending.browser_headless.
	Headless bool
	// TimeoutSeconds mirrors lending.browser_timeout_seconds.
	TimeoutSeconds int
}

// AcquireLibby implements lending.Browser.
func (s *Stub) AcquireLibby(ctx context.Context, key string, cred *lending.Cred, profileDir string) (*lending.Session, error) {
	if !s.Enabled {
		return nil, ErrBrowserUnavailable
	}
	return nil, ErrBrowserUnavailable
}

// DownloadLibbyACSM implements lending.Browser.
func (s *Stub) DownloadLibbyACSM(ctx context.Context, sess *lending.Session, titleID string) ([]byte, error) {
	if !s.Enabled {
		return nil, ErrBrowserUnavailable
	}
	return nil, ErrBrowserUnavailable
}

// New returns the browser configured from settings values: the real Playwright
// driver when enabled, otherwise the stub. Both implement lending.Browser.
func New(enabled bool, binary, profileDir string, headless bool, timeoutSeconds int) lending.Browser {
	if !enabled {
		return &Stub{Enabled: false, Binary: binary, ProfileDir: profileDir, Headless: headless, TimeoutSeconds: timeoutSeconds}
	}
	return NewDriver(binary, profileDir, headless, timeoutSeconds)
}

// NewStub returns the stub configured from settings values (used by tests and
// the disabled path).
func NewStub(enabled bool, binary, profileDir string, headless bool, timeoutSeconds int) *Stub {
	return &Stub{Enabled: enabled, Binary: binary, ProfileDir: profileDir, Headless: headless, TimeoutSeconds: timeoutSeconds}
}
