// Package doctor implements the health checks for `doctor`.
package doctor

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"github.com/Cameron356/librarry/internal/config"
	"github.com/Cameron356/librarry/internal/lending/browser"
	"github.com/Cameron356/librarry/internal/remote"
)

type Check struct {
	Level  string
	Name   string
	Detail string
}

func trunc(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n]
}

func RunDoctor(s *config.Settings, network bool) []Check {
	checks := []Check{}
	add := func(level, name, detail string) {
		checks = append(checks, Check{level, name, detail})
	}
	add("PASS", "go", runtime.Version())
	if s.ConfigPath != nil {
		add("PASS", "config", *s.ConfigPath)
	} else {
		add("PASS", "config", "no book-acquire.toml found; using defaults/env (local mode)")
	}
	add("PASS", "backend", s.Backend)
	if ok, detail := browser.DriverInfo(""); ok {
		add("PASS", "browser", detail+" (run `librarry browser-check` to launch-test)")
	} else {
		add("WARN", "browser", detail)
	}
	if err := s.Ensure(); err != nil {
		add("FAIL", "home", fmt.Sprintf("%s: %v", s.Home, err))
	} else {
		probe := filepath.Join(s.Home, ".write-test")
		if err := os.WriteFile(probe, []byte("ok"), 0o644); err != nil {
			add("FAIL", "home", fmt.Sprintf("%s: %v", s.Home, err))
		} else {
			os.Remove(probe)
			add("PASS", "home", s.Home+" writable")
		}
	}
	for _, pair := range [][2]string{{"queue", s.Queue}, {"state", s.State}} {
		label, p := pair[0], pair[1]
		if st, err := os.Stat(p); err == nil {
			ok := true
			if st.Size() > 0 {
				raw, rerr := os.ReadFile(p)
				if rerr != nil {
					ok = false
					add("FAIL", label, fmt.Sprintf("%s: invalid JSON (%v)", p, rerr))
				} else {
					var v any
					if jerr := json.Unmarshal(raw, &v); jerr != nil {
						ok = false
						add("FAIL", label, fmt.Sprintf("%s: invalid JSON (%v)", p, jerr))
					}
				}
			}
			if ok {
				add("PASS", label, p+" readable")
			}
		} else {
			add("WARN", label, p+" does not exist yet")
		}
	}
	if s.Backend == "local" {
		lib := s.LibraryDir
		if lib == "" {
			lib = filepath.Join(s.Home, "library")
		}
		parent := lib
		if _, err := os.Stat(lib); err != nil {
			parent = filepath.Dir(lib)
		}
		if err := os.MkdirAll(parent, 0o755); err != nil {
			add("FAIL", "local library", fmt.Sprintf("%s: %v", lib, err))
		} else {
			probe := filepath.Join(parent, ".book-acquire-write-test")
			if err := os.WriteFile(probe, []byte("ok"), 0o644); err != nil {
				add("FAIL", "local library", fmt.Sprintf("%s: %v", lib, err))
			} else {
				os.Remove(probe)
				add("PASS", "local library", fmt.Sprintf("%s (writable)", lib))
			}
		}
	} else if s.Backend == "ssh" {
		missing := []string{}
		pairs := [][2]string{
			{"ssh_host", s.SSHHost}, {"inbox", s.Inbox}, {"ingest", s.Ingest},
			{"library", s.Library}, {"series_map", s.SeriesMap},
			{"watcher_cmd", s.WatcherCmd}, {"sweep_cmd", s.SweepCmd},
		}
		for _, kv := range pairs {
			if kv[1] == "" {
				missing = append(missing, kv[0])
			}
		}
		if s.SSHHost == "" {
			add("FAIL", "ssh", "ssh.host is not configured")
		} else {
			res, err := remote.SSHShell("true", 20, false)
			if err == nil && res.Returncode == 0 {
				add("PASS", "ssh", s.SSHHost+" reachable")
			} else {
				detail := ""
				if err != nil {
					detail = trunc(err.Error(), 120)
				} else {
					detail = trunc(res.Stderr, 120)
				}
				add("FAIL", "ssh", fmt.Sprintf("%s unreachable: %s", s.SSHHost, detail))
			}
		}
		if len(missing) > 0 {
			add("FAIL", "ssh config", "missing: "+strings.Join(missing, ", "))
		} else {
			add("PASS", "ssh config", "required paths/commands present")
		}
		if s.SSHHost != "" && len(missing) == 0 {
			code := `
import os, json
res = {}
for key, path, want in (("inbox", args["inbox"], "dir"),
                        ("ingest", args["ingest"], "dir"),
                        ("library", args["library"], "dir")):
    res[key] = {"path": path, "exists": os.path.isdir(path),
                "writable": os.access(path, os.W_OK) if os.path.isdir(path) else False}
mp = args["series_map"]
res["series_map"] = {"path": mp, "exists": os.path.isfile(mp),
                     "parent_writable": os.access(os.path.dirname(mp) or ".", os.W_OK)}
if args.get("kavita_db"):
    res["kavita_db"] = {"path": args["kavita_db"],
                         "exists": os.path.isfile(args["kavita_db"])}
return res
`
			out, err := remote.RemotePython(code, map[string]any{
				"inbox": s.Inbox, "ingest": s.Ingest, "library": s.Library,
				"series_map": s.SeriesMap, "kavita_db": s.KavitaDB,
			}, 45)
			if err != nil {
				add("FAIL", "remote checks", trunc(err.Error(), 200))
			} else {
				for _, key := range []string{"inbox", "ingest", "library"} {
					r, _ := out[key].(map[string]any)
					if r != nil && truthy(r["exists"]) && truthy(r["writable"]) {
						add("PASS", "remote "+key, strOf(r["path"]))
					} else {
						add("FAIL", "remote "+key, fmt.Sprintf("%v exists=%v writable=%v",
							pathOf(r, "path"), boolOf(r, "exists"), boolOf(r, "writable")))
					}
				}
				r, _ := out["series_map"].(map[string]any)
				if r != nil && truthy(r["exists"]) && truthy(r["parent_writable"]) {
					add("PASS", "remote series_map", strOf(r["path"]))
				} else {
					add("FAIL", "remote series_map", fmt.Sprintf("%v exists=%v parent_writable=%v",
						pathOf(r, "path"), boolOf(r, "exists"), boolOf(r, "parent_writable")))
				}
				if s.KavitaDB != "" {
					r, _ := out["kavita_db"].(map[string]any)
					level := "FAIL"
					if r != nil && truthy(r["exists"]) {
						level = "PASS"
					}
					add(level, "remote kavita_db", fmt.Sprintf("%v exists=%v", pathOf(r, "path"), boolOf(r, "exists")))
				}
			}
		}
		if s.KavitaURL != "" {
			keyState := "will be read from DB"
			if s.KavitaAPIKey != "" {
				keyState = "configured"
			}
			add("PASS", "kavita", fmt.Sprintf("%s (api key %s)", s.KavitaURL, keyState))
		} else {
			add("FAIL", "kavita", "kavita.url is not configured")
		}
	} else {
		add("FAIL", "backend", fmt.Sprintf("unknown backend %q (use local or ssh)", s.Backend))
	}
	if network {
		for _, pair := range [][2]string{{"libgen", s.LibgenBase}, {"openlibrary", "https://openlibrary.org"}} {
			label, rawurl := pair[0], pair[1]
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			req, _ := http.NewRequestWithContext(ctx, "HEAD", rawurl, nil)
			req.Header.Set("User-Agent", "book-acquire-doctor")
			resp, err := http.DefaultClient.Do(req)
			cancel()
			if err != nil {
				add("WARN", "network "+label, trunc(err.Error(), 120))
			} else {
				status := resp.StatusCode
				resp.Body.Close()
				if status >= 400 {
					add("WARN", "network "+label, fmt.Sprintf("HTTP Error %d", status))
				} else {
					add("PASS", "network "+label, fmt.Sprintf("HTTP %d", status))
				}
			}
		}
	}
	if s.ZlibEnabled {
		add("WARN", "zlib_phone", "enabled (live phone)")
	} else {
		add("PASS", "zlib_phone", "disabled (default)")
	}
	return checks
}

func truthy(v any) bool {
	switch t := v.(type) {
	case nil:
		return false
	case bool:
		return t
	case string:
		return t != ""
	case float64:
		return t != 0
	}
	return true
}

func strOf(v any) string {
	if s, ok := v.(string); ok {
		return s
	}
	return fmt.Sprintf("%v", v)
}

func pathOf(m map[string]any, key string) any {
	if m == nil {
		return nil
	}
	return m[key]
}

func boolOf(m map[string]any, key string) bool {
	if m == nil {
		return false
	}
	return truthy(m[key])
}
