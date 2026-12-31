// Package runner orchestrates run: lock, fetch, ingest, verify, report/verify commands.
package runner

import (
	"errors"
	"fmt"
	"io"
	"math"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/Cameron356/librarry/internal/config"
	"github.com/Cameron356/librarry/internal/enrich"
	"github.com/Cameron356/librarry/internal/ingest"
	"github.com/Cameron356/librarry/internal/kavita"
	"github.com/Cameron356/librarry/internal/queue"
	"github.com/Cameron356/librarry/internal/report"
	"github.com/Cameron356/librarry/internal/seriesmap"
	"github.com/Cameron356/librarry/internal/sources/libgen"
	"github.com/Cameron356/librarry/internal/sources/zlibphone"
	"github.com/Cameron356/librarry/internal/verify"
)

// RunLogger writes per-run logs.
type RunLogger struct {
	Path string
	f    *os.File
	mu   sync.Mutex
}

func NewRunLogger(paths *config.Settings) (*RunLogger, error) {
	if err := paths.Ensure(); err != nil {
		return nil, err
	}
	p := filepath.Join(paths.Logs, fmt.Sprintf("run-%s.log", time.Now().Format("20060102-150405")))
	f, err := os.OpenFile(p, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
	if err != nil {
		return nil, err
	}
	return &RunLogger{Path: p, f: f}, nil
}

func (l *RunLogger) Log(msg string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.f != nil {
		l.f.WriteString(config.LogLine(msg) + "\n")
	}
}

func (l *RunLogger) Close() {
	if l.f != nil {
		l.f.Close()
	}
}

func AcquireLock(paths *config.Settings) (*os.File, error) {
	if err := paths.Ensure(); err != nil {
		return nil, err
	}
	f, err := os.OpenFile(paths.Lock, os.O_RDWR|os.O_CREATE|os.O_APPEND, 0o644)
	if err != nil {
		return nil, err
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		f.Close()
		return nil, nil
	}
	f.Truncate(0)
	f.Seek(0, io.SeekStart)
	f.WriteString(fmt.Sprintf("%d\n", os.Getpid()))
	return f, nil
}

func ReleaseLock(f *os.File) {
	if f == nil {
		return
	}
	syscall.Flock(int(f.Fd()), syscall.LOCK_UN)
	f.Close()
}

func stateStr(st map[string]any, key string) string {
	if st == nil {
		return ""
	}
	v, ok := st[key]
	if !ok || v == nil {
		return ""
	}
	if s, ok := v.(string); ok {
		return s
	}
	return fmt.Sprintf("%v", v)
}

func isVerified(st map[string]any) bool {
	return stateStr(st, "status") == "downloaded" && stateStr(st, "stage") == "verified"
}

func fileExists(p string) bool {
	if p == "" {
		return false
	}
	st, err := os.Stat(p)
	return err == nil && !st.IsDir()
}

func needsFetch(item queue.Item, st map[string]any) bool {
	if isVerified(st) {
		return false
	}
	if stateStr(st, "status") == "downloaded" {
		stage := stateStr(st, "stage")
		if stage == "downloaded" || stage == "ingested" {
			if stage == "ingested" {
				return false
			}
			return !fileExists(stateStr(st, "file"))
		}
	}
	failedStage := stateStr(st, "failed_stage")
	if (failedStage == "ingest" || failedStage == "verify") && fileExists(stateStr(st, "file")) {
		return false
	}
	return true
}

func pyRepr(s string) string {
	// Match Python repr(str): use single quotes unless the string contains a
	// single quote and no double quote, in which case double quotes are used.
	quote := byte('\'')
	if strings.ContainsRune(s, '\'') && !strings.ContainsRune(s, '"') {
		quote = '"'
	}
	var b strings.Builder
	b.WriteByte(quote)
	for _, r := range s {
		switch r {
		case '\\':
			b.WriteString(`\\`)
		case '\n':
			b.WriteString(`\n`)
		case '\r':
			b.WriteString(`\r`)
		case '	':
			b.WriteString(string([]byte{92, 116}))
		default:
			if r == rune(quote) {
				b.WriteByte('\\')
			}
			b.WriteRune(r)
		}
	}
	b.WriteByte(quote)
	return b.String()
}

func truncateRunes(s string, n int) string {
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	return string(r[:n])
}

func truncateBytes(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n]
}

func pyVal(v any) string {
	if v == nil {
		return "None"
	}
	switch t := v.(type) {
	case string:
		return t
	case bool:
		if t {
			return "True"
		}
		return "False"
	case float64:
		if t == float64(int64(t)) {
			return strconv.FormatInt(int64(t), 10)
		}
		return strconv.FormatFloat(t, 'f', -1, 64)
	case []string:
		return fmt.Sprintf("%v", t)
	}
	return fmt.Sprintf("%v", v)
}

func limitVal(limit *int) string {
	if limit == nil {
		return "None"
	}
	return strconv.Itoa(*limit)
}

