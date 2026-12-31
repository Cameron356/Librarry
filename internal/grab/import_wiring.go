package grab

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/Cameron356/librarry/internal/config"
	"github.com/Cameron356/librarry/internal/ingest"
	"github.com/Cameron356/librarry/internal/kavita"
	"github.com/Cameron356/librarry/internal/queue"
	"github.com/Cameron356/librarry/internal/remote"
	"github.com/Cameron356/librarry/internal/seriesmap"
	"github.com/Cameron356/librarry/internal/store"
)

// ImportOutcome is the result of moving/ingesting a downloaded file into the
// library (local copy or ssh ingest + Kavita verification).
type ImportOutcome struct {
	LibraryPath     string
	LocalPath       string
	Size            *int64
	Pages           *int64
	MediaErrors     *int64
	KavitaSeriesID  *int64
	KavitaVolumeID  *int64
	MapAction       string
	WatcherConverts bool
}

// ImportFunc is the injectable import step (tests supply a fake to avoid ssh).
// clientCompleted is true when path is a download-client completed path
// (routed by [ssh] inbox/downloads), false for a direct libgen/zlib fetch.
type ImportFunc func(ctx context.Context, qi *store.QueueItem, sourcePath string, clientCompleted bool, log func(string)) (*ImportOutcome, error)

// StageError identifies which pipeline stage failed (ingest or verify).
type StageError struct {
	Stage  string
	Reason string
	Err    error
}

func (e *StageError) Error() string {
	if e.Reason != "" {
		return e.Reason
	}
	if e.Err != nil {
		return e.Err.Error()
	}
	return "import failed at " + e.Stage
}
func (e *StageError) Unwrap() error { return e.Err }

// RemotePipeline mirrors jobs.RemotePipeline (ingest + Kavita) so jobs can keep
// using its fake in tests.
type RemotePipeline interface {
	IngestItem(item map[string]any, localFile string, state map[string]any, log func(string)) (map[string]any, error)
	ScanAndRefresh(scanWait, refreshWait float64, log func(string)) (map[string]any, error)
	DBStatus(series, num *string) (map[string]any, error)
}

// InboxIngester is implemented by pipelines that can register an already
// present inbox file.
type InboxIngester interface {
	IngestOnInbox(item map[string]any, state map[string]any, log func(string)) (map[string]any, error)
}

type defaultRemote struct{}

func (defaultRemote) IngestItem(item map[string]any, localFile string, state map[string]any, log func(string)) (map[string]any, error) {
	return ingest.IngestItem(item, localFile, state, log)
}
func (defaultRemote) IngestOnInbox(item map[string]any, state map[string]any, log func(string)) (map[string]any, error) {
	return ingest.IngestOnInbox(item, state, log)
}
func (defaultRemote) ScanAndRefresh(scanWait, refreshWait float64, log func(string)) (map[string]any, error) {
	return kavita.ScanAndRefresh(scanWait, refreshWait, log)
}
func (defaultRemote) DBStatus(series, num *string) (map[string]any, error) {
	return kavita.DBStatus(series, num)
}

func (e *Env) remotePipeline() RemotePipeline {
	if e.Remote != nil {
		return e.Remote
	}
	return defaultRemote{}
}

func (e *Env) ingestOnInbox(item map[string]any, state map[string]any, log func(string)) (map[string]any, error) {
	if e.IngestOnInbox != nil {
		return e.IngestOnInbox(item, state, log)
	}
	if in, ok := e.Remote.(InboxIngester); ok {
		return in.IngestOnInbox(item, state, log)
	}
	return ingest.IngestOnInbox(item, state, log)
}

func sshBackend(cfg *config.Settings) bool {
	if cfg == nil {
		return false
	}
	b := strings.ToLower(strings.TrimSpace(cfg.Backend))
	return b != "" && b != "local"
}

