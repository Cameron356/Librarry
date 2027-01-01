package api

import (
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/BurntSushi/toml"

	"github.com/Cameron356/librarry/internal/auth"
	"github.com/Cameron356/librarry/internal/health"
	"github.com/Cameron356/librarry/internal/store"
)

func (s *Server) healthOpts() health.Options {
	keyPath := ""
	if s.Cfg != nil {
		keyPath = filepath.Join(s.Cfg.Home, "secret.key")
	}
	return health.Options{DB: s.DB, Cfg: s.Cfg, KeyPath: keyPath}
}

// handleHealth serves GET /system/health. Public response is minimal; an
// authenticated caller also receives checks[].
func (s *Server) handleHealth(w http.ResponseWriter, r *http.Request) {
	res := health.Run(r.Context(), s.healthOpts())
	authed := false
	if _, err := s.Auth.Authenticate(r); err == nil {
		authed = true
	}
	status := http.StatusOK
	if res.Status == "error" {
		status = http.StatusServiceUnavailable
	}
	if !authed {
		writeJSON(w, status, map[string]any{"status": res.Status, "version": res.Version})
		return
	}
	payload := map[string]any{
		"status":     res.Status,
		"version":    res.Version,
		"checked_at": res.CheckedAt,
		"checks":     res.Checks,
	}
	writeJSON(w, status, payload)
}

func (s *Server) dbFileSize() (size int64, wal bool) {
	if st, err := os.Stat(s.DB.Path); err == nil {
		size = st.Size()
	}
	if st, err := os.Stat(s.DB.Path + "-wal"); err == nil && st.Size() > 0 {
		wal = true
	}
	return
}

func (s *Server) handleStatus(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	version, _ := s.DB.UserVersion(ctx)
	dbOK := s.DB.PingContext(ctx) == nil
	size, wal := s.dbFileSize()
	counts := map[string]int64{}
	queries := map[string]string{
		"series":           `SELECT COUNT(*) FROM series`,
		"monitored_series": `SELECT COUNT(*) FROM series WHERE monitored = 1`,
		"books":            `SELECT COUNT(*) FROM books`,
		"files":            `SELECT COUNT(*) FROM files`,
		"queue":            `SELECT COUNT(*) FROM queue`,
		"history":          `SELECT COUNT(*) FROM history`,
		"blocklist":        `SELECT COUNT(*) FROM blocklist`,
		"jobs_queued":      `SELECT COUNT(*) FROM jobs WHERE status = 'queued'`,
		"jobs_running":     `SELECT COUNT(*) FROM jobs WHERE status = 'running'`,
	}
	for k, q := range queries {
		var n int64
		if err := s.DB.QueryRowContext(ctx, q).Scan(&n); err == nil {
			counts[k] = n
		}
	}
	schedJobs, _ := schedulerJobs(ctx, s)
	enabled := false
	if s.Cfg != nil {
		enabled = s.Cfg.Scheduler.Enabled
	}
	if raw, err := s.DB.GetSetting(ctx, "scheduler.enabled"); err == nil {
		enabled = raw != "false"
	}
	hres := health.Run(ctx, s.healthOpts())
	users, _ := s.DB.CountUsers(ctx)
	keys, _ := s.DB.CountAPIKeys(ctx)
	configFile := ""
	if s.Cfg != nil && s.Cfg.ConfigPath != nil {
		configFile = *s.Cfg.ConfigPath
	}
	backend := ""
	if s.Cfg != nil {
		backend = s.Cfg.Backend
	}
	authMode := "local"
	if s.Cfg != nil && s.Cfg.Auth.Mode != "" {
		authMode = s.Cfg.Auth.Mode
	}
	uptime := s.now().Sub(s.StartedAt).Milliseconds()
	if uptime < 0 {
		uptime = 0
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"version":     s.Version,
		"commit":      s.Commit,
		"build_date":  s.BuildDate,
		"started_at":  s.StartedAt.UTC().Format(store.TimeFormat),
		"uptime_ms":   uptime,
		"os":          runtime.GOOS,
		"arch":        runtime.GOARCH,
		"database":    map[string]any{"path": s.DB.Path, "schema_version": version, "ok": dbOK, "size_bytes": size, "wal": wal},
		"counts":      counts,
		"config_file": configFile,
		"backend":     backend,
		"scheduler":   map[string]any{"enabled": enabled, "jobs": schedJobs},
		"auth":        map[string]any{"mode": authMode, "users": users, "api_keys": keys},
		"health":      map[string]any{"status": hres.Status, "errors": hres.Errors(), "warnings": hres.Warnings()},
	})
}