func dryRun(queueItems []queue.Item, state map[string]map[string]any, paths *config.Settings, log *RunLogger, limit *int, maxCandidates int) {
	pending := []queue.Item{}
	for _, it := range queueItems {
		st := state[queue.ItemKey(it)]
		if !isVerified(st) {
			pending = append(pending, it)
		}
	}
	if limit != nil && len(pending) > *limit {
		pending = pending[:*limit]
	}
	byKey := map[string]queue.Item{}
	for _, it := range pending {
		byKey[queue.ItemKey(it)] = it
	}
	for _, it := range queueItems {
		k := queue.ItemKey(it)
		if _, ok := byKey[k]; !ok {
			st := state[k]
			if isVerified(st) {
				fmt.Printf("[DRY-SKIP] %s already downloaded/verified\n", queue.ItemDisplay(it))
			} else {
				fmt.Printf("[DRY-PENDING] %s (not selected by --limit)\n", queue.ItemDisplay(it))
			}
			continue
		}
		st := state[k]
		if st == nil {
			st = map[string]any{}
		}
		log.Log("DRY item " + queue.ItemDisplay(it))
		if stateStr(st, "status") == "downloaded" && stateStr(st, "stage") == "downloaded" && fileExists(stateStr(st, "file")) {
			fmt.Printf("[DRY] %s already fetched locally -> would ingest: %s\n", queue.ItemDisplay(it), stateStr(st, "file"))
			continue
		}
		if stateStr(st, "stage") == "ingested" {
			fmt.Printf("[DRY] %s already ingested -> would verify in Kavita\n", queue.ItemDisplay(it))
			continue
		}
		queries := libgen.QueriesFor(it)
		op := libgen.Opener()
		rows := []map[string]any{}
		seen := map[string]bool{}
		searchErrors := []string{}
		for _, q := range queries {
			rr, err := libgen.Search(op, q, 40)
			if err != nil {
				rr = nil
				searchErrors = append(searchErrors, fmt.Sprintf("%s: %s", q, truncateBytes(err.Error(), 60)))
			}
			log.Log(fmt.Sprintf("  dry search %s: %d rows", pyRepr(q), len(rr)))
			for _, r := range rr {
				md5, _ := r["md5"].(string)
				if md5 != "" && !seen[md5] {
					seen[md5] = true
					rows = append(rows, r)
				}
			}
		}
		cands := libgen.ScoreCandidates(rows, it, []string{"epub"})
		fallback := false
		if len(cands) == 0 {
			cands = libgen.ScoreCandidates(rows, it, libgen.FALLBACK_EXTS)
			fallback = len(cands) > 0
		}
		if len(cands) == 0 {
			fmt.Printf("[DRY-MISS] %s would be nopick (queries=%d, rows=%d, errors=%d)\n",
				queue.ItemDisplay(it), len(queries), len(rows), len(searchErrors))
			log.Log(fmt.Sprintf("  dry nopick rows=%d errors=%v", len(rows), searchErrors))
			continue
		}
		c := cands[0]
		kind := "epub"
		if fallback {
			kind = fmt.Sprintf("fallback %s -> watcher converts", pyVal(c["ext"]))
		}
		md5, _ := c["md5"].(string)
		title, _ := c["title"].(string)
		lang := "None"
		if v, ok := c["lang"]; ok && v != nil {
			lang = pyVal(v)
		}
		fmt.Printf("[DRY] %s would fetch %s md5=%s score=%s title=%s lang=%s (no download, no remote writes)\n",
			queue.ItemDisplay(it), kind, truncateBytes(md5, 8), pyVal(c["score"]),
			pyRepr(truncateRunes(title, 60)), lang)
	}
}

