// Package config holds configuration, paths and shared utilities.
package config

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/BurntSushi/toml"
)

const StarterConfig = `# book-acquire configuration (safe starter; edit for your machine)
[general]
# home holds queue.json, state.json, work/, logs/ and run.lock
home = "~/.local/share/book-acquire"
# backend = "local" works with just a local directory (download -> verify -> save)
# backend = "ssh" additionally runs watcher/sweep and verifies in Kavita on a remote host
backend = "local"
library_dir = "~/Books"

[libgen]
base_url = "https://libgen.gl"
fallback_url = "https://libgen.bz"

# Only needed when backend = "ssh"
[ssh]
host = ""
inbox = "/srv/books/inbox"
ingest = "/srv/books/ingest"
library = "/srv/books/library"
series_map = "/srv/books/series-map.json"
# shell commands run on the remote host
watcher_cmd = ""
sweep_cmd = ""
watcher_lock = "/tmp/book-acquire-watcher.lock"
kavita_db = "/srv/kavita/kavita.db"
kavita_covers_dir = "/srv/kavita/covers"
kavita_url = "http://127.0.0.1:5000"
kavita_api_key = ""   # or set BOOK_ACQUIRE_KAVITA_API_KEY in the environment
library_id = 1

[zlib_phone]
enabled = false          # live phone/z-lib is opt-in only
adb_path = "adb"         # command name or full path
serial = ""
cdp_module = "phone_cdp" # optional plugin importable on PYTHONPATH
`

// Settings mirrors book_acquire.config.Settings.
type Settings struct {
	Home            string
	Queue           string
	State           string
	Work            string
	Logs            string
	Lock            string
	Backend         string
	LibraryDir      string
	LibgenBase      string
	LibgenFallback  string
	SSHHost         string
	Inbox           string
	Ingest          string
	Library         string
	SeriesMap       string
	WatcherCmd      string
	SweepCmd        string
	WatcherLock     string
	KavitaDB        string
	KavitaCoversDir string
	KavitaURL       string
	KavitaAPIKey    string
	LibraryID       string
	ZlibEnabled     bool
	ZlibADB         string
	ZlibSerial      string
	ZlibCDPModule   string
	DatabasePath    string
	ConfigPath      *string
}

func DefaultHome() string {
	if env := os.Getenv("BOOK_ACQUIRE_HOME"); env != "" {
		return ExpandUser(env)
	}
	h, _ := os.UserHomeDir()
	return filepath.Join(h, ".local", "share", "book-acquire")
}

func ExpandUser(p string) string {
	if p == "~" {
		if h, err := os.UserHomeDir(); err == nil {
			return h
		}
		return p
	}
	if strings.HasPrefix(p, "~/") {
		if h, err := os.UserHomeDir(); err == nil {
			return filepath.Join(h, p[2:])
		}
	}
	return p
}

func collapseWS(s string) string {
	return strings.Join(strings.Fields(s), " ")
}

func cleanPart(s string, control bool) string {
	var b strings.Builder
	for _, r := range s {
		bad := r == '\\' || r == '/' || r == ':' || r == '*' || r == '?' ||
			r == '"' || r == '<' || r == '>' || r == '|' ||
			(control && r >= 0 && r <= 0x1f)
		if bad {
			b.WriteRune('_')
		} else {
			b.WriteRune(r)
		}
	}
	out := strings.Join(strings.Fields(b.String()), " ")
	out = strings.Trim(out, " .")
	if out == "" {
		return "Unknown"
	}
	return out
}

// CleanFilenamePart mirrors config.clean_filename_part.
func CleanFilenamePart(s string) string { return cleanPart(s, false) }

// SafeFilename mirrors config.safe_filename.
func SafeFilename(s string) string { return cleanPart(s, true) }

// NormalizeAuthor mirrors config.normalize_author.
func NormalizeAuthor(author string) string {
	a := strings.TrimSpace(collapseWS(strings.ReplaceAll(author, "\u00a0", " ")))
	if a == "" {
		return "Unknown Author"
	}
	if strings.Contains(a, ",") && !strings.Contains(strings.ToLower(a), " and ") {
		parts := strings.SplitN(a, ",", 2)
		last := strings.TrimSpace(parts[0])
		first := strings.TrimSpace(parts[1])
		if first != "" && last != "" {
			return first + " " + last
		}
	}
	return a
}

// AtomicWriteJSON mirrors config.atomic_write_json (indent=1, ensure_ascii=False).
func AtomicWriteJSON(path string, obj any) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", " ")
	if err := enc.Encode(obj); err != nil {
		return err
	}
	f, err := os.CreateTemp(dir, ".tmp-*")
	if err != nil {
		return err
	}
	tmp := f.Name()
	ok := false
	defer func() {
		f.Close()
		if !ok {
			os.Remove(tmp)
		}
	}()
	if _, err := f.Write(buf.Bytes()); err != nil {
		return err
	}
	if err := f.Sync(); err != nil {
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmp, path); err != nil {
		return err
	}
	ok = true
	return nil
}