// ---- settings ----

var knownSettings = map[string]bool{
	"scheduler.enabled":                        true,
	"scheduler.tick_seconds":                   true,
	"scheduler.RefreshSeries.interval_seconds": true,
	"scheduler.SearchMissing.interval_seconds": true,
	"scheduler.RSSSync.interval_seconds":       true,
	"scheduler.ImportScan.interval_seconds":    true,
	"scheduler.Backup.interval_seconds":        true,
	"scheduler.HealthCheck.interval_seconds":   true,
	"search.grab_after_search":                 true,
	"import.preferred_format":                  true,
	"import.min_pages":                         true,
	"backup.keep":                              true,
	"health.probe_cache_seconds":               true,
	"ui.title":                                 true,
	"requests.auto_approve":                    true,
	// Phase 3–4 settings
	"scheduler.QueueSync.interval_seconds": true,
	"indexer.request_timeout_seconds":      true,
	"indexer.caps_cache_seconds":           true,
	"search.recall_gate":                   true,
	"search.min_score":                     true,
	"search.allowed_formats":               true,
	"search.automatic_max_per_series":      true,
	"search.interactive_default_limit":     true,
	"search.dedupe_window_days":            true,
	"search.allow_zlib_phone_automatic":    true,
	"zlib_phone.quota_exhausted_until":     true,
	"grab.max_candidates":                  true,
	"queue.max_retries":                    true,
	"queue.retry_backoff":                  true,
	"queue.client_grace_seconds":           true,
	"queue.stall_timeout_minutes":          true,
	"blocklist.auto_on_verify_failure":     true,
	// Phase 5 settings
	"scheduler.NewReleases.interval_seconds": true,
	"notifications.enabled":                  true,
	"notifications.webhook_url":              true,
	"notifications.on_grab":                  true,
	"notifications.on_import":                true,
	"notifications.on_failure":               true,
	"notifications.on_health":                true,
	// Phase 3b settings
	"scheduler.LoanSync.interval_seconds":       true,
	"scheduler.ReturnDueLoans.interval_seconds": true,
	"scheduler.HoldSync.interval_seconds":       true,
	"loans.enabled":                             true,
	"loans.chain":                               true,
	"loans.auto_return":                         true,
	"loans.return_after_import":                 true,
	"loans.return_grace_hours":                  true,
	"loans.auto_place_holds":                    true,
	"loans.auto_borrow_holds":                   true,
	"loans.purchase_hint":                       true,
	"loans.quota.libby":                         true,
	"loans.quota.ia":                            true,
	"loans.quota.zlib":                          true,
	"loans.acsm_mode":                           true,
	"loans.acsm_local_dir":                      true,
	"loans.acsm_helper_url":                     true,
	"loans.ingest_wait_seconds":                 true,
	"lending.lcp_cmd":                           true,
	"lending.http_timeout_seconds":              true,
	"lending.browser_enabled":                   true,
	"lending.browser_binary":                    true,
	"lending.browser_profile_dir":               true,
	"lending.browser_headless":                  true,
	"lending.browser_timeout_seconds":           true,
	"libby.thunder_base":                        true,
	"libby.sentry_base":                         true,
	"libby.library_aliases":                     true,
	"zlib.domains":                              true,
	"zlib.daily_limit":                          true,
	"lending.allow_zlib_web_automatic":          true,
}

