// Package browser defines the headless-browser fallback for Libby card
// sign-in and ACSM fulfilment. The production driver (rod + Chromium) is a
// follow-on; this pass ships the documented interface plus a stub driver that
// reports ErrBrowserUnavailable, so the HTTP path and the fallback contract can
// be exercised with an injected fake in tests.
package browser

import (
	"context"
	"errors"

	"github.com/Cameron356/librarry/internal/lending"
)

// ErrBrowserUnavailable is returned when no headless browser is available.
var ErrBrowserUnavailable = errors.New("lending browser fallback unavailable (headless driver not installed)")

// Stub is the default Browser: it never launches a browser and reports
// ErrBrowserUnavailable. Production wiring for rod lives behind the same
// lending.Browser interface.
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

// New returns the stub configured from settings values.
func New(enabled bool, binary, profileDir string, headless bool, timeoutSeconds int) *Stub {
	return &Stub{Enabled: enabled, Binary: binary, ProfileDir: profileDir, Headless: headless, TimeoutSeconds: timeoutSeconds}
}
