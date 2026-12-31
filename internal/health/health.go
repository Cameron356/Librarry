// Package health implements the Librarry health checks.
package health

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"golang.org/x/sys/unix"

	"github.com/Cameron356/librarry/internal/config"
	"github.com/Cameron356/librarry/internal/crypto"
	"github.com/Cameron356/librarry/internal/remote"
	"github.com/Cameron356/librarry/internal/store"
)

const Version = "0.2.0"

// Check is one health check result.
type Check struct {
	Name      string `json:"name"`
	Status    string `json:"status"` // ok|warning|error
	Message   string `json:"message"`
	ElapsedMs int64  `json:"elapsed_ms"`
	Required  bool   `json:"required"`
}

// Result is the overall health report.
type Result struct {
	Status    string  `json:"status"` // ok|warning|error
	Version   string  `json:"version"`
	CheckedAt string  `json:"checked_at"`
	Checks    []Check `json:"checks"`
}

// Options configures Run.
type Options struct {
	DB      *store.DB
	Cfg     *config.Settings
	KeyPath string
}

func (r *Result) compute() {
	status := "ok"
	for _, c := range r.Checks {
		if c.Status == "ok" {
			continue
		}
		if c.Required && c.Status == "error" {
			status = "error"
			break
		}
		if status == "ok" {
			status = "warning"
		}
	}
	r.Status = status
}

// Errors returns messages of failing required checks.
func (r *Result) Errors() []string {
	out := []string{}
	for _, c := range r.Checks {
		if c.Status == "error" && c.Required {
			out = append(out, c.Name+": "+c.Message)
		}
	}
	return out
}

// Warnings returns messages of failing non-required checks.
func (r *Result) Warnings() []string {
	out := []string{}
	for _, c := range r.Checks {
		if c.Status != "ok" && !c.Required {
			out = append(out, c.Name+": "+c.Message)
		}
	}
	return out
}