func (s *Server) handleGetSettings(w http.ResponseWriter, r *http.Request) {
	rows, err := s.DB.ListSettings(r.Context())
	if err != nil {
		s.internalError(w, r, err)
		return
	}
	items := make([]map[string]any, 0, len(rows))
	for _, row := range rows {
		items = append(items, map[string]any{"key": row.Key, "value": jsonValueOr(row.Value, "null")})
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": items})
}

func (s *Server) handlePutSettings(w http.ResponseWriter, r *http.Request) {
	raw, err := readBodyJSON(r)
	if err != nil {
		s.badBody(w, r, err)
		return
	}
	type kv struct {
		key string
		val any
	}
	updates := []kv{}
	if itemsRaw, ok := raw["items"]; ok {
		dec := json.NewDecoder(strings.NewReader(string(itemsRaw)))
		dec.DisallowUnknownFields()
		var list []struct {
			Key   string `json:"key"`
			Value any    `json:"value"`
		}
		if err := dec.Decode(&list); err != nil {
			s.badBody(w, r, err)
			return
		}
		for _, it := range list {
			updates = append(updates, kv{it.Key, it.Value})
		}
		delete(raw, "items")
	}
	for k, v := range raw {
		var val any
		dec := json.NewDecoder(strings.NewReader(string(v)))
		dec.UseNumber()
		if err := dec.Decode(&val); err != nil {
			s.badBody(w, r, err)
			return
		}
		updates = append(updates, kv{k, normalizeJSONNumbers(val)})
	}
	if len(updates) == 0 {
		writeError(w, r, http.StatusUnprocessableEntity, "validation_failed", "no settings provided", nil)
		return
	}
	for _, u := range updates {
		if !knownSettings[u.key] {
			writeError(w, r, http.StatusUnprocessableEntity, "validation_failed",
				"unknown setting "+u.key, map[string]any{"field": u.key})
			return
		}
	}
	for _, u := range updates {
		b, _ := json.Marshal(u.val)
		if err := s.DB.SetSetting(r.Context(), u.key, string(b)); err != nil {
			s.internalError(w, r, err)
			return
		}
	}
	s.handleGetSettings(w, r)
}

// ---- config ----

func (s *Server) configResponse() map[string]any {
	c := s.Cfg
	configFile := ""
	if c.ConfigPath != nil {
		configFile = *c.ConfigPath
	}
	oidc := c.Auth.OIDC
	return map[string]any{
		"config_file": configFile,
		"general": map[string]any{
			"home": c.Home, "backend": c.Backend, "library_dir": c.LibraryDir,
		},
		"libgen": map[string]any{"base_url": c.LibgenBase, "fallback_url": c.LibgenFallback},
		"ssh": map[string]any{
			"host": c.SSHHost, "inbox": c.Inbox, "ingest": c.Ingest, "library": c.Library,
			"series_map": c.SeriesMap, "downloads": c.SSHDownloads,
			"watcher_cmd": c.WatcherCmd, "sweep_cmd": c.SweepCmd,
			"kavita_db": c.KavitaDB, "kavita_url": c.KavitaURL, "library_id": c.LibraryID,
			"kavita_api_key": maskOrEmpty(c.KavitaAPIKey),
		},
		"zlib_phone": map[string]any{"enabled": c.ZlibEnabled, "serial": c.ZlibSerial},
		"database":   map[string]any{"path": c.DatabasePath},
		"hardcover": map[string]any{
			"api_url":    c.HardcoverAPIURL,
			"token_path": c.HardcoverTokenPath,
			"token":      maskAlways(c.HardcoverToken),
		},
		"api": map[string]any{
			"listen": c.API.Listen, "base_path": c.API.BasePath,
			"public_url": c.API.PublicURL, "api_key": maskAlways(c.API.APIKey),
			"request_log": c.API.RequestLog,
		},
		"auth": map[string]any{
			"mode": c.Auth.Mode, "session_ttl": c.Auth.SessionTTL.String(),
			"cookie_name": c.Auth.CookieName, "cookie_secure": c.Auth.CookieSecure,
			"oidc": map[string]any{
				"enabled": oidc.Enabled, "issuer_url": oidc.IssuerURL, "client_id": oidc.ClientID,
				"client_secret":  maskAlways(oidc.ClientSecret),
				"allowed_emails": oidc.AllowedEmails, "allowed_groups": oidc.AllowedGroups,
				"admin_groups": oidc.AdminGroups, "scopes": oidc.Scopes,
				"username_claim": oidc.UsernameClaim,
			},
		},
		"scheduler": map[string]any{"enabled": c.Scheduler.Enabled, "tick": c.Scheduler.Tick.String()},
	}
}

func (s *Server) handleGetConfig(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, s.configResponse())
}