func itemForQueue(qi *store.QueueItem) map[string]any {
	return map[string]any{
		"series": qi.Series,
		"num":    qi.Num,
		"title":  qi.Title,
		"author": qi.Author,
		"query":  qi.Query,
	}
}

func queueExt(qi *store.QueueItem) string {
	ext := strings.ToLower(strings.TrimPrefix(qi.Ext, "."))
	if ext == "" {
		ext = strings.ToLower(strings.TrimPrefix(filepath.Ext(qi.File), "."))
	}
	if ext == "" {
		ext = "epub"
	}
	return ext
}

// RouteCompletedPath classifies a completed download path for the ssh backend.
func RouteCompletedPath(cfg *config.Settings, path string) string {
	if cfg == nil {
		return "outside"
	}
	p := strings.TrimSpace(path)
	if p == "" {
		return "outside"
	}
	under := func(dir string) bool {
		d := strings.TrimRight(strings.TrimSpace(dir), "/")
		if d == "" {
			return false
		}
		return p == d || strings.HasPrefix(p, d+"/")
	}
	if under(cfg.Inbox) {
		return "inbox"
	}
	if cfg.SSHDownloads != "" && under(cfg.SSHDownloads) {
		return "downloads"
	}
	return "outside"
}

// resolveLocalFile returns a readable local file for path. A directory is
// searched for the item file (best match by extension/title tokens).
func resolveLocalFile(path, title, ext string) (string, error) {
	st, err := os.Stat(path)
	if err != nil {
		return "", fmt.Errorf("completed path not readable locally: %s", path)
	}
	if !st.IsDir() {
		return path, nil
	}
	want := queue.Tokens(title)
	best := ""
	bestScore := -1
	var walk func(dir string)
	walk = func(dir string) {
		entries, rerr := os.ReadDir(dir)
		if rerr != nil {
			return
		}
		for _, e := range entries {
			name := e.Name()
			if strings.HasPrefix(name, ".") || strings.HasSuffix(name, ".part") || strings.HasSuffix(name, ".tmp") {
				continue
			}
			full := filepath.Join(dir, name)
			if e.IsDir() {
				walk(full)
				continue
			}
			score := 0
			low := strings.ToLower(name)
			if ext != "" && strings.HasSuffix(low, "."+strings.ToLower(ext)) {
				score += 3
			}
			ct := queue.Tokens(strings.TrimSuffix(name, filepath.Ext(name)))
			for t := range want {
				if ct[t] {
					score++
				}
			}
			if score > bestScore {
				bestScore = score
				best = full
			}
		}
	}
	walk(path)
	if best == "" {
		return "", fmt.Errorf("completed path %s contains no file", path)
	}
	return best, nil
}

func copyFileTo(src, dst string) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
		return err
	}
	tmp := dst + ".part"
	out, err := os.OpenFile(tmp, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o644)
	if err != nil {
		return err
	}
	if _, err := io.Copy(out, in); err != nil {
		out.Close()
		os.Remove(tmp)
		return err
	}
	if err := out.Close(); err != nil {
		os.Remove(tmp)
		return err
	}
	return os.Rename(tmp, dst)
}

// localSave copies a downloaded file into <library_dir>/<dst>/<filename><ext>.
func localSave(qi *store.QueueItem, localFile string, cfg *config.Settings) (*ImportOutcome, error) {
	if cfg == nil || cfg.LibraryDir == "" {
		return nil, &StageError{Stage: "ingest", Reason: "library_dir not configured"}
	}
	item := itemForQueue(qi)
	ext := queueExt(qi)
	entry := seriesmap.BuildEntry(item)
	extDot := "." + strings.TrimPrefix(ext, ".")
	dst := filepath.Join(cfg.LibraryDir, seriesmap.GetStr(entry, "dst"), seriesmap.GetStr(entry, "filename")+extDot)
	if err := copyFileTo(localFile, dst); err != nil {
		return nil, &StageError{Stage: "ingest", Reason: "copy: " + err.Error(), Err: err}
	}
	var size *int64
	if st, serr := os.Stat(dst); serr == nil {
		sz := st.Size()
		size = &sz
	}
	return &ImportOutcome{LibraryPath: dst, LocalPath: dst, Size: size}, nil
}