// Run executes all health checks.
func Run(ctx context.Context, o Options) *Result {
	res := &Result{Version: Version, CheckedAt: store.Now(), Checks: []Check{}}
	add := func(c Check) { res.Checks = append(res.Checks, c) }

	// db (required)
	{
		start := time.Now()
		c := Check{Name: "db", Required: true, Status: "ok", Message: "ok"}
		if o.DB == nil {
			c.Status, c.Message = "error", "database not open"
		} else if err := o.DB.PingContext(ctx); err != nil {
			c.Status, c.Message = "error", err.Error()
		} else {
			v, err := o.DB.UserVersion(ctx)
			if err != nil {
				c.Status, c.Message = "error", err.Error()
			} else if v < 1 {
				c.Status, c.Message = "error", fmt.Sprintf("unexpected schema version %d", v)
			} else {
				c.Message = fmt.Sprintf("schema v%d", v)
			}
		}
		c.ElapsedMs = time.Since(start).Milliseconds()
		add(c)
	}

	// home_writable (required)
	{
		start := time.Now()
		c := Check{Name: "home_writable", Required: true, Status: "ok"}
		probe := filepath.Join(o.Cfg.Home, ".health-probe")
		if err := os.MkdirAll(o.Cfg.Home, 0o700); err != nil {
			c.Status, c.Message = "error", err.Error()
		} else if err := os.WriteFile(probe, []byte("ok"), 0o600); err != nil {
			c.Status, c.Message = "error", err.Error()
		} else {
			_ = os.Remove(probe)
			c.Message = o.Cfg.Home + " writable"
		}
		c.ElapsedMs = time.Since(start).Milliseconds()
		add(c)
	}

	// library_writable (required local / warning ssh)
	{
		start := time.Now()
		required := o.Cfg.Backend != "ssh"
		c := Check{Name: "library_writable", Required: required, Status: "ok"}
		if o.Cfg.Backend == "ssh" {
			if o.Cfg.Library == "" || o.Cfg.SSHHost == "" {
				c.Status, c.Message = "warning", "ssh library not configured"
			} else {
				out, err := exec.CommandContext(ctx, "ssh", "-o", "BatchMode=yes", "-o", "ConnectTimeout=5",
					o.Cfg.SSHHost, "test", "-d", o.Cfg.Library).CombinedOutput()
				if err != nil {
					c.Status, c.Message = "warning", strings.TrimSpace(string(out)+" "+err.Error())
				} else {
					c.Message = o.Cfg.Library + " reachable"
				}
			}
		} else {
			dir := o.Cfg.LibraryDir
			if dir == "" {
				dir = filepath.Join(o.Cfg.Home, "library")
			}
			if err := os.MkdirAll(dir, 0o755); err != nil {
				c.Status, c.Message = "error", err.Error()
			} else {
				probe := filepath.Join(dir, ".health-probe")
				if err := os.WriteFile(probe, []byte("ok"), 0o600); err != nil {
					c.Status, c.Message = "error", err.Error()
				} else {
					_ = os.Remove(probe)
					c.Message = dir + " writable"
				}
			}
		}
		c.ElapsedMs = time.Since(start).Milliseconds()
		add(c)
	}

	// secret_key (required)
	{
		start := time.Now()
		c := Check{Name: "secret_key", Required: true, Status: "ok"}
		st, err := os.Stat(o.KeyPath)
		if err != nil {
			c.Status, c.Message = "error", "secret key missing: "+err.Error()
		} else if st.Mode().Perm() != 0o600 {
			c.Status, c.Message = "error", fmt.Sprintf("secret key mode %o (want 0600)", st.Mode().Perm())
		} else {
			key, kerr := crypto.LoadOrCreateKey(o.KeyPath)
			if kerr != nil {
				c.Status, c.Message = "error", kerr.Error()
			} else if box, berr := crypto.NewBox(key); berr != nil {
				c.Status, c.Message = "error", berr.Error()
			} else if _, derr := box.Decrypt(mustEncrypt(box)); derr != nil {
				c.Status, c.Message = "error", "decrypt probe failed"
			} else {
				c.Message = "key present"
			}
		}
		c.ElapsedMs = time.Since(start).Milliseconds()
		add(c)
	}

	// libgen (optional, cached)
	if o.DB != nil {
		if lc, ok := libgenCheck(ctx, o); ok {
			add(lc)
		}
	}

	// ssh (ssh backend only)
	if o.Cfg.Backend == "ssh" {
		start := time.Now()
		c := Check{Name: "ssh", Required: false, Status: "ok"}
		if o.Cfg.SSHHost == "" {
			c.Status, c.Message = "warning", "ssh.host not configured"
		} else {
			out, err := exec.CommandContext(ctx, "ssh", "-o", "BatchMode=yes", "-o", "ConnectTimeout=5",
				o.Cfg.SSHHost, "true").CombinedOutput()
			if err != nil {
				c.Status, c.Message = "warning", strings.TrimSpace(string(out)+" "+err.Error())
			} else {
				c.Message = o.Cfg.SSHHost + " reachable"
			}
		}
		c.ElapsedMs = time.Since(start).Milliseconds()
		add(c)
	}

	// kavita_api (only if key or url explicitly set; the config default
	// http://127.0.0.1:5000 alone does not count as configured)
	if o.Cfg.KavitaAPIKey != "" || (o.Cfg.KavitaURL != "" && o.Cfg.KavitaURL != "http://127.0.0.1:5000") {
		start := time.Now()
		c := Check{Name: "kavita_api", Required: false, Status: "ok"}
		if o.Cfg.KavitaURL == "" {
			c.Status, c.Message = "warning", "kavita url not configured"
		} else {
			reqCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
			req, _ := http.NewRequestWithContext(reqCtx, "GET",
				strings.TrimRight(o.Cfg.KavitaURL, "/")+"/api/System/Info", nil)
			if o.Cfg.KavitaAPIKey != "" {
				req.Header.Set("x-api-key", o.Cfg.KavitaAPIKey)
			}
			resp, err := http.DefaultClient.Do(req)
			cancel()
			if err != nil {
				c.Status, c.Message = "warning", err.Error()
			} else {
				resp.Body.Close()
				if resp.StatusCode >= 400 {
					c.Status, c.Message = "warning", fmt.Sprintf("HTTP %d", resp.StatusCode)
				} else {
					c.Message = "reachable"
				}
			}
		}
		c.ElapsedMs = time.Since(start).Milliseconds()
		add(c)
	}

	// disk_space (optional)
	{
		start := time.Now()
		c := Check{Name: "disk_space", Required: false, Status: "ok"}
		dir := o.Cfg.Home
		if o.DB != nil && o.DB.Path != "" {
			dir = filepath.Dir(o.DB.Path)
		}
		var st unix.Statfs_t
		if err := unix.Statfs(dir, &st); err != nil {
			c.Status, c.Message = "warning", err.Error()
		} else {
			free := st.Bavail * uint64(st.Bsize)
			c.Message = fmt.Sprintf("%.1f GiB free", float64(free)/(1<<30))
			if free < 1<<30 {
				c.Status = "warning"
			}
		}
		c.ElapsedMs = time.Since(start).Milliseconds()
		add(c)
	}

	// lending (optional): credentials whose last login failed surface as a
	// warning until re-tested or patched.
	if o.DB != nil {
		start := time.Now()
		c := Check{Name: "lending", Required: false, Status: "ok", Message: "ok"}
		rows, err := o.DB.QueryContext(ctx,
			`SELECT kind, label, status, status_message FROM credentials
			 WHERE status IN ('login_failed','quota_exhausted') AND enabled = 1
			 ORDER BY priority ASC, id ASC`)
		if err != nil {
			c.Status, c.Message = "ok", "no lending credentials"
		} else {
			issues := []string{}
			for rows.Next() {
				var kind, label, status, msg string
				if err := rows.Scan(&kind, &label, &status, &msg); err != nil {
					continue
				}
				if status == "login_failed" {
					issues = append(issues, fmt.Sprintf("%s %q: login_failed", kind, label))
				}
			}
			rows.Close()
			if len(issues) > 0 {
				c.Status = "warning"
				c.Message = strings.Join(issues, "; ")
			} else {
				c.Message = "no failed lending logins"
			}
		}
		c.ElapsedMs = time.Since(start).Milliseconds()
		add(c)
	}

	res.compute()
	return res
}

