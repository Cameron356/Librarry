package api

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/Cameron356/librarry/internal/indexers"
	"github.com/Cameron356/librarry/internal/ingest"
	"github.com/Cameron356/librarry/internal/lending"
	"github.com/Cameron356/librarry/internal/lending/acsm"
	"github.com/Cameron356/librarry/internal/lending/browser"
	"github.com/Cameron356/librarry/internal/lending/lcp"
	"github.com/Cameron356/librarry/internal/store"
)

// lendingEnv builds the lending.Env for API-initiated tests and actions.
func (s *Server) lendingEnv() *lending.Env {
	cfg := s.Cfg
	home := "."
	if cfg != nil && cfg.Home != "" {
		home = cfg.Home
	}
	env := &lending.Env{
		DB: s.DB, Cfg: cfg, Box: s.Box, HTTP: s.HTTPClient,
		Now: s.now, WorkDir: filepath.Join(home, "work", "loans"),
	}
	ctx := context.Background()
	env.Ingest = func(item map[string]any, localFile string, state map[string]any, log func(string)) (map[string]any, error) {
		wait := 240
		if s.DB != nil {
			wait = s.DB.SettingInt(ctx, "loans.ingest_wait_seconds", 240)
		}
		return ingest.IngestItemWait(item, localFile, state, log, wait)
	}
	mode := "inbox"
	localDir, helperURL, lcpCmd := "", "", ""
	if s.DB != nil {
		mode = s.DB.SettingString(ctx, "loans.acsm_mode", "inbox")
		localDir = s.DB.SettingString(ctx, "loans.acsm_local_dir", "")
		helperURL = s.DB.SettingString(ctx, "loans.acsm_helper_url", "")
		lcpCmd = s.DB.SettingString(ctx, "lending.lcp_cmd", "")
	}
	env.ACSM = acsm.New(env, mode, localDir, helperURL)
	env.LCP = lcp.New(cfg, lcpCmd)
	env.Browser = browser.New(true, "", "", true, 90)
	return env
}

// defaultLendingTester is the production lending.Tester: it builds the
// provider for the credential kind and runs its Test, delegating legacy kinds
// to the existing phase-2 test behaviour.
type defaultLendingTester struct{ s *Server }

func (t defaultLendingTester) TestCredential(ctx context.Context, cred *lending.Cred) lending.TestResult {
	env := t.s.lendingEnv()
	p, err := lending.Build(env, cred)
	if err != nil {
		return lending.TestResult{OK: false, Status: "unsupported", Message: "adapter available from phase 3b"}
	}
	return p.Test(ctx, cred)
}

// testCredentialResult runs a credential test via the injectable Tester when
// set, defaulting to defaultLendingTester. Returns the provider TestResult.
func (s *Server) testCredentialResult(ctx context.Context, c *store.Credential, cred *lending.Cred) lending.TestResult {
	tester := s.Lending
	if tester == nil {
		tester = defaultLendingTester{s: s}
	}
	return tester.TestCredential(ctx, cred)
}

// zlibPhoneGateTest delegates zlib_phone credential tests to the indexer
// adapter's Gate (the phone path is an indexer adapter, not a provider).
func (s *Server) zlibPhoneGateTest(ctx context.Context) lending.TestResult {
	list, err := s.DB.ListIndexers(ctx)
	if err != nil {
		return lending.TestResult{OK: false, Status: "error", Message: err.Error()}
	}
	var row *store.Indexer
	for i := range list {
		if list[i].Kind == "zlib_phone" {
			row = &list[i]
			break
		}
	}
	if row == nil {
		return lending.TestResult{OK: false, Status: "error", Message: "zlib_phone indexer not configured"}
	}
	adapter, berr := indexers.BuildWithDB(row, s.Cfg, s.DB)
	if berr != nil {
		return lending.TestResult{OK: false, Status: "error", Message: berr.Error()}
	}
	g, ok := adapter.(indexers.Gater)
	if !ok {
		return lending.TestResult{OK: false, Status: "error", Message: "zlib_phone adapter has no gate"}
	}
	res := g.Gate(ctx)
	if res.OK {
		return lending.TestResult{OK: true, Status: "ok", Message: res.Reason, Details: res.Details}
	}
	return lending.TestResult{OK: false, Status: "error", Message: res.Reason, Details: res.Details}
}