func fetchWorker(it queue.Item, paths *config.Settings, log *RunLogger, maxCandidates int, useZlib bool, zlibSrc *zlibphone.ZlibPhoneSource, zlibLock *sync.Mutex) map[string]any {
	series := queue.Str(it, "series")
	title := queue.Str(it, "title")
	itemDir := filepath.Join(paths.Work, truncateRunes(config.SafeFilename(series+"__"+title), 150))
	res, err := libgen.FetchItem(it, itemDir, log.Log, maxCandidates, 0)
	if err != nil {
		res = map[string]any{
			"status": "failed",
			"reason": fmt.Sprintf("libgen exception: %s", truncateRunes(err.Error(), 180)),
			"source": "libgen-direct",
		}
	}
	if stateStr(res, "status") != "downloaded" && useZlib && zlibSrc != nil {
		zlibLock.Lock()
		var zres map[string]any
		func() {
			defer func() {
				if rec := recover(); rec != nil {
					zres = map[string]any{
						"status": "failed", "source": "zlib-phone",
						"reason": fmt.Sprintf("phone exception: %s", truncateRunes(fmt.Sprintf("%v", rec), 150)),
					}
				}
			}()
			zres = zlibSrc.FetchItem(it, log.Log)
		}()
		zlibLock.Unlock()
		zstatus := stateStr(zres, "status")
		if zstatus == "downloaded" {
			if _, ok := zres["reason"]; !ok {
				zres["reason"] = ""
			}
			res = zres
		} else if stateStr(res, "status") == "nopick" && zstatus == "nopick" {
			res["reason"] = strings.Trim(stateStr(res, "reason")+"; zlib: "+stateStr(zres, "reason"), "; ")
			res["zlib_reason"] = stateStr(zres, "reason")
		} else if stateStr(res, "status") == "nopick" {
			res = zres
			res["reason"] = "libgen: nopick; zlib: " + stateStr(res, "reason")
		} else {
			res["zlib_reason"] = stateStr(zres, "reason")
		}
	}
	if stateStr(res, "status") == "downloaded" && stateStr(res, "ext") == "epub" {
		func() {
			defer func() {
				if rec := recover(); rec != nil {
					res["metadata_enrichment"] = map[string]any{
						"performed": false, "error": truncateRunes(fmt.Sprintf("%v", rec), 200),
					}
					log.Log(fmt.Sprintf("  enrichment error (continuing): %s", truncateRunes(fmt.Sprintf("%v", rec), 150)))
				}
			}()
			file := stateStr(res, "file")
			var smMap map[string]any
			if m, ok := res["source_meta"].(map[string]any); ok {
				smMap = m
			}
			info := enrich.EnrichEpub(file, it, enrich.EnrichOptions{
				SourceMeta: enrich.SourceMetaFromMap(smMap),
				Log:        log.Log,
			})
			res["metadata_enrichment"] = info
			if info.Performed {
				lookupSrc := "None"
				if info.Lookup != nil {
					lookupSrc = info.Lookup.Source
				}
				errStr := "None"
				if info.Error != nil {
					errStr = *info.Error
				}
				log.Log(fmt.Sprintf("  enrichment %s: cover_embedded=%v lookup=%s error=%s",
					queue.ItemDisplay(it), info.CoverEmbedded, lookupSrc, errStr))
			}
			fresh := verify.ReadEpubMeta(file)
			if fresh != nil {
				if _, ok := res["epub_title"]; ok || fresh.Title != "" {
					res["epub_title"] = fresh.Title
				}
				if _, ok := res["epub_author"]; ok || fresh.Creator != "" {
					res["epub_author"] = fresh.Creator
				}
				if _, ok := res["epub_language"]; ok || fresh.Language != "" {
					res["epub_language"] = fresh.Language
				}
			}
		}()
	}
	return res
}

func localSave(item queue.Item, localFile string, settings *config.Settings) (map[string]any, error) {
	entry := seriesmap.BuildEntry(item)
	ext := filepath.Ext(localFile)
	if ext == "" {
		ext = ".epub"
	}
	dest := filepath.Join(settings.LibraryDir, seriesmap.GetStr(entry, "dst"), seriesmap.GetStr(entry, "filename")+ext)
	if err := os.MkdirAll(filepath.Dir(dest), 0o755); err != nil {
		return nil, err
	}
	srcStat, err := os.Stat(localFile)
	if err != nil {
		return nil, err
	}
	destStat, derr := os.Stat(dest)
	if !(derr == nil && destStat.Size() == srcStat.Size()) {
		tmp := dest + ".part"
		if err := copyFile(localFile, tmp); err != nil {
			return nil, err
		}
		if err := os.Rename(tmp, dest); err != nil {
			os.Remove(tmp)
			return nil, err
		}
	}
	return map[string]any{
		"stage":        "verified",
		"backend":      "local",
		"local_path":   dest,
		"library_path": dest,
		"pages":        nil,
		"mediaerrors":  nil,
		"verified_at":  time.Now().Format("2006-01-02 15:04:05"),
	}, nil
}

func copyFile(src, dst string) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := os.OpenFile(dst, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o644)
	if err != nil {
		return err
	}
	if _, err := io.Copy(out, in); err != nil {
		out.Close()
		return err
	}
	if err := out.Close(); err != nil {
		return err
	}
	if st, err := os.Stat(src); err == nil {
		os.Chtimes(dst, st.ModTime(), st.ModTime())
	}
	return nil
}

type RunOptions struct {
	Limit         *int
	DryRun        bool
	UseZlib       bool
	Workers       int
	FailOnMissing bool
	MaxCandidates int
	ScanWait      float64
	RefreshWait   float64
}