const (
	remoteScanWait       = 15.0
	remoteRefreshWait    = 10.0
	remoteVerifyAttempts = 6
	remoteVerifyPoll     = 3 * time.Second
)

func anyMap(v any) map[string]any {
	if m, ok := v.(map[string]any); ok {
		return m
	}
	return nil
}
func anyFloat(v any) float64 {
	switch t := v.(type) {
	case float64:
		return t
	case float32:
		return float64(t)
	case int:
		return float64(t)
	case int64:
		return float64(t)
	case string:
		var f float64
		fmt.Sscanf(strings.TrimSpace(t), "%g", &f)
		return f
	}
	return 0
}
func anyInt64(v any) (int64, bool) {
	switch t := v.(type) {
	case float64:
		return int64(t), true
	case int:
		return int64(t), true
	case int64:
		return t, true
	case string:
		var n int64
		if _, err := fmt.Sscanf(strings.TrimSpace(t), "%d", &n); err == nil {
			return n, true
		}
	}
	return 0, false
}
func anyStringList(v any) []string {
	out := []string{}
	switch t := v.(type) {
	case []any:
		for _, e := range t {
			if s, ok := e.(string); ok {
				out = append(out, s)
			} else {
				out = append(out, fmt.Sprintf("%v", e))
			}
		}
	case []string:
		out = append(out, t...)
	}
	return out
}
func mapStr(m map[string]any, key string) string {
	if m == nil {
		return ""
	}
	v, ok := m[key]
	if !ok || v == nil {
		return ""
	}
	if s, ok := v.(string); ok {
		return s
	}
	return fmt.Sprintf("%v", v)
}