// encodeSecretMap encrypts the canonical (sorted-key) secret map.
func (s *Server) encodeSecretMap(c *store.Credential, kind string, settings, secrets map[string]any) error {
	if len(secrets) == 0 {
		c.SecretEnc = nil
		c.SecretFields = "[]"
		c.SecretMask = ""
		return nil
	}
	if s.Box == nil {
		return fmt.Errorf("secret key unavailable")
	}
	blob, err := s.Box.EncryptJSON(secrets)
	if err != nil {
		return err
	}
	keys := make([]string, 0, len(secrets))
	for k := range secrets {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	fieldsJSON, _ := json.Marshal(keys)
	c.SecretEnc = blob
	c.SecretFields = string(fieldsJSON)
	c.SecretMask = lending.MaskValue(kind, settings, secrets)
	return nil
}

type secretParse struct {
	secrets map[string]any
	present bool
	clear   bool
	err     error
}

func parseSecretRaw(raw json.RawMessage) secretParse {
	out := secretParse{secrets: map[string]any{}}
	if raw == nil {
		return out
	}
	trimmed := strings.TrimSpace(string(raw))
	if trimmed == "" {
		return out
	}
	out.present = true
	if trimmed == "null" {
		out.clear = true
		return out
	}
	var m map[string]any
	if err := json.Unmarshal(raw, &m); err != nil {
		out.err = fmt.Errorf("secret must be an object or null")
		return out
	}
	out.secrets = m
	return out
}

func (s *Server) storedSecrets(c *store.Credential) map[string]any {
	out := map[string]any{}
	if len(c.SecretEnc) == 0 || s.Box == nil {
		return out
	}
	if err := s.Box.DecryptJSON(c.SecretEnc, &out); err != nil {
		return map[string]any{}
	}
	return out
}

func (s *Server) storedSettings(c *store.Credential) map[string]any {
	out := map[string]any{}
	if c.Settings != "" {
		_ = json.Unmarshal([]byte(c.Settings), &out)
	}
	return out
}

func existingSecretKeys(c *store.Credential) []string {
	return decodeStringList(c.SecretFields)
}

func writeFieldErrors(w http.ResponseWriter, r *http.Request, errs []lending.FieldError) {
	writeError(w, r, http.StatusUnprocessableEntity, "validation_failed",
		"credential validation failed", map[string]any{"fields": errs})
}

// mergeSecrets produces the effective secret map for a write: omitted/empty
// keeps stored secrets, null clears, object merges.
func mergeSecrets(existing map[string]any, parsed secretParse, kindChanged bool) map[string]any {
	out := map[string]any{}
	if !parsed.clear && !kindChanged {
		for k, v := range existing {
			out[k] = v
		}
	}
	if parsed.present && !parsed.clear {
		for k, v := range parsed.secrets {
			out[k] = v
		}
	}
	if parsed.clear {
		return map[string]any{}
	}
	// remove empty-string secret values so required checks fire cleanly
	for k, v := range out {
		if str, ok := v.(string); ok && strings.TrimSpace(str) == "" {
			delete(out, k)
		}
	}
	return out
}

// validateAndWrite applies schema validation + encryption to a credential row.
// It returns field errors (422) or an internal error.
func (s *Server) validateAndWrite(c *store.Credential, kind string, settings, secrets map[string]any, existingSecretKeys []string, secretChanged bool) ([]lending.FieldError, error) {
	errs := lending.ValidateCredential(kind, settings, secrets, existingSecretKeys)
	if len(errs) > 0 {
		return errs, nil
	}
	raw, _ := json.Marshal(settings)
	c.Settings = string(raw)
	if secretChanged {
		if err := s.encodeSecretMap(c, kind, settings, secrets); err != nil {
			return nil, err
		}
		c.Status = "unknown"
		c.StatusMessage = ""
	} else if c.SecretMask == "" || c.Kind != kind {
		// Recompute mask on kind/settings changes without touching the blob.
		c.SecretMask = lending.MaskValue(kind, settings, secrets)
	}
	return nil, nil
}

// jsonNumberSafe converts float64 whole numbers to int64 for cleaner storage.
func jsonNumberSafe(v any) any {
	switch t := v.(type) {
	case float64:
		if t == float64(int64(t)) {
			return int64(t)
		}
	case map[string]any:
		for k, x := range t {
			t[k] = jsonNumberSafe(x)
		}
	}
	return v
}

var _ = time.Now
var _ = context.Background