func Run(queuePath string, paths *config.Settings, opts RunOptions) (int, error) {
	config.SetActive(paths)
	lock, err := AcquireLock(paths)
	if err != nil {
		return 0, err
	}
	if lock == nil {
		fmt.Printf("ERROR: another book-acquire run holds %s\n", paths.Lock)
		return 2, nil
	}
	var log *RunLogger
	defer func() {
		if log != nil {
			log.Close()
		}
		ReleaseLock(lock)
	}()
	log, err = NewRunLogger(paths)
	if err != nil {
		return 0, err
	}
	q, err := queue.LoadQueue(queuePath)
	if err != nil {
		return 0, err
	}
	state := queue.NewState(paths.State)
	log.Log(fmt.Sprintf("run start queue=%s items=%d dry_run=%v workers=%d zlib=%v limit=%s",
		queuePath, len(q), opts.DryRun, opts.Workers, opts.UseZlib, limitVal(opts.Limit)))
	if opts.DryRun {
		dryRun(q, state.Data, paths, log, opts.Limit, opts.MaxCandidates)
		log.Log("run end (dry-run)")
		return 0, nil
	}

	pending := []queue.Item{}
	for _, it := range q {
		if !isVerified(state.Get(it)) {
			pending = append(pending, it)
		}
	}
	selected := pending
	if opts.Limit != nil && len(selected) > *opts.Limit {
		selected = selected[:*opts.Limit]
	}
	selectedKeys := map[string]bool{}
	for _, it := range selected {
		selectedKeys[queue.ItemKey(it)] = true
	}
	processedKeys := map[string]bool{}

	// phase 1: fetch (concurrent)
	toFetch := []queue.Item{}
	for _, it := range selected {
		st := state.Get(it)
		if needsFetch(it, st) {
			toFetch = append(toFetch, it)
		} else {
			log.Log(fmt.Sprintf("resume/skip fetch %s stage=%s", queue.ItemDisplay(it), stateStr(st, "stage")))
		}
	}
	if len(toFetch) > 0 {
		workers := opts.Workers
		if workers < 1 {
			workers = 1
		}
		log.Log(fmt.Sprintf("fetch phase: %d item(s), workers=%d", len(toFetch), opts.Workers))
		var zlibSrc *zlibphone.ZlibPhoneSource
		if opts.UseZlib {
			zlibSrc = zlibphone.New(paths.Work)
		}
		var zlibLock sync.Mutex
		type fetchResult struct {
			it  queue.Item
			res map[string]any
		}
		jobs := make(chan queue.Item, len(toFetch))
		for _, it := range toFetch {
			jobs <- it
		}
		close(jobs)
		results := make(chan fetchResult, len(toFetch))
		var wg sync.WaitGroup
		for w := 0; w < workers; w++ {
			wg.Add(1)
			go func() {
				defer wg.Done()
				for it := range jobs {
					var res map[string]any
					func() {
						defer func() {
							if rec := recover(); rec != nil {
								res = map[string]any{
									"status": "failed",
									"reason": fmt.Sprintf("worker error: %s", truncateRunes(fmt.Sprintf("%v", rec), 180)),
								}
							}
						}()
						res = fetchWorker(it, paths, log, opts.MaxCandidates, opts.UseZlib, zlibSrc, &zlibLock)
					}()
					results <- fetchResult{it: it, res: res}
				}
			}()
		}
		go func() { wg.Wait(); close(results) }()
		for fr := range results {
			it, res := fr.it, fr.res
			if stateStr(res, "status") == "downloaded" {
				if _, ok := res["stage"]; !ok {
					res["stage"] = "downloaded"
				}
			}
			state.Set(it, res)
			if stateStr(res, "status") == "downloaded" {
				log.Log(fmt.Sprintf("FETCH OK %s -> %s (%s, %s B, source=%s)",
					queue.ItemDisplay(it), stateStr(res, "file"), stateStr(res, "ext"),
					pyVal(res["size"]), stateStr(res, "source")))
			} else {
				status := stateStr(res, "status")
				if status == "" {
					status = "failed"
				}
				log.Log(fmt.Sprintf("FETCH %s %s reason=%s",
					strings.ToUpper(status), queue.ItemDisplay(it), stateStr(res, "reason")))
			}
		}
	}

	// phase 2: ingest / local save (sequential)
	var baselineME any
	for _, it := range selected {
		processedKeys[queue.ItemKey(it)] = true
		st := state.Get(it)
		if stateStr(st, "status") == "downloaded" && stateStr(st, "stage") == "downloaded" &&
			stateStr(st, "ext") == "epub" && fileExists(stateStr(st, "file")) &&
			!truthyField(st, "metadata_enrichment") {
			file := stateStr(st, "file")
			var smMap map[string]any
			if m, ok := st["source_meta"].(map[string]any); ok {
				smMap = m
			}
			info := enrich.EnrichEpub(file, it, enrich.EnrichOptions{
				SourceMeta: enrich.SourceMetaFromMap(smMap),
				Log:        log.Log,
			})
			fresh := verify.ReadEpubMeta(file)
			fields := map[string]any{"metadata_enrichment": info}
			if fresh != nil {
				fields["epub_title"] = fresh.Title
				fields["epub_author"] = fresh.Creator
				fields["epub_language"] = fresh.Language
			} else {
				fields["epub_title"] = st["epub_title"]
				fields["epub_author"] = st["epub_author"]
				fields["epub_language"] = st["epub_language"]
			}
			st = state.Update(it, fields)
		}
		if paths.Backend == "local" {
			if stateStr(st, "status") == "downloaded" && stateStr(st, "stage") == "downloaded" {
				local := stateStr(st, "file")
				if local == "" || !fileExists(local) {
					state.Update(it, map[string]any{
						"status": "failed", "failed_stage": "ingest",
						"reason": fmt.Sprintf("local downloaded file missing: %s", pyRepr(local)),
					})
					continue
				}
				res, err := localSave(it, local, paths)
				if err != nil {
					msg := truncateRunes(err.Error(), 300)
					state.Update(it, map[string]any{"status": "failed", "failed_stage": "ingest", "reason": msg})
					log.Log(fmt.Sprintf("local save FAILED %s: %s", queue.ItemDisplay(it), msg))
				} else {
					fields := map[string]any{"status": "downloaded"}
					for k, v := range res {
						fields[k] = v
					}
					state.Update(it, fields)
					log.Log(fmt.Sprintf("local save ok %s -> %s", queue.ItemDisplay(it), seriesmap.GetStr(res, "local_path")))
				}
			} else if stateStr(st, "status") == "failed" && stateStr(st, "failed_stage") == "ingest" &&
				fileExists(stateStr(st, "file")) {
				res, err := localSave(it, stateStr(st, "file"), paths)
				if err != nil {
					state.Update(it, map[string]any{
						"status": "failed", "failed_stage": "ingest",
						"reason": truncateRunes(err.Error(), 300),
					})
				} else {
					fields := map[string]any{
						"status": "downloaded", "failed_stage": nil, "reason": "",
					}
					for k, v := range res {
						fields[k] = v
					}
					state.Update(it, fields)
				}
			}
			continue
		}
		if stateStr(st, "status") == "downloaded" && stateStr(st, "stage") == "downloaded" {
			local := stateStr(st, "file")
			if local == "" || !fileExists(local) {
				state.Update(it, map[string]any{
					"status": "failed", "failed_stage": "ingest",
					"reason": fmt.Sprintf("local downloaded file missing: %s", pyRepr(local)),
				})
				continue
			}
			log.Log(fmt.Sprintf("ingest start %s file=%s", queue.ItemDisplay(it), local))
			res, err := ingest.IngestItem(it, local, st, log.Log)
			if err != nil {
				msg := truncateRunes(err.Error(), 300)
				state.Update(it, map[string]any{"status": "failed", "failed_stage": "ingest", "reason": msg})
				log.Log(fmt.Sprintf("ingest FAILED %s: %s", queue.ItemDisplay(it), msg))
			} else {
				delete(res, "stage")
				fields := map[string]any{"status": "downloaded", "stage": "ingested"}
				for k, v := range res {
					fields[k] = v
				}
				state.Update(it, fields)
				log.Log(fmt.Sprintf("ingest ok %s -> %s", queue.ItemDisplay(it), seriesmap.GetStr(res, "library_path")))
			}
		} else if stateStr(st, "status") == "failed" && stateStr(st, "failed_stage") == "ingest" &&
			fileExists(stateStr(st, "file")) {
			log.Log(fmt.Sprintf("ingest resume %s file=%s", queue.ItemDisplay(it), stateStr(st, "file")))
			res, err := ingest.IngestItem(it, stateStr(st, "file"), st, log.Log)
			if err != nil {
				msg := truncateRunes(err.Error(), 300)
				state.Update(it, map[string]any{"status": "failed", "failed_stage": "ingest", "reason": msg})
				log.Log(fmt.Sprintf("ingest resume FAILED %s: %s", queue.ItemDisplay(it), msg))
			} else {
				delete(res, "stage")
				fields := map[string]any{
					"status": "downloaded", "stage": "ingested",
					"failed_stage": nil, "reason": "",
				}
				for k, v := range res {
					fields[k] = v
				}
				state.Update(it, fields)
			}
		}
	}

	// phase 3: Kavita scan/refresh + DB verification
	toVerify := []queue.Item{}
	if paths.Backend != "local" {
		for _, it := range selected {
			st := state.Get(it)
			if stateStr(st, "status") == "downloaded" && stateStr(st, "stage") == "ingested" {
				toVerify = append(toVerify, it)
			} else if stateStr(st, "status") == "failed" && stateStr(st, "failed_stage") == "verify" {
				toVerify = append(toVerify, it)
			}
		}
	}
	if len(toVerify) > 0 {
		if db, err := kavita.DBStatus(nil, nil); err == nil {
			if v, ok := db["mediaerrors"]; ok {
				baselineME = v
			} else {
				baselineME = 0
			}
		} else {
			baselineME = nil
			log.Log(fmt.Sprintf("baseline db_status error: %s", truncateRunes(err.Error(), 150)))
		}
		if _, err := kavita.ScanAndRefresh(opts.ScanWait, opts.RefreshWait, log.Log); err != nil {
			msg := fmt.Sprintf("Kavita scan/refresh failed: %s", truncateRunes(err.Error(), 200))
			log.Log(msg)
			for _, it := range toVerify {
				state.Update(it, map[string]any{"status": "failed", "failed_stage": "verify", "reason": msg})
			}
			toVerify = nil
		}
		for _, it := range toVerify {
			series := queue.Str(it, "series")
			if series == "" {
				series = queue.Str(it, "title")
			}
			num := queue.Str(it, "num")
			if _, ok := it["num"]; !ok {
				num = "None"
			}
			var last map[string]any
			ok := false
			for attempt := 0; attempt < 6; attempt++ {
				db, err := kavita.DBStatus(&series, &num)
				if err != nil {
					last = map[string]any{"error": truncateRunes(err.Error(), 200)}
					time.Sleep(3 * time.Second)
					continue
				}
				last = db
				match := asMap(db["match"])
				me := numFloat(db["mediaerrors"])
				base := numFloat(baselineME)
				if match != nil {
					if vol := asMap(match["volume"]); vol != nil && numFloat(vol["pages"]) > 0 && me <= base {
						ok = true
						break
					}
				}
				if attempt < 5 {
					time.Sleep(3 * time.Second)
				}
			}
			st := state.Get(it)
			if ok {
				match := asMap(last["match"])
				vol := asMap(match["volume"])
				sr := asMap(match["series"])
				files := asStringList(vol["files"])
				libraryPath := st["library_path"]
				if len(files) > 0 {
					libraryPath = files[0]
				}
				volName := stateStr(vol, "name")
				var volumeNumber any = vol["number"]
				if isNumericDot(volName) {
					volumeNumber = volName
				}
				cover := asMap(vol["cover"])
				coverOK := cover != nil && truthy(cover["ok"])
				var coverVal any
				if cover != nil {
					coverVal = cover
				}
				state.Update(it, map[string]any{
					"status":               "downloaded",
					"stage":                "verified",
					"failed_stage":         nil,
					"reason":               "",
					"kavita_series_id":     sr["id"],
					"kavita_series_name":   sr["name"],
					"kavita_volume_id":     vol["id"],
					"kavita_volume_name":   vol["name"],
					"kavita_volume_number": volumeNumber,
					"pages":                vol["pages"],
					"library_path":         libraryPath,
					"mediaerrors":          last["mediaerrors"],
					"kavita_cover_ok":      coverOK,
					"kavita_cover":         coverVal,
					"verified_at":          time.Now().Format("2006-01-02 15:04:05"),
				})
				log.Log(fmt.Sprintf("verify OK %s series_id=%v volume=%v pages=%v cover_ok=%v mediaerrors=%v",
					queue.ItemDisplay(it), sr["id"], vol["name"], vol["pages"],
					coverOK, last["mediaerrors"]))
			} else {
				var match map[string]any
				var me any
				if last != nil {
					match = asMap(last["match"])
					me = last["mediaerrors"]
				}
				var reason string
				if last != nil && stateStr(last, "error") != "" {
					reason = fmt.Sprintf("DB verification error: %s", stateStr(last, "error"))
				} else if me != nil && numFloat(me) != 0 {
					reason = fmt.Sprintf("MediaError count is %s after ingest", pyVal(me))
				} else if match == nil {
					reason = fmt.Sprintf("not found in Kavita DB as series %s #%s", pyRepr(series), pyVal(it["num"]))
				} else if vol := asMap(match["volume"]); vol != nil && numFloat(vol["pages"]) <= 0 {
					reason = fmt.Sprintf("volume found but page count is 0 (pages=%s)", pyVal(vol["pages"]))
				} else {
					reason = "DB verification failed"
				}
				state.Update(it, map[string]any{
					"status": "failed", "failed_stage": "verify", "reason": reason,
				})
				log.Log(fmt.Sprintf("verify FAILED %s: %s", queue.ItemDisplay(it), reason))
			}
		}
	}

	// final per-item report lines
	rows := report.BuildRows(q, state.Data)
	for _, r := range rows {
		key := r.Key
		if r.Verified {
			if processedKeys[key] {
				st := state.Data[key]
				if stateStr(st, "backend") == "local" {
					fmt.Printf("[OK] %s #%s — %s | saved locally: %s\n",
						r.Series, r.Num, r.Title, pyVal(st["local_path"]))
				} else {
					fmt.Printf("[OK] %s #%s — %s | verified in Kavita: series_id=%s vol=%s pages=%s cover_ok=%s mediaerrors=%s\n",
						r.Series, r.Num, r.Title, pyVal(st["kavita_series_id"]), pyVal(st["kavita_volume_number"]),
						pyVal(r.Pages), pyVal(st["kavita_cover_ok"]), pyVal(r.MediaErrors))
				}
			} else {
				fmt.Printf("[SKIP] %s #%s — %s | already downloaded/verified (state=downloaded)\n",
					r.Series, r.Num, r.Title)
			}
		} else if r.Status == "nopick" {
			fmt.Printf("[MISSING] %s #%s — %s | nopick: %s\n", r.Series, r.Num, r.Title, r.Reason)
		} else if r.Status == "failed" {
			fmt.Printf("[FAILED] %s #%s — %s | %s\n", r.Series, r.Num, r.Title, r.Reason)
		} else if r.Status == "pending" {
			fmt.Printf("[PENDING] %s #%s — %s | not processed this run\n", r.Series, r.Num, r.Title)
		} else {
			fmt.Printf("[%s] %s #%s — %s | %s\n", strings.ToUpper(r.Status), r.Series, r.Num, r.Title, r.Reason)
		}
	}
	s := report.SummaryOf(rows)
	log.Log(fmt.Sprintf("run end summary=%s log=%s", summaryRepr(s), log.Path))
	fmt.Printf("SUMMARY total=%d verified=%d missing/failed=%d by_status=%s log=%s\n",
		s.Total, s.Verified, s.MissingOrFailed, mapRepr(s.ByStatus), log.Path)
	if opts.FailOnMissing && s.MissingOrFailed > 0 {
		return 1, nil
	}
	return 0, nil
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
	case int:
		return t != 0
	case map[string]any:
		return len(t) > 0
	case []any:
		return len(t) > 0
	case []string:
		return len(t) > 0
	}
	return true
}