// verifyInKavita runs the baseline -> scan/refresh -> DB verify sequence used by
// the phase-2 ssh pipeline. It returns the matched volume metadata.
func (e *Env) verifyInKavita(ctx context.Context, qi *store.QueueItem, item map[string]any, libraryPath string, rp RemotePipeline, log func(string)) (*ImportOutcome, error) {
	out := &ImportOutcome{LibraryPath: libraryPath}
	var baseline any
	if db, derr := rp.DBStatus(nil, nil); derr == nil {
		if v, ok := db["mediaerrors"]; ok {
			baseline = v
		} else {
			baseline = float64(0)
		}
	} else {
		log(fmt.Sprintf("  baseline db_status error: %s", truncateStr(derr.Error(), 150)))
	}
	if _, serr := rp.ScanAndRefresh(remoteScanWait, remoteRefreshWait, log); serr != nil {
		reason := "Kavita scan/refresh failed: " + truncateStr(serr.Error(), 200)
		return nil, &StageError{Stage: "verify", Reason: reason, Err: serr}
	}
	series := qi.Series
	if series == "" {
		series = qi.Title
	}
	num := qi.Num
	if num == "" {
		num = "None"
	}
	var last map[string]any
	var matchRes map[string]any
	ok := false
	for attempt := 0; attempt < remoteVerifyAttempts; attempt++ {
		db, derr := rp.DBStatus(&series, &num)
		if derr != nil {
			last = map[string]any{"error": truncateStr(derr.Error(), 200)}
		} else {
			last = db
			match := anyMap(db["match"])
			me := anyFloat(db["mediaerrors"])
			base := anyFloat(baseline)
			if match != nil {
				if vol := anyMap(match["volume"]); vol != nil && anyFloat(vol["pages"]) > 0 && me <= base {
					ok = true
					matchRes = db
					break
				}
			}
		}
		if attempt < remoteVerifyAttempts-1 {
			if ctx.Err() != nil {
				return nil, ctx.Err()
			}
			select {
			case <-ctx.Done():
				return nil, ctx.Err()
			case <-time.After(remoteVerifyPoll):
			}
		}
	}
	if !ok {
		var match map[string]any
		var me any
		if last != nil {
			match = anyMap(last["match"])
			me = last["mediaerrors"]
		}
		var reason string
		if last != nil && mapStr(last, "error") != "" {
			reason = fmt.Sprintf("DB verification error: %s", truncateStr(mapStr(last, "error"), 200))
		} else if me != nil && anyFloat(me) != 0 {
			reason = fmt.Sprintf("MediaError count is %v after ingest", me)
		} else if match == nil {
			reason = fmt.Sprintf("not found in Kavita DB as series '%s' #%s", series, num)
		} else if vol := anyMap(match["volume"]); vol != nil && anyFloat(vol["pages"]) <= 0 {
			reason = fmt.Sprintf("volume found but page count is 0 (pages=%v)", vol["pages"])
		} else {
			reason = "DB verification failed"
		}
		return nil, &StageError{Stage: "verify", Reason: reason}
	}
	match := anyMap(matchRes["match"])
	vol := anyMap(match["volume"])
	if files := anyStringList(vol["files"]); len(files) > 0 {
		out.LibraryPath = files[0]
	}
	if pages, okp := anyInt64(vol["pages"]); okp {
		out.Pages = &pages
	}
	if me, okm := anyInt64(matchRes["mediaerrors"]); okm {
		out.MediaErrors = &me
	}
	sr := anyMap(match["series"])
	if id, oki := anyInt64(sr["id"]); oki {
		out.KavitaSeriesID = &id
	}
	if id, oki := anyInt64(vol["id"]); oki {
		out.KavitaVolumeID = &id
	}
	log(fmt.Sprintf("verify OK %s series_id=%v volume=%v pages=%v mediaerrors=%v",
		qi.Title, sr["id"], vol["name"], vol["pages"], matchRes["mediaerrors"]))
	return out, nil
}

func outcomeFromIngest(res map[string]any) *ImportOutcome {
	out := &ImportOutcome{LibraryPath: mapStr(res, "library_path")}
	if sz, ok := anyInt64(res["library_size"]); ok && sz > 0 {
		out.Size = &sz
	}
	out.MapAction = mapStr(res, "map_action")
	return out
}