// LogLine prefixes a message with the local timestamp.
func LogLine(msg string) string {
	return time.Now().Format("2006-01-02 15:04:05") + " " + msg
}

// PrettyJSON renders JSON like json.dumps(obj, indent=indent, ensure_ascii=False).
func PrettyJSON(obj any, indent int) string {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", strings.Repeat(" ", indent))
	if err := enc.Encode(obj); err != nil {
		return "null"
	}
	return strings.TrimRight(buf.String(), "\n")
}

// Ensure creates home/work/logs directories.
func (s *Settings) Ensure() error {
	for _, p := range []string{s.Home, s.Work, s.Logs} {
		if err := os.MkdirAll(p, 0o755); err != nil {
			return err
		}
	}
	return nil
}

func strVal(v any) string {
	switch t := v.(type) {
	case string:
		return t
	case bool:
		if t {
			return "true"
		}
		return "false"
	case int64:
		return fmt.Sprintf("%d", t)
	case int:
		return fmt.Sprintf("%d", t)
	case float64:
		if t == float64(int64(t)) {
			return fmt.Sprintf("%d", int64(t))
		}
		return fmt.Sprintf("%v", t)
	case nil:
		return ""
	default:
		return fmt.Sprintf("%v", t)
	}
}

func truthy(v any) bool {
	switch t := v.(type) {
	case nil:
		return false
	case string:
		return t != ""
	case bool:
		return t
	case int64:
		return t != 0
	case int:
		return t != 0
	case float64:
		return t != 0
	case map[string]any:
		return len(t) > 0
	case []any:
		return len(t) > 0
	default:
		return true
	}
}

func section(data map[string]any, key string) map[string]any {
	v, ok := data[key]
	if !ok || v == nil {
		return map[string]any{}
	}
	if m, ok := v.(map[string]any); ok {
		return m
	}
	return map[string]any{}
}

func pick(envKey string, cfgVal any, def string) string {
	if ev := os.Getenv(envKey); ev != "" {
		return ev
	}
	if cfgVal != nil {
		return strVal(cfgVal)
	}
	return def
}

func cfgOr(vals ...any) any {
	for _, v := range vals {
		if truthy(v) {
			return v
		}
	}
	return nil
}

