package indexers

import (
	"context"
	"encoding/json"
	"fmt"
	"os/exec"
	"strings"
	"sync"
	"time"

	"github.com/Cameron356/librarry/internal/config"
	"github.com/Cameron356/librarry/internal/store"
)

// phoneMu serialises phone operations (adb / CDP) across the process.
var phoneMu sync.Mutex

type zlibIndexer struct {
	row   *store.Indexer
	cfg   *config.Settings
	db    *store.DB
	extra map[string]any
}

func newZlibIndexer(row *store.Indexer, cfg *config.Settings, db *store.DB) *zlibIndexer {
	return &zlibIndexer{row: row, cfg: cfg, db: db, extra: rowExtra(row)}
}

func (z *zlibIndexer) Kind() string     { return "zlib_phone" }
func (z *zlibIndexer) Name() string     { return z.row.Name }
func (z *zlibIndexer) IndexerID() int64 { return z.row.ID }

func (z *zlibIndexer) Capabilities(ctx context.Context) (Capabilities, error) {
	return Capabilities{
		Search:       false, // no standalone search in phase 3 (grab-only fallback)
		BookSearch:   false,
		TVSearch:     false,
		Categories:   []Category{{ID: 7000, Name: "Books"}, {ID: 7020, Name: "EBook"}},
		DefaultLimit: 25,
		MaxLimit:     100,
		Protocol:     "http",
	}, nil
}

func (z *zlibIndexer) Search(ctx context.Context, q Query) ([]Release, error) {
	// Go package has no standalone search in this phase.
	return []Release{}, nil
}

func (z *zlibIndexer) adbPath() string {
	if v := extraStr(z.extra, "adb"); v != "" {
		return v
	}
	if z.cfg != nil && strings.TrimSpace(z.cfg.ZlibADB) != "" {
		return strings.TrimSpace(z.cfg.ZlibADB)
	}
	return "adb"
}

func (z *zlibIndexer) serial() string {
	if v := extraStr(z.extra, "serial"); v != "" {
		return v
	}
	if z.cfg != nil {
		return strings.TrimSpace(z.cfg.ZlibSerial)
	}
	return ""
}

func (z *zlibIndexer) enabled() bool {
	if z.cfg != nil && z.cfg.ZlibEnabled {
		return true
	}
	return extraBool(z.extra, "force_enabled")
}

func (z *zlibIndexer) quotaUntil(ctx context.Context) string {
	if z.db == nil {
		return ""
	}
	raw, err := z.db.GetSetting(ctx, "zlib_phone.quota_exhausted_until")
	if err != nil {
		return ""
	}
	var s string
	if json.Unmarshal([]byte(raw), &s) == nil {
		return strings.TrimSpace(s)
	}
	return strings.TrimSpace(raw)
}

// Gate checks every prerequisite for using the phone (config, adb, quota).
func (z *zlibIndexer) Gate(ctx context.Context) GateResult {
	res := GateResult{OK: false, Details: map[string]any{}}
	serial := z.serial()
	adb := z.adbPath()
	quota := z.quotaUntil(ctx)
	zlibEnabled := z.enabled()
	res.Details["serial"] = serial
	res.Details["zlib_enabled"] = zlibEnabled
	res.Details["quota_exhausted_until"] = quota
	res.Details["adb_state"] = "unknown"

	if !zlibEnabled {
		res.Reason = "zlib_phone disabled"
		return res
	}
	// adb presence and device state.
	if _, err := exec.LookPath(adb); err != nil {
		res.Details["adb_state"] = "not_installed"
		res.Reason = "adb not installed"
		return res
	}
	args := []string{"get-state"}
	if serial != "" {
		args = append([]string{"-s", serial}, args...)
	}
	cctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	out, err := exec.CommandContext(cctx, adb, args...).CombinedOutput()
	state := strings.TrimSpace(string(out))
	if err != nil {
		if state == "" {
			state = "offline"
		}
		res.Details["adb_state"] = state
		res.Reason = "device offline"
		return res
	}
	res.Details["adb_state"] = state
	if state != "device" {
		res.Reason = "device offline"
		return res
	}
	// Quota cooldown.
	if quota != "" {
		if until, perr := parseTimeAny(quota); perr == nil && until.After(time.Now().UTC()) {
			res.Reason = "quota exhausted until " + quota
			return res
		}
	}
	res.OK = true
	res.Reason = "device online"
	return res
}

func parseTimeAny(s string) (time.Time, error) {
	for _, layout := range []string{store.TimeFormat, time.RFC3339Nano, time.RFC3339} {
		if t, err := time.Parse(layout, s); err == nil {
			return t.UTC(), nil
		}
	}
	return time.Time{}, fmt.Errorf("bad time %q", s)
}

func (z *zlibIndexer) Test(ctx context.Context) TestResult {
	start := time.Now()
	phoneMu.Lock()
	g := z.Gate(ctx)
	phoneMu.Unlock()
	msg := g.Reason
	if g.OK {
		msg = "device online"
	}
	return TestResult{
		OK:        g.OK,
		Message:   msg,
		ElapsedMS: time.Since(start).Milliseconds(),
		Details:   g.Details,
	}
}

// MarkZlibQuotaExceeded marks the phone source quota exhausted for 24 hours
// and persists last_test_ok=0 / message "daily quota reached".
func MarkZlibQuotaExceeded(ctx context.Context, db *store.DB, indexerID int64) {
	if db == nil {
		return
	}
	until := time.Now().UTC().Add(24 * time.Hour).Format(store.TimeFormat)
	raw, _ := json.Marshal(until)
	_ = db.SetSetting(ctx, "zlib_phone.quota_exhausted_until", string(raw))
	if indexerID > 0 {
		_ = db.SetIndexerTest(ctx, indexerID, false, "daily quota reached")
	}
}

// LockPhone / UnlockPhone expose the phone mutex to phase-4 fetch code.
func LockPhone()   { phoneMu.Lock() }
func UnlockPhone() { phoneMu.Unlock() }