func (e *Env) defaultImport(ctx context.Context, qi *store.QueueItem, sourcePath string, clientCompleted bool, log func(string)) (*ImportOutcome, error) {
	cfg := e.Cfg
	if cfg == nil {
		cfg = config.GetSettings()
	}
	item := itemForQueue(qi)
	ext := queueExt(qi)
	state := map[string]any{"ext": ext}
	rp := e.remotePipeline()

	if !clientCompleted {
		// Direct fetch: sourcePath is a local file already fetched by libgen/zlib.
		if !sshBackend(cfg) {
			out, err := localSave(qi, sourcePath, cfg)
			if err != nil {
				return nil, err
			}
			return out, nil
		}
		log(fmt.Sprintf("ingest start %s file=%s (backend=ssh host=%s)", qi.Title, sourcePath, cfg.SSHHost))
		ingRes, err := rp.IngestItem(item, sourcePath, state, log)
		if err != nil {
			return nil, &StageError{Stage: "ingest", Reason: truncateStr(err.Error(), 300), Err: err}
		}
		out := outcomeFromIngest(ingRes)
		log(fmt.Sprintf("ingest ok %s -> %s", qi.Title, out.LibraryPath))
		if e.Remote != nil || cfg.KavitaAPIKey != "" {
			vout, verr := e.verifyInKavita(ctx, qi, item, out.LibraryPath, rp, log)
			if verr != nil {
				return nil, verr
			}
			vout.Size = out.Size
			vout.MapAction = out.MapAction
			return vout, nil
		}
		return out, nil
	}

	// Client-completed download path.
	if !sshBackend(cfg) {
		file, err := resolveLocalFile(sourcePath, qi.Title, ext)
		if err != nil {
			return nil, &StageError{Stage: "ingest", Reason: err.Error(), Err: err}
		}
		qi.File = file
		qi.LocalPath = file
		out, err := localSave(qi, file, cfg)
		if err != nil {
			return nil, err
		}
		return out, nil
	}
	route := RouteCompletedPath(cfg, sourcePath)
	switch route {
	case "inbox":
		res, err := e.ingestOnInbox(item, state, log)
		if err != nil {
			return nil, &StageError{Stage: "ingest", Reason: truncateStr(err.Error(), 300), Err: err}
		}
		out := outcomeFromIngest(res)
		qi.File = sourcePath
		if e.Remote != nil || cfg.KavitaAPIKey != "" {
			vout, verr := e.verifyInKavita(ctx, qi, item, out.LibraryPath, rp, log)
			if verr == nil {
				vout.Size = out.Size
				vout.MapAction = out.MapAction
				return vout, nil
			}
			log(fmt.Sprintf("  kavita verify skipped/failed (best-effort): %v", verr))
		}
		return out, nil
	case "downloads":
		file := sourcePath
		if filepath.Ext(file) == "" {
			// Remote directory: ask the host for its first file.
			if res, err := remote.SSHShell(fmt.Sprintf("find %s -maxdepth 2 -type f | head -1", remote.ShellQuote(file)), 30, false); err == nil {
				if f := strings.TrimSpace(res.Stdout); f != "" {
					file = f
				}
			}
		}
		localDir := filepath.Join(cfg.Work, "queue-"+strconv.FormatInt(qi.ID, 10))
		if err := os.MkdirAll(localDir, 0o700); err != nil {
			return nil, &StageError{Stage: "ingest", Reason: err.Error(), Err: err}
		}
		localPath := filepath.Join(localDir, filepath.Base(file))
		scp := e.ScpFrom
		if scp == nil {
			scp = func(remotePath, local string) error { return remote.ScpFrom(remotePath, local, 180) }
		}
		if err := scp(file, localPath); err != nil {
			return nil, &StageError{Stage: "ingest", Reason: truncateStr(err.Error(), 300), Err: err}
		}
		qi.File = localPath
		qi.LocalPath = localPath
		log(fmt.Sprintf("ingest start %s file=%s (backend=ssh host=%s)", qi.Title, localPath, cfg.SSHHost))
		ingRes, err := rp.IngestItem(item, localPath, state, log)
		if err != nil {
			return nil, &StageError{Stage: "ingest", Reason: truncateStr(err.Error(), 300), Err: err}
		}
		out := outcomeFromIngest(ingRes)
		log(fmt.Sprintf("ingest ok %s -> %s", qi.Title, out.LibraryPath))
		if e.Remote != nil || cfg.KavitaAPIKey != "" {
			vout, verr := e.verifyInKavita(ctx, qi, item, out.LibraryPath, rp, log)
			if verr == nil {
				vout.Size = out.Size
				vout.MapAction = out.MapAction
				return vout, nil
			}
			log(fmt.Sprintf("  kavita verify skipped/failed (best-effort): %v", verr))
		}
		return out, nil
	default:
		return nil, &StageError{Stage: "ingest",
			Reason: fmt.Sprintf("completed path %s is outside [ssh] inbox/downloads", sourcePath)}
	}
}

func (e *Env) runImport(ctx context.Context, qi *store.QueueItem, sourcePath string, clientCompleted bool, log func(string)) (*ImportOutcome, error) {
	if e.Import != nil {
		return e.Import(ctx, qi, sourcePath, clientCompleted, log)
	}
	return e.defaultImport(ctx, qi, sourcePath, clientCompleted, log)
}

func truncateStr(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n]
}

var _ = errors.New