// Load mirrors Settings.load.
func Load(configPath, homeArg, queueArg *string) (*Settings, error) {
	cfgPath := ""
	if configPath != nil && *configPath != "" {
		cfgPath = *configPath
	} else if env := os.Getenv("BOOK_ACQUIRE_CONFIG"); env != "" {
		cfgPath = env
	} else {
		cwd, _ := os.Getwd()
		cand := filepath.Join(cwd, "book-acquire.toml")
		if st, err := os.Stat(cand); err == nil && st.Mode().IsRegular() {
			cfgPath = cand
		}
	}
	data := map[string]any{}
	var resolvedCfg string
	var cfgDir string
	if cfgPath != "" {
		resolvedCfg = ExpandUser(cfgPath)
		st, err := os.Stat(resolvedCfg)
		if err != nil || !st.Mode().IsRegular() {
			return nil, fmt.Errorf("config file not found: %s", resolvedCfg)
		}
		raw, err := os.ReadFile(resolvedCfg)
		if err != nil {
			return nil, err
		}
		if err := toml.Unmarshal(raw, &data); err != nil {
			return nil, err
		}
		cfgDir = filepath.Dir(resolvedCfg)
	}

	gen := section(data, "general")
	libgenCfg := section(data, "libgen")
	if len(libgenCfg) == 0 {
		libgenCfg = section(data, "libgen_direct")
	}
	ssh := section(data, "ssh")
	kv := section(data, "kavita")
	dbCfg := section(data, "database")
	zl := section(data, "zlib_phone")
	backendCfg := section(data, "backend")

	// home
	envHome := ""
	if homeArg != nil && *homeArg != "" {
		envHome = *homeArg
	} else {
		envHome = pick("BOOK_ACQUIRE_HOME", gen["home"], "")
	}
	var h string
	if envHome != "" {
		hh := ExpandUser(envHome)
		if !filepath.IsAbs(hh) {
			if resolvedCfg != "" {
				hh = filepath.Join(cfgDir, hh)
			} else {
				cwd, _ := os.Getwd()
				hh = filepath.Join(cwd, hh)
			}
		}
		h = hh
	} else {
		h = DefaultHome()
	}

	resolve := func(val string, def string) string {
		if val == "" {
			return def
		}
		p := ExpandUser(val)
		if !filepath.IsAbs(p) {
			if resolvedCfg != "" {
				p = filepath.Join(cfgDir, p)
			} else {
				p = filepath.Join(h, p)
			}
		}
		return p
	}

	qVal := ""
	if queueArg != nil && *queueArg != "" {
		qVal = *queueArg
	} else {
		if env := os.Getenv("BOOK_ACQUIRE_QUEUE"); env != "" {
			qVal = env
		} else if v, ok := gen["queue"]; ok && v != nil {
			qVal = strVal(v)
		}
	}
	queuePath := resolve(qVal, filepath.Join(h, "queue.json"))

	backend := strings.ToLower(pick("BOOK_ACQUIRE_BACKEND", cfgOr(gen["backend"], backendCfg["type"]), "local"))
	if backend == "" {
		backend = "local"
	}
	if backend == "remote" {
		backend = "ssh"
	}

	libDir := resolve(pick("BOOK_ACQUIRE_LIBRARY_DIR", gen["library_dir"], ""), filepath.Join(h, "library"))

	zlibStr := strings.ToLower(pick("BOOK_ACQUIRE_ZLIB_ENABLED", zl["enabled"], "false"))
	zlibEnabled := zlibStr == "1" || zlibStr == "true" || zlibStr == "yes"

	s := &Settings{
		Home:            h,
		Queue:           queuePath,
		State:           filepath.Join(h, "state.json"),
		Work:            filepath.Join(h, "work"),
		Logs:            filepath.Join(h, "logs"),
		Lock:            filepath.Join(h, "run.lock"),
		Backend:         backend,
		LibraryDir:      libDir,
		LibgenBase:      pick("BOOK_ACQUIRE_LIBGEN_BASE", libgenCfg["base_url"], "https://libgen.gl"),
		LibgenFallback:  pick("BOOK_ACQUIRE_LIBGEN_FALLBACK", libgenCfg["fallback_url"], "https://libgen.bz"),
		SSHHost:         pick("BOOK_ACQUIRE_SSH_HOST", ssh["host"], ""),
		Inbox:           pick("BOOK_ACQUIRE_INBOX", ssh["inbox"], ""),
		Ingest:          pick("BOOK_ACQUIRE_INGEST", ssh["ingest"], ""),
		Library:         pick("BOOK_ACQUIRE_LIBRARY", ssh["library"], ""),
		SeriesMap:       pick("BOOK_ACQUIRE_SERIES_MAP", ssh["series_map"], ""),
		WatcherCmd:      pick("BOOK_ACQUIRE_WATCHER_CMD", ssh["watcher_cmd"], ""),
		SweepCmd:        pick("BOOK_ACQUIRE_SWEEP_CMD", ssh["sweep_cmd"], ""),
		WatcherLock:     pick("BOOK_ACQUIRE_WATCHER_LOCK", ssh["watcher_lock"], "/tmp/book-acquire-watcher.lock"),
		KavitaDB:        pick("BOOK_ACQUIRE_KAVITA_DB", cfgOr(kv["db"], ssh["kavita_db"]), ""),
		KavitaCoversDir: pick("BOOK_ACQUIRE_KAVITA_COVERS_DIR", cfgOr(kv["covers_dir"], ssh["kavita_covers_dir"]), ""),
		KavitaURL:       pick("BOOK_ACQUIRE_KAVITA_URL", cfgOr(kv["url"], ssh["kavita_url"]), "http://127.0.0.1:5000"),
		KavitaAPIKey:    pick("BOOK_ACQUIRE_KAVITA_API_KEY", cfgOr(kv["api_key"], ssh["kavita_api_key"]), ""),
		LibraryID:       pick("BOOK_ACQUIRE_KAVITA_LIBRARY_ID", cfgOr(kv["library_id"], ssh["library_id"]), "1"),
		ZlibEnabled:     zlibEnabled,
		ZlibADB:         pick("BOOK_ACQUIRE_ADB", zl["adb_path"], "adb"),
		ZlibSerial:      pick("BOOK_ACQUIRE_PHONE_SERIAL", zl["serial"], ""),
		ZlibCDPModule:   pick("BOOK_ACQUIRE_CDP_MODULE", zl["cdp_module"], "phone_cdp"),
		DatabasePath:    resolve(pick("BOOK_ACQUIRE_DB", dbCfg["path"], ""), filepath.Join(h, "librarry.db")),
	}
	if resolvedCfg != "" {
		cp := resolvedCfg
		s.ConfigPath = &cp
	}
	return s, nil
}

var (
	activeMu     sync.RWMutex
	activeConfig *Settings
)

func SetActive(s *Settings) *Settings {
	activeMu.Lock()
	activeConfig = s
	activeMu.Unlock()
	return s
}

func GetSettings() *Settings {
	activeMu.RLock()
	s := activeConfig
	activeMu.RUnlock()
	if s != nil {
		return s
	}
	h := DefaultHome()
	return &Settings{
		Home:           h,
		Queue:          filepath.Join(h, "queue.json"),
		State:          filepath.Join(h, "state.json"),
		Work:           filepath.Join(h, "work"),
		Logs:           filepath.Join(h, "logs"),
		Lock:           filepath.Join(h, "run.lock"),
		Backend:        "local",
		LibraryDir:     filepath.Join(h, "library"),
		LibgenBase:     "https://libgen.gl",
		LibgenFallback: "https://libgen.bz",
		WatcherLock:    "/tmp/book-acquire-watcher.lock",
		KavitaURL:      "http://127.0.0.1:5000",
		LibraryID:      "1",
		ZlibADB:        "adb",
		ZlibCDPModule:  "phone_cdp",
		DatabasePath:   filepath.Join(h, "librarry.db"),
	}
}