func (s *Server) handlePutConfig(w http.ResponseWriter, r *http.Request) {
	body := map[string]any{}
	if err := decodeJSON(r, &body); err != nil {
		s.badBody(w, r, err)
		return
	}
	knownTop := map[string]bool{
		"general": true, "libgen": true, "ssh": true, "zlib_phone": true,
		"database": true, "api": true, "auth": true, "scheduler": true, "hardcover": true,
	}
	for k := range body {
		if !knownTop[k] {
			writeError(w, r, http.StatusUnprocessableEntity, "validation_failed",
				"unknown config section "+k, map[string]any{"field": k})
			return
		}
	}
	path := s.ConfigPath
	if path == "" {
		if s.Cfg != nil && s.Cfg.ConfigPath != nil {
			path = *s.Cfg.ConfigPath
		}
	}
	if path == "" {
		path = "librarry.toml"
	}
	doc := map[string]any{}
	if raw, err := os.ReadFile(path); err == nil {
		_ = toml.Unmarshal(raw, &doc)
	}
	restart := []string{}
	set := func(section, key string, v any) {
		sec, ok := doc[section].(map[string]any)
		if !ok {
			sec = map[string]any{}
			doc[section] = sec
		}
		sec[key] = v
	}
	getSec := func(name string) map[string]any {
		m, _ := body[name].(map[string]any)
		if m == nil {
			m = map[string]any{}
		}
		return m
	}
	// general
	for _, k := range []string{"backend", "library_dir"} {
		if v, ok := getSec("general")[k]; ok {
			set("general", k, v)
			if k == "backend" {
				restart = append(restart, "general.backend")
			}
		}
	}
	// libgen
	for _, k := range []string{"base_url", "fallback_url"} {
		if v, ok := getSec("libgen")[k]; ok {
			set("libgen", k, v)
		}
	}
	// ssh
	for _, k := range []string{"host", "inbox", "ingest", "library", "series_map", "downloads", "watcher_cmd", "sweep_cmd", "kavita_db", "kavita_url", "library_id"} {
		if v, ok := getSec("ssh")[k]; ok {
			set("ssh", k, v)
		}
	}
	if v, ok := getSec("ssh")["kavita_api_key"]; ok {
		str, _ := v.(string)
		if !strings.HasPrefix(str, "••••") {
			set("ssh", "kavita_api_key", str)
		}
	}
	// zlib_phone
	for _, k := range []string{"enabled", "serial"} {
		if v, ok := getSec("zlib_phone")[k]; ok {
			set("zlib_phone", k, v)
		}
	}
	// database
	if v, ok := getSec("database")["path"]; ok {
		set("database", "path", v)
		restart = append(restart, "database.path")
	}
	// api
	for _, k := range []string{"listen", "base_path", "public_url", "request_log"} {
		if v, ok := getSec("api")[k]; ok {
			set("api", k, v)
			if k == "listen" || k == "base_path" {
				restart = append(restart, "api."+k)
			}
		}
	}
	if v, ok := getSec("api")["api_key"]; ok {
		str, _ := v.(string)
		if !strings.HasPrefix(str, "••••") {
			set("api", "api_key", str)
			restart = append(restart, "api.api_key")
		}
	}
	// auth
	for _, k := range []string{"mode", "cookie_name", "cookie_secure", "session_ttl", "admin_username", "admin_password_file"} {
		if v, ok := getSec("auth")[k]; ok {
			set("auth", k, v)
			if k == "mode" {
				restart = append(restart, "auth.mode")
			}
		}
	}
	if oidc, ok := getSec("auth")["oidc"].(map[string]any); ok {
		for _, k := range []string{"enabled", "issuer_url", "client_id", "allowed_emails", "allowed_groups", "admin_groups", "scopes", "username_claim"} {
			if v, ok := oidc[k]; ok {
				setOIDC(doc, k, v)
			}
		}
		if v, ok := oidc["client_secret"]; ok {
			str, _ := v.(string)
			if !strings.HasPrefix(str, "••••") {
				setOIDC(doc, "client_secret", str)
				restart = append(restart, "auth.oidc.client_secret")
			}
		}
	}
	// scheduler
	for _, k := range []string{"enabled", "tick"} {
		if v, ok := getSec("scheduler")[k]; ok {
			set("scheduler", k, v)
		}
	}
	// hardcover
	for _, k := range []string{"api_url", "token_path"} {
		if v, ok := getSec("hardcover")[k]; ok {
			set("hardcover", k, v)
		}
	}
	if v, ok := getSec("hardcover")["token"]; ok {
		str, _ := v.(string)
		if !strings.HasPrefix(str, "••••") {
			set("hardcover", "token", str)
		}
	}
	// Write atomically (tmp + rename, 0600).
	if err := writeTOMLAtomic(path, doc); err != nil {
		s.internalError(w, r, err)
		return
	}
	s.ConfigPath = path
	writeJSON(w, http.StatusOK, map[string]any{
		"updated":          true,
		"requires_restart": len(restart) > 0,
		"restart_fields":   restart,
	})
}