func truthyField(m map[string]any, key string) bool {
	v, ok := m[key]
	if !ok {
		return false
	}
	return truthy(v)
}

func numFloat(v any) float64 {
	switch t := v.(type) {
	case float64:
		return t
	case int:
		return float64(t)
	case int64:
		return float64(t)
	case string:
		f, _ := strconv.ParseFloat(t, 64)
		return f
	case nil:
		return 0
	}
	return 0
}

func asMap(v any) map[string]any {
	if m, ok := v.(map[string]any); ok {
		return m
	}
	return nil
}

func asStringList(v any) []string {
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

func asMapList(v any) []map[string]any {
	out := []map[string]any{}
	if list, ok := v.([]any); ok {
		for _, e := range list {
			if m, ok := e.(map[string]any); ok {
				out = append(out, m)
			}
		}
	}
	return out
}

func isNumericDot(s string) bool {
	if s == "" {
		return false
	}
	dot := false
	for _, r := range s {
		if r == '.' && !dot {
			dot = true
			continue
		}
		if r < '0' || r > '9' {
			return false
		}
	}
	return true
}

func numLabel(s string) string {
	// str(int(float(s))) if s.replace('.','',1).isdigit()
	if isNumericDot(s) {
		f, err := strconv.ParseFloat(s, 64)
		if err == nil {
			return strconv.FormatInt(int64(f), 10)
		}
	}
	return s
}

func mapRepr(m map[string]int) string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	parts := []string{}
	for _, k := range keys {
		parts = append(parts, fmt.Sprintf("'%s': %d", k, m[k]))
	}
	return "{" + strings.Join(parts, ", ") + "}"
}