func mustEncrypt(box *crypto.Box) []byte {
	b, _ := box.Encrypt([]byte("probe"))
	return b
}

type libgenCache struct {
	At      string `json:"at"`
	OK      bool   `json:"ok"`
	Message string `json:"message"`
}

func libgenCheck(ctx context.Context, o Options) (Check, bool) {
	if o.DB == nil {
		return Check{}, false
	}
	idx, err := o.DB.IndexerByName(ctx, "libgen")
	if err != nil || idx == nil || !idx.Enabled {
		return Check{}, false
	}
	start := time.Now()
	c := Check{Name: "libgen", Required: false, Status: "ok", Message: "ok"}
	baseURL := o.Cfg.LibgenBase
	var extra map[string]any
	if json.Unmarshal([]byte(idx.Extra), &extra) == nil {
		if v, ok := extra["base_url"].(string); ok && v != "" {
			baseURL = v
		}
	}
	cacheSecs := 300
	if raw, err := o.DB.GetSetting(ctx, "health.probe_cache_seconds"); err == nil {
		var n int
		if json.Unmarshal([]byte(raw), &n) == nil && n > 0 {
			cacheSecs = n
		}
	}
	// Consult cache.
	if raw, err := o.DB.GetSetting(ctx, "health.libgen_probe"); err == nil {
		var lc libgenCache
		if json.Unmarshal([]byte(raw), &lc) == nil {
			if t, perr := time.Parse(store.TimeFormat, lc.At); perr == nil && time.Since(t) < time.Duration(cacheSecs)*time.Second {
				if lc.OK {
					c.Message = lc.Message
				} else {
					c.Status, c.Message = "warning", lc.Message
				}
				c.ElapsedMs = time.Since(start).Milliseconds()
				return c, true
			}
		}
	}
	probeCtx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	req, _ := http.NewRequestWithContext(probeCtx, "GET", baseURL, nil)
	req.Header.Set("User-Agent", "book-acquire-health")
	ok := false
	msg := ""
	if resp, err := http.DefaultClient.Do(req); err != nil {
		msg = err.Error()
	} else {
		resp.Body.Close()
		if resp.StatusCode >= 400 {
			msg = fmt.Sprintf("HTTP %d", resp.StatusCode)
		} else {
			ok = true
			msg = fmt.Sprintf("HTTP %d", resp.StatusCode)
		}
	}
	if !ok {
		c.Status, c.Message = "warning", msg
	} else {
		c.Message = msg
	}
	b, _ := json.Marshal(libgenCache{At: store.Now(), OK: ok, Message: msg})
	_ = o.DB.SetSetting(ctx, "health.libgen_probe", string(b))
	c.ElapsedMs = time.Since(start).Milliseconds()
	return c, true
}

// Wait runs a quick wait helper for tests (unused placeholder removed).
var _ = remote.SSHShell