func setOIDC(doc map[string]any, key string, v any) {
	authSec, ok := doc["auth"].(map[string]any)
	if !ok {
		authSec = map[string]any{}
		doc["auth"] = authSec
	}
	oidc, ok := authSec["oidc"].(map[string]any)
	if !ok {
		oidc = map[string]any{}
		authSec["oidc"] = oidc
	}
	oidc[key] = v
}

func writeTOMLAtomic(path string, doc map[string]any) error {
	dir := filepath.Dir(path)
	if dir != "" && dir != "." {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return err
		}
	}
	tmp, err := os.CreateTemp(dir, ".librarry-toml-*")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	ok := false
	defer func() {
		tmp.Close()
		if !ok {
			os.Remove(tmpName)
		}
	}()
	if err := toml.NewEncoder(tmp).Encode(doc); err != nil {
		return err
	}
	if err := tmp.Sync(); err != nil {
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Chmod(tmpName, 0o600); err != nil {
		return err
	}
	if err := os.Rename(tmpName, path); err != nil {
		return err
	}
	ok = true
	return nil
}

// ---- backups ----

func (s *Server) handlePostBackup(w http.ResponseWriter, r *http.Request) {
	if s.Jobs == nil {
		writeError(w, r, http.StatusServiceUnavailable, "internal", "job manager unavailable", nil)
		return
	}
	j, dedup, err := s.Jobs.Enqueue(r.Context(), store.JobInput{Name: "Backup", TriggerSrc: "api"})
	if err != nil {
		s.internalError(w, r, err)
		return
	}
	resp := s.jobJSON(j, true)
	if dedup {
		resp["deduplicated"] = true
	}
	writeJSON(w, http.StatusAccepted, resp)
}

func (s *Server) handleListBackups(w http.ResponseWriter, r *http.Request) {
	home := "."
	if s.Cfg != nil && s.Cfg.Home != "" {
		home = s.Cfg.Home
	}
	backupDir := filepath.Join(home, "backups")
	entries, err := os.ReadDir(backupDir)
	if err != nil {
		if os.IsNotExist(err) {
			writeJSON(w, http.StatusOK, map[string]any{"items": []any{}})
			return
		}
		s.internalError(w, r, err)
		return
	}
	type item struct {
		Name      string `json:"name"`
		Path      string `json:"path"`
		SizeBytes int64  `json:"size_bytes"`
		CreatedAt string `json:"created_at"`
	}
	items := []item{}
	for _, e := range entries {
		name := e.Name()
		if e.IsDir() || !strings.HasPrefix(name, "librarry-") || !strings.HasSuffix(name, ".db") {
			continue
		}
		p := filepath.Join(backupDir, name)
		st, serr := e.Info()
		if serr != nil {
			continue
		}
		items = append(items, item{Name: name, Path: p, SizeBytes: st.Size(),
			CreatedAt: st.ModTime().UTC().Format(store.TimeFormat)})
	}
	sort.Slice(items, func(i, j int) bool { return items[i].Name > items[j].Name })
	writeJSON(w, http.StatusOK, map[string]any{"items": items})
}

// readBodyJSON reads a JSON object body into raw message values.
func readBodyJSON(r *http.Request) (map[string]json.RawMessage, error) {
	raw := map[string]json.RawMessage{}
	if r.Body == nil {
		return nil, errors.New("request body required")
	}
	defer r.Body.Close()
	dec := json.NewDecoder(r.Body)
	if err := dec.Decode(&raw); err != nil {
		return nil, err
	}
	return raw, nil
}

var _ = auth.ClientIP
var _ = strconv.Itoa
var _ = time.Now