func summaryRepr(s report.Summary) string {
	return fmt.Sprintf("{'total': %d, 'verified': %d, 'missing_or_failed': %d, 'by_status': %s}",
		s.Total, s.Verified, s.MissingOrFailed, mapRepr(s.ByStatus))
}

func setSortedUnique(vals []string) []string {
	seen := map[string]bool{}
	out := []string{}
	for _, v := range vals {
		if !seen[v] {
			seen[v] = true
			out = append(out, v)
		}
	}
	sort.Slice(out, func(i, j int) bool {
		if len(out[i]) != len(out[j]) {
			return len(out[i]) < len(out[j])
		}
		return out[i] < out[j]
	})
	return out
}

func setSortedLex(vals []string) []string {
	seen := map[string]bool{}
	out := []string{}
	for _, v := range vals {
		if !seen[v] {
			seen[v] = true
			out = append(out, v)
		}
	}
	sort.Strings(out)
	return out
}

func VerifySeriesCommand(series, queuePath string, paths *config.Settings, expectCount *int, format string) (int, error) {
	config.SetActive(paths)
	q, err := queue.LoadQueue(queuePath)
	if err != nil {
		return 0, err
	}
	expectedItems := []queue.Item{}
	for _, it := range q {
		if queue.Str(it, "series") == series {
			expectedItems = append(expectedItems, it)
		}
	}
	expectedNums := []string{}
	for _, it := range expectedItems {
		v, ok := it["num"]
		if !ok || v == nil {
			continue
		}
		numStr := queue.Str(it, "num")
		if numStr == "" {
			continue
		}
		expectedNums = append(expectedNums, numLabel(numStr))
	}
	expectedNums = setSortedUnique(expectedNums)

	if paths.Backend == "local" {
		found := []map[string]any{}
		missingLocal := []map[string]any{}
		stAll := queue.LoadState(paths.State)
		for _, it := range expectedItems {
			st := stAll[queue.ItemKey(it)]
			ext := stateStr(st, "ext")
			if ext == "" {
				ext = "epub"
			}
			e := seriesmap.BuildEntry(it)
			p := filepath.Join(paths.LibraryDir, seriesmap.GetStr(e, "dst"), seriesmap.GetStr(e, "filename")+"."+ext)
			if info, err := os.Stat(p); err == nil && !info.IsDir() && info.Size() > 5000 {
				found = append(found, map[string]any{
					"series": series, "num": it["num"], "title": it["title"],
					"pages": nil, "files": []string{p},
				})
			} else {
				missingLocal = append(missingLocal, map[string]any{
					"num": it["num"], "title": it["title"], "path": p,
				})
			}
		}
		ok := len(found) > 0 && len(missingLocal) == 0
		dbNumsRaw := []string{}
		for _, x := range found {
			dbNumsRaw = append(dbNumsRaw, pyVal(x["num"]))
		}
		missNumsRaw := []string{}
		for _, x := range missingLocal {
			missNumsRaw = append(missNumsRaw, pyVal(x["num"]))
		}
		payload := map[string]any{
			"series":         series,
			"backend":        "local",
			"ok":             ok,
			"expected_count": len(expectedItems),
			"db_count":       len(found),
			"expected_nums":  expectedNums,
			"db_nums":        setSortedLex(dbNumsRaw),
			"missing_nums":   setSortedLex(missNumsRaw),
			"volumes":        found,
			"missing":        missingLocal,
			"mediaerrors":    nil,
		}
		if format == "both" || format == "table" {
			fmt.Printf("Series: %s (local backend)\n", series)
			fmt.Printf("Expected: %d  Saved: %d  Missing: %d\n", len(expectedItems), len(found), len(missingLocal))
			for _, v := range found {
				files := asStringList(v["files"])
				first := ""
				if len(files) > 0 {
					first = files[0]
				}
				fmt.Printf("  vol %s: %s -> %s\n", pyVal(v["num"]), pyVal(v["title"]), first)
			}
		}
		if format == "both" || format == "json" {
			fmt.Println(config.PrettyJSON(payload, 2))
		}
		if ok {
			return 0, nil
		}
		return 1, nil
	}

	db, err := kavita.DBStatus(&series, nil)
	if err != nil {
		return 0, err
	}
	srs := asMapList(db["series"])
	volumes := []map[string]any{}
	for _, sr := range srs {
		volumes = append(volumes, asMapList(sr["volumes"])...)
	}
	dbNums := []string{}
	labels := []string{}
	for _, v := range volumes {
		vname := strings.TrimSpace(stateStr(v, "name"))
		var n string
		if isNumericDot(vname) {
			n = numLabel(vname)
		} else {
			f, err := strconv.ParseFloat(pyVal(v["number"]), 64)
			if err == nil {
				n = strconv.FormatInt(int64(f), 10)
			} else {
				n = vname
			}
		}
		dbNums = append(dbNums, n)
		labels = append(labels, n)
	}
	dbNumsSorted := setSortedUnique(dbNums)
	missing := []string{}
	for _, n := range expectedNums {
		foundFlag := false
		for _, dn := range dbNumsSorted {
			if dn == n {
				foundFlag = true
				break
			}
		}
		if !foundFlag {
			missing = append(missing, n)
		}
	}
	extra := []string{}
	if len(expectedNums) > 0 {
		for _, n := range dbNumsSorted {
			inExp := false
			for _, e := range expectedNums {
				if e == n {
					inExp = true
					break
				}
			}
			if !inExp {
				extra = append(extra, n)
			}
		}
	}
	var expCount any
	if expectCount != nil {
		expCount = *expectCount
	} else if len(expectedNums) > 0 {
		expCount = len(expectedNums)
	} else {
		expCount = nil
	}
	pagesOK := len(volumes) > 0
	for _, v := range volumes {
		if numFloat(v["pages"]) <= 0 {
			pagesOK = false
			break
		}
	}
	ok := len(volumes) > 0 && pagesOK && (expCount == nil || len(volumes) == anyInt(expCount)) && len(missing) == 0
	seriesRows := []map[string]any{}
	for _, sr := range srs {
		seriesRows = append(seriesRows, map[string]any{
			"id": sr["id"], "name": sr["name"], "folder": sr["folder"],
		})
	}
	volsOut := []map[string]any{}
	for i, v := range volumes {
		volsOut = append(volsOut, map[string]any{
			"id": v["id"], "number": labels[i], "name": v["name"],
			"db_number": v["number"], "pages": v["pages"], "files": v["files"],
		})
	}
	payload := map[string]any{
		"series":         series,
		"ok":             ok,
		"expected_count": expCount,
		"db_count":       len(volumes),
		"expected_nums":  expectedNums,
		"db_nums":        dbNumsSorted,
		"missing_nums":   missing,
		"extra_nums":     extra,
		"mediaerrors": func() any {
			if v, ok := db["mediaerrors"]; ok {
				return v
			}
			return 0
		}(),
		"series_rows": seriesRows,
		"volumes":     volsOut,
	}
	if format == "both" || format == "table" {
		fmt.Printf("Series: %s\n", series)
		expStr := "(no queue expectation)"
		if expCount != nil {
			expStr = pyVal(expCount)
		}
		me := 0
		if v, ok := db["mediaerrors"]; ok {
			me = int(numFloat(v))
		}
		fmt.Printf("Expected count: %s  DB count: %d  MediaErrors: %d  OK: %v\n", expStr, len(volumes), me, ok)
		if len(expectedNums) > 0 {
			fmt.Printf("Expected volumes: %s\n", strings.Join(expectedNums, ", "))
		}
		if len(dbNumsSorted) > 0 {
			fmt.Printf("DB volumes: %s\n", strings.Join(dbNumsSorted, ", "))
		} else {
			fmt.Printf("DB volumes: (none)\n")
		}
		if len(missing) > 0 {
			fmt.Printf("Missing volumes: %s\n", strings.Join(missing, ", "))
		}
		for i, v := range volumes {
			fmt.Printf("  vol %s: pages=%s files=%s\n", labels[i], pyVal(v["pages"]),
				strings.Join(asStringList(v["files"]), "; "))
		}
	}
	if format == "both" || format == "json" {
		fmt.Println(config.PrettyJSON(payload, 2))
	}
	if ok {
		return 0, nil
	}
	return 1, nil
}

func anyInt(v any) int {
	switch t := v.(type) {
	case int:
		return t
	case float64:
		return int(t)
	}
	return 0
}

var _ = errors.New
var _ = math.Max
