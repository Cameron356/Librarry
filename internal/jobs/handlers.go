package jobs

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/Cameron356/librarry/internal/config"
	"github.com/Cameron356/librarry/internal/enrich"
	"github.com/Cameron356/librarry/internal/health"
	"github.com/Cameron356/librarry/internal/queue"
	"github.com/Cameron356/librarry/internal/seriesmap"
	"github.com/Cameron356/librarry/internal/sources/libgen"
	"github.com/Cameron356/librarry/internal/store"
	"github.com/Cameron356/librarry/internal/verify"
)

func parseArgs(j *store.Job) map[string]any {
	out := map[string]any{}
	if j == nil || strings.TrimSpace(j.Args) == "" {
		return out
	}
	if err := json.Unmarshal([]byte(j.Args), &out); err != nil {
		return map[string]any{}
	}
	return out
}

func settingRawBool(ctx context.Context, d *store.DB, key string, def bool) bool {
	raw, err := d.GetSetting(ctx, key)
	if err != nil {
		return def
	}
	var b bool
	if json.Unmarshal([]byte(raw), &b) == nil {
		return b
	}
	var s string
	if json.Unmarshal([]byte(raw), &s) == nil {
		return s == "true" || s == "1"
	}
	return def
}

func settingRawInt(ctx context.Context, d *store.DB, key string, def int) int {
	raw, err := d.GetSetting(ctx, key)
	if err != nil {
		return def
	}
	var n float64
	if json.Unmarshal([]byte(raw), &n) == nil {
		return int(n)
	}
	return def
}

// libgenBase resolves the search base URL: enabled libgen indexer extra.base_url
// first, else config libgen.base_url.
func libgenBase(ctx context.Context, d *store.DB, cfg *storeBaseCfg) (base string, source string) {
	base = cfg.libgenBase
	source = "libgen"
	if idx, err := d.IndexerByName(ctx, "libgen"); err == nil && idx != nil && idx.Enabled {
		var extra map[string]any
		if json.Unmarshal([]byte(idx.Extra), &extra) == nil {
			if v, ok := extra["base_url"].(string); ok && v != "" {
				base = v
			}
		}
		source = idx.Name
	}
	return base, source
}

// storeBaseCfg is a small wrapper so handlers do not depend on the full config type
// in helper signatures.
type storeBaseCfg struct {
	libgenBase string
}

func cfgBase(d *Deps) *storeBaseCfg {
	b := "https://libgen.gl"
	if d.Cfg != nil && d.Cfg.LibgenBase != "" {
		b = d.Cfg.LibgenBase
	}
	return &storeBaseCfg{libgenBase: b}
}

// activateConfig makes the job's effective settings the active global config,
// matching what the CLI does before running the fetch/ingest pipeline
// (internal/ingest, remote, seriesmap and kavita read config.GetSettings()).
func activateConfig(d *Deps) *config.Settings {
	cfg := d.Cfg
	if cfg == nil {
		cfg = config.GetSettings()
	}
	return config.SetActive(cfg)
}

func sshBackend(cfg *config.Settings) bool {
	if cfg == nil {
		return false
	}
	b := strings.ToLower(strings.TrimSpace(cfg.Backend))
	return b != "" && b != "local"
}

// ---- RefreshSeries ----

func handleRefreshSeries(ctx context.Context, j *store.Job, d *Deps, l *Logger) (any, error) {
	now := store.Now()
	var series []store.Series
	if j.SeriesID != nil {
		s, err := d.DB.GetSeries(ctx, *j.SeriesID)
		if err != nil {
			return nil, fmt.Errorf("series %d: %w", *j.SeriesID, err)
		}
		series = append(series, *s)
	} else {
		list, _, err := d.DB.ListSeries(ctx, store.SeriesFilter{Limit: 100000})
		if err != nil {
			return nil, err
		}
		series = list
	}
	refreshed := 0
	for i := range series {
		s := series[i]
		t := now
		s.LastRefreshedAt = &t
		if err := d.DB.UpdateSeries(ctx, &s); err != nil {
			return nil, err
		}
		refreshed++
	}
	l.Logf("refreshed %d series (provider none)", refreshed)
	return map[string]any{
		"series_refreshed": refreshed,
		"books_added":      0,
		"provider":         "none",
	}, nil
}

// ---- SearchMissing / SearchSeries / RSSSync ----

type scanStats struct {
	SeriesScanned int
	Candidates    int
	Queued        int
	Imported      int
	Errors        int
	NewVolumes    int
}

type scanOptions struct {
	Grab         bool
	Limit        int
	NewOnly      bool
	MaxPerSeries int
	Query        string
}

func resolveSeriesScope(ctx context.Context, d *Deps, j *store.Job) ([]store.Series, error) {
	if j.BookID != nil {
		b, err := d.DB.GetBook(ctx, *j.BookID)
		if err != nil {
			return nil, fmt.Errorf("book %d: %w", *j.BookID, err)
		}
		if b.SeriesID != nil {
			s, err := d.DB.GetSeries(ctx, *b.SeriesID)
			if err != nil {
				return nil, err
			}
			return []store.Series{*s}, nil
		}
		// Standalone book: synthesise a series-like scope.
		match := []string{}
		for _, t := range store.Tokens(b.Title) {
			match = append(match, t)
		}
		sort.Strings(match)
		return []store.Series{{
			ID:     0,
			Name:   b.Series,
			Author: b.Author,
			Match:  match,
		}}, nil
	}
	if j.SeriesID != nil {
		s, err := d.DB.GetSeries(ctx, *j.SeriesID)
		if err != nil {
			return nil, fmt.Errorf("series %d: %w", *j.SeriesID, err)
		}
		return []store.Series{*s}, nil
	}
	mon := true
	list, _, err := d.DB.ListSeries(ctx, store.SeriesFilter{Monitored: &mon, Limit: 100000})
	if err != nil {
		return nil, err
	}
	return list, nil
}

func ownedSetsForSeries(ctx context.Context, d *store.DB, s *store.Series) ([]map[string]bool, error) {
	owned := []map[string]bool{}
	// Queue titles for this series.
	items, _, err := d.ListQueue(ctx, store.QueueFilter{SeriesID: &s.ID, Limit: 100000})
	if err != nil {
		return nil, err
	}
	for _, q := range items {
		if q.Status == "cancelled" {
			continue
		}
		owned = append(owned, ownedTokens(q.Title))
	}
	// Verified files' book titles.
	books, _, err := d.ListBooks(ctx, store.BookFilter{SeriesID: &s.ID, HasFile: boolPtr(true), Limit: 100000})
	if err != nil {
		return nil, err
	}
	for _, b := range books {
		owned = append(owned, ownedTokens(b.Title))
	}
	return owned, nil
}

func boolPtr(b bool) *bool { return &b }

func ownedTokens(title string) map[string]bool { return queue.Tokens(title) }

func scanAndQueue(ctx context.Context, j *store.Job, d *Deps, l *Logger, series []store.Series, opts scanOptions) (*scanStats, error) {
	stats := &scanStats{}
	base, source := libgenBase(ctx, d.DB, cfgBase(d))
	workdirRoot := ""
	if d.Cfg != nil {
		workdirRoot = filepath.Join(d.Cfg.Work, "jobs")
	}
	op := libgen.Opener()
	for si := range series {
		if ctx.Err() != nil {
			return stats, ctx.Err()
		}
		if opts.Limit > 0 && stats.Queued >= opts.Limit {
			break
		}
		s := series[si]
		stats.SeriesScanned++
		entry := map[string]any{
			"series": s.Name,
			"author": s.Author,
			"match":  s.Match,
			"query":  s.Query,
		}
		if opts.Query != "" {
			entry["query"] = opts.Query
		}
		if s.LastNum != nil {
			entry["last_num"] = *s.LastNum
		}
		owned, err := ownedSetsForSeries(ctx, d.DB, &s)
		if err != nil {
			return stats, err
		}
		rows := watchSearchRows(op, entry, base)
		cands := watchFilterCandidates(rows, entry, owned)
		stats.Candidates += len(cands)
		distinct := watchDistinctVolumes(cands)
		if opts.NewOnly {
			// New-volume-only: candidate title must pass match_tokens (when set).
			filtered := distinct[:0]
			for _, c := range distinct {
				title := watchCleanTitle(getStr(c, "title"))
				if len(s.Match) > 0 && !watchIntersects(title, s.Match) {
					continue
				}
				filtered = append(filtered, c)
			}
			distinct = filtered
		}
		maxPer := opts.MaxPerSeries
		if maxPer <= 0 {
			maxPer = 3
		}
		if len(distinct) > maxPer {
			distinct = distinct[:maxPer]
		}
		nextNum := nextVolumeNumber(ctx, d.DB, &s)
		for ci, cand := range distinct {
			if opts.Limit > 0 && stats.Queued >= opts.Limit {
				break
			}
			rawTitle := getStr(cand, "title")
			title := watchCleanTitle(rawTitle)
			if title == "" {
				continue
			}
			md5 := getStr(cand, "md5")
			var book *store.Book
			titleNorm := store.TitleNorm(title)
			if s.ID > 0 {
				if b, berr := d.DB.BookBySeriesTitle(ctx, &s.ID, titleNorm); berr == nil {
					book = b
				}
			}
			// Skip if an active queue row already exists for this item key.
			itemKey := s.Name + "|" + title
			if existing, qerr := d.DB.QueueByItemKey(ctx, itemKey); qerr == nil {
				switch existing.Status {
				case "completed", "pending", "queued", "searching", "downloading", "importing":
					continue
				}
			}
			num := ""
			if book != nil {
				num = book.SeriesIndexRaw
			} else {
				num = strconv.Itoa(nextNum + ci)
			}
			if book == nil {
				nb := &store.Book{
					Title:          title,
					SeriesIndexRaw: num,
					Author:         s.Author,
					Monitored:      true,
					Status:         "wanted",
					Sources:        []string{"job"},
				}
				if s.ID > 0 {
					sid := s.ID
					nb.SeriesID = &sid
					nb.Series = s.Name
				}
				if f, perr := strconv.ParseFloat(num, 64); perr == nil {
					nb.SeriesIndex = &f
				}
				if err := d.DB.CreateBook(ctx, nb); err != nil {
					l.Logf("create book failed: %v", err)
					stats.Errors++
					continue
				}
				book = nb
			}
			item := map[string]any{
				"series": s.Name, "num": num, "title": title,
				"author": s.Author, "query": opts.Query,
			}
			queries := libgen.QueriesFor(item)
			qJSON, _ := json.Marshal(queries)
			pickJSON, _ := json.Marshal(cand)
			candsJSON, _ := json.Marshal(libgen.SummarizeCandidates(distinct, 20))
			qi := &store.QueueItem{
				BookID:       &book.ID,
				Series:       s.Name,
				Num:          num,
				Title:        title,
				Author:       s.Author,
				Query:        opts.Query,
				ItemKey:      itemKey,
				Status:       "pending",
				Source:       source,
				CandidateMD5: md5,
				Pick:         string(pickJSON),
				Queries:      string(qJSON),
				Candidates:   string(candsJSON),
			}
			if s.ID > 0 {
				sid := s.ID
				qi.SeriesID = &sid
			}
			if existing, qerr := d.DB.QueueByItemKey(ctx, itemKey); qerr == nil {
				existing.Status = "pending"
				existing.Reason = ""
				existing.Source = source
				existing.CandidateMD5 = md5
				existing.Pick = qi.Pick
				existing.Queries = qi.Queries
				existing.Candidates = qi.Candidates
				existing.BookID = qi.BookID
				if err := d.DB.UpdateQueueItem(ctx, existing); err != nil {
					stats.Errors++
					continue
				}
				qi = existing
			} else if err := d.DB.CreateQueueItem(ctx, qi); err != nil {
				l.Logf("create queue row failed: %v", err)
				stats.Errors++
				continue
			}
			stats.Queued++
			if opts.NewOnly {
				stats.NewVolumes++
			}
			// history 'search' row summarizing the find
			histData, _ := json.Marshal(map[string]any{
				"origin": "job", "job_id": j.ID, "md5": md5, "title": title,
				"queries": queries, "candidates": len(distinct),
			})
			h := &store.History{
				BookID: &book.ID, Series: s.Name, Title: title, Num: num,
				EventType: "search", Source: source, DownloadID: md5, Data: string(histData),
			}
			if s.ID > 0 {
				sid := s.ID
				h.SeriesID = &sid
			}
			if err := d.DB.CreateHistory(ctx, h); err != nil {
				l.Logf("create history failed: %v", err)
			}
			if opts.Grab {
				wd := filepath.Join(workdirRoot, fmt.Sprintf("job%d", j.ID))
				ok, gerr := grabQueueItem(ctx, j, d, l, qi, item, wd, workdirRoot != "")
				if gerr != nil {
					l.Logf("grab %s failed: %v", title, gerr)
					stats.Errors++
				}
				if ok {
					stats.Imported++
					if opts.NewOnly && s.ID > 0 {
						n := int64(nextNum + ci)
						s.LastNum = &n
						if uerr := d.DB.UpdateSeries(ctx, &s); uerr != nil {
							l.Logf("bump last_num failed: %v", uerr)
						}
					}
				}
			}
		}
		l.Logf("scanned series %q: candidates=%d", s.Name, len(cands))
	}
	return stats, nil
}

func nextVolumeNumber(ctx context.Context, d *store.DB, s *store.Series) int {
	base := 0
	if s.LastNum != nil {
		base = int(*s.LastNum)
	}
	if s.ID > 0 {
		books, _, err := d.ListBooks(ctx, store.BookFilter{SeriesID: &s.ID, Limit: 100000})
		if err == nil {
			for _, b := range books {
				if b.SeriesIndex != nil && int(*b.SeriesIndex) > base {
					base = int(*b.SeriesIndex)
				}
			}
		}
	}
	return base + 1
}

// enrichDownloadedEpub runs metadata/cover enrichment on a downloaded epub,
// mirroring the CLI run/fetch pipeline. Enrichment never blocks the import.
func enrichDownloadedEpub(res map[string]any, item map[string]any, l *Logger) {
	if getStr(res, "status") != "downloaded" || strings.ToLower(getStr(res, "ext")) != "epub" {
		return
	}
	file := getStr(res, "file")
	if file == "" {
		return
	}
	func() {
		defer func() {
			if rec := recover(); rec != nil {
				res["metadata_enrichment"] = map[string]any{
					"performed": false, "error": truncateStr(fmt.Sprintf("%v", rec), 200),
				}
				l.Logf("  enrichment error (continuing): %s", truncateStr(fmt.Sprintf("%v", rec), 150))
			}
		}()
		var smMap map[string]any
		if m, ok := res["source_meta"].(map[string]any); ok {
			smMap = m
		}
		info := enrich.EnrichEpub(file, queue.Item(item), enrich.EnrichOptions{
			SourceMeta: enrich.SourceMetaFromMap(smMap),
			Log:        l.Callback(),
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
			l.Logf("  enrichment %s: cover_embedded=%v lookup=%s error=%s",
				itemDisplay(item), info.CoverEmbedded, lookupSrc, errStr)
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

func itemDisplay(item map[string]any) string {
	series := getStr(item, "series")
	title := getStr(item, "title")
	num := getStr(item, "num")
	if series == "" {
		return title
	}
	return fmt.Sprintf("%s #%s — %s", series, num, title)
}

// grabQueueItem fetches, stores in the library (local or ssh ingest) and
// records history/file rows for a queue row.
func grabQueueItem(ctx context.Context, j *store.Job, d *Deps, l *Logger, qi *store.QueueItem,
	item map[string]any, workdir string, haveWorkdir bool) (bool, error) {
	cfg := activateConfig(d)
	if !haveWorkdir {
		workdir = filepath.Join(os.TempDir(), fmt.Sprintf("librarry-job-%d", j.ID))
	}
	res, err := libgen.FetchItem(item, workdir, l.Callback(), 4, 0)
	if err != nil {
		qi.Status = "failed"
		qi.Reason = fmt.Sprintf("libgen exception: %s", truncateStr(err.Error(), 180))
		_ = d.DB.UpdateQueueItem(ctx, qi)
		return false, err
	}
	if getStr(res, "status") != "downloaded" {
		reason := getStr(res, "reason")
		if reason == "" {
			reason = getStr(res, "status")
		}
		qi.Status = "failed"
		qi.Reason = truncateStr(reason, 300)
		qi.Source = firstNonEmptyStr(getStr(res, "source"), qi.Source)
		_ = d.DB.UpdateQueueItem(ctx, qi)
		recordHistory(ctx, d, j, qi, "download_failed", map[string]any{
			"origin": "job", "job_id": j.ID, "reason": qi.Reason, "md5": qi.CandidateMD5,
		})
		return false, nil
	}
	file := getStr(res, "file")
	ext := strings.ToLower(getStr(res, "ext"))
	if ext == "" {
		ext = "epub"
	}
	md5 := getStr(res, "md5")
	if md5 == "" {
		md5 = qi.CandidateMD5
	}
	// Metadata/cover enrichment, same as the CLI fetch/run pipeline.
	enrichDownloadedEpub(res, item, l)
	qi.File = file
	qi.Ext = ext
	qi.Source = firstNonEmptyStr(getStr(res, "source"), qi.Source)
	if st, serr := os.Stat(file); serr == nil {
		sz := st.Size()
		qi.Size = &sz
	}
	if pages, ok := res["pages"].(float64); ok {
		p := int64(pages)
		qi.Pages = &p
	}
	if pick, ok := res["pick"]; ok && pick != nil {
		if b, merr := json.Marshal(pick); merr == nil {
			qi.Pick = string(b)
		}
	}
	if cands, ok := res["candidates"]; ok && cands != nil {
		if b, merr := json.Marshal(cands); merr == nil {
			qi.Candidates = string(b)
		}
	}
	if queries, ok := res["queries"]; ok && queries != nil {
		if b, merr := json.Marshal(queries); merr == nil {
			qi.Queries = string(b)
		}
	}
	if me, ok := res["metadata_enrichment"]; ok && me != nil {
		if b, merr := json.Marshal(me); merr == nil {
			qi.MetadataEnrichment = string(b)
		}
	}
	qi.DownloadID = md5
	qi.CandidateMD5 = md5

	if sshBackend(cfg) {
		return grabQueueItemRemote(ctx, j, d, l, qi, item, res, file, ext, md5, cfg)
	}

	libraryDir := ""
	if cfg != nil {
		libraryDir = cfg.LibraryDir
	}
	if libraryDir == "" {
		qi.Status = "failed"
		qi.Reason = "library_dir not configured"
		_ = d.DB.UpdateQueueItem(ctx, qi)
		return false, nil
	}
	entry := seriesmap.BuildEntry(item)
	extDot := "." + strings.TrimPrefix(ext, ".")
	dst := filepath.Join(libraryDir, seriesmap.GetStr(entry, "dst"), seriesmap.GetStr(entry, "filename")+extDot)
	if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
		qi.Status = "failed"
		qi.Reason = "mkdir: " + err.Error()
		_ = d.DB.UpdateQueueItem(ctx, qi)
		return false, nil
	}
	if err := copyFileSame(file, dst); err != nil {
		qi.Status = "failed"
		qi.Reason = "copy: " + err.Error()
		_ = d.DB.UpdateQueueItem(ctx, qi)
		return false, nil
	}
	qi.Status = "completed"
	qi.Stage = "verified"
	qi.Verified = true
	qi.Reason = ""
	qi.LocalPath = dst
	qi.LibraryPath = dst
	if err := d.DB.UpdateQueueItem(ctx, qi); err != nil {
		return false, err
	}
	// Grab + import history.
	recordHistory(ctx, d, j, qi, "grabbed", map[string]any{
		"origin": "job", "job_id": j.ID, "md5": md5, "ext": ext, "source": qi.Source,
	})
	// Verified file row.
	if qi.BookID != nil {
		upsertVerifiedFile(ctx, d, *qi.BookID, dst, seriesmap.GetStr(entry, "dst")+"/"+seriesmap.GetStr(entry, "filename")+extDot,
			ext, qi.Size, qi.Pages, md5, "queue")
		if b, berr := d.DB.GetBook(ctx, *qi.BookID); berr == nil {
			b.Status = "imported"
			_ = d.DB.UpdateBook(ctx, b)
		}
		recordHistory(ctx, d, j, qi, "imported", map[string]any{
			"origin": "job", "job_id": j.ID, "path": dst, "md5": md5, "pages": qi.Pages,
		})
	}
	l.Logf("imported %s -> %s", qi.Title, dst)
	return true, nil
}

// grabQueueItemRemote runs the ssh save/ingest pipeline used by CLI run:
// upload to inbox (skip rules) -> watcher -> patch -> series-map -> sweep ->
// library wait -> Kavita scan/refresh -> DB verify, then updates queue, book,
// file and history rows.
func grabQueueItemRemote(ctx context.Context, j *store.Job, d *Deps, l *Logger, qi *store.QueueItem,
	item map[string]any, state map[string]any, file, ext, md5 string, cfg *config.Settings) (bool, error) {
	rp := d.remotePipeline()
	log := l.Callback()
	if err := ctx.Err(); err != nil {
		return false, err
	}
	l.Logf("ingest start %s file=%s (backend=ssh host=%s)", qi.Title, file, cfg.SSHHost)
	ingRes, err := rp.IngestItem(item, file, state, log)
	if err != nil {
		reason := truncateStr(err.Error(), 300)
		qi.Status = "failed"
		qi.Stage = "downloaded"
		qi.FailedStage = "ingest"
		qi.Reason = reason
		_ = d.DB.UpdateQueueItem(ctx, qi)
		recordHistory(ctx, d, j, qi, "import_failed", map[string]any{
			"origin": "job", "job_id": j.ID, "stage": "ingest", "reason": reason,
			"md5": md5, "ext": ext, "source": qi.Source,
		})
		l.Logf("ingest FAILED %s: %s", qi.Title, reason)
		return false, nil
	}
	libraryPath := getStr(ingRes, "library_path")
	qi.Status = "importing"
	qi.Stage = "ingested"
	qi.FailedStage = ""
	qi.Reason = ""
	qi.Verified = false
	qi.LibraryPath = libraryPath
	if sz, ok := anyInt64(ingRes["library_size"]); ok && sz > 0 {
		qi.Size = &sz
	}
	if err := d.DB.UpdateQueueItem(ctx, qi); err != nil {
		return false, err
	}
	l.Logf("ingest ok %s -> %s", qi.Title, libraryPath)

	// Kavita scan/refresh + DB verification (same sequence as CLI run).
	var baseline any
	if db, derr := rp.DBStatus(nil, nil); derr == nil {
		if v, ok := db["mediaerrors"]; ok {
			baseline = v
		} else {
			baseline = float64(0)
		}
	} else {
		l.Logf("baseline db_status error: %s", truncateStr(derr.Error(), 150))
	}
	if _, serr := rp.ScanAndRefresh(remoteScanWait, remoteRefreshWait, log); serr != nil {
		reason := "Kavita scan/refresh failed: " + truncateStr(serr.Error(), 200)
		qi.Status = "failed"
		qi.FailedStage = "verify"
		qi.Reason = reason
		_ = d.DB.UpdateQueueItem(ctx, qi)
		recordHistory(ctx, d, j, qi, "verify_failed", map[string]any{
			"origin": "job", "job_id": j.ID, "stage": "verify", "reason": reason,
			"md5": md5, "path": libraryPath,
		})
		l.Logf("verify FAILED %s: %s", qi.Title, reason)
		return false, nil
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
			sleepCtx(ctx, remoteVerifyPoll)
			if ctx.Err() != nil {
				return false, ctx.Err()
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
		if last != nil && getStr(last, "error") != "" {
			reason = fmt.Sprintf("DB verification error: %s", truncateStr(getStr(last, "error"), 200))
		} else if me != nil && anyFloat(me) != 0 {
			reason = fmt.Sprintf("MediaError count is %v after ingest", me)
		} else if match == nil {
			reason = fmt.Sprintf("not found in Kavita DB as series '%s' #%s", series, num)
		} else if vol := anyMap(match["volume"]); vol != nil && anyFloat(vol["pages"]) <= 0 {
			reason = fmt.Sprintf("volume found but page count is 0 (pages=%v)", vol["pages"])
		} else {
			reason = "DB verification failed"
		}
		qi.Status = "failed"
		qi.FailedStage = "verify"
		qi.Reason = reason
		qi.Verified = false
		_ = d.DB.UpdateQueueItem(ctx, qi)
		recordHistory(ctx, d, j, qi, "verify_failed", map[string]any{
			"origin": "job", "job_id": j.ID, "stage": "verify", "reason": reason,
			"md5": md5, "path": libraryPath,
		})
		l.Logf("verify FAILED %s: %s", qi.Title, reason)
		return false, nil
	}
	match := anyMap(matchRes["match"])
	vol := anyMap(match["volume"])
	sr := anyMap(match["series"])
	if files := anyStringList(vol["files"]); len(files) > 0 {
		libraryPath = files[0]
		qi.LibraryPath = libraryPath
	}
	if pages, okp := anyInt64(vol["pages"]); okp {
		qi.Pages = &pages
	}
	if me, okm := anyInt64(matchRes["mediaerrors"]); okm {
		qi.MediaErrors = &me
	}
	if id, oki := anyInt64(sr["id"]); oki {
		qi.KavitaSeriesID = &id
	}
	if id, oki := anyInt64(vol["id"]); oki {
		qi.KavitaVolumeID = &id
	}
	qi.Status = "completed"
	qi.Stage = "verified"
	qi.FailedStage = ""
	qi.Reason = ""
	qi.Verified = true
	if err := d.DB.UpdateQueueItem(ctx, qi); err != nil {
		return false, err
	}
	l.Logf("verify OK %s series_id=%v volume=%v pages=%v mediaerrors=%v",
		qi.Title, sr["id"], vol["name"], vol["pages"], matchRes["mediaerrors"])
	recordHistory(ctx, d, j, qi, "grabbed", map[string]any{
		"origin": "job", "job_id": j.ID, "md5": md5, "ext": ext, "source": qi.Source,
	})
	if qi.BookID != nil {
		format := strings.TrimPrefix(strings.ToLower(filepath.Ext(libraryPath)), ".")
		if format == "" {
			format = "epub"
		}
		rel := seriesmap.ExpectedLibraryRelpath(item, format)
		upsertVerifiedFile(ctx, d, *qi.BookID, libraryPath, rel, format, qi.Size, qi.Pages, md5, "queue")
		if b, berr := d.DB.GetBook(ctx, *qi.BookID); berr == nil {
			b.Status = "imported"
			_ = d.DB.UpdateBook(ctx, b)
		}
		recordHistory(ctx, d, j, qi, "imported", map[string]any{
			"origin": "job", "job_id": j.ID, "path": libraryPath, "md5": md5,
			"pages": qi.Pages, "mediaerrors": matchRes["mediaerrors"],
			"kavita_series_id": sr["id"], "kavita_volume_id": vol["id"],
		})
	}
	l.Logf("imported %s -> %s", qi.Title, libraryPath)
	return true, nil
}

func recordHistory(ctx context.Context, d *Deps, j *store.Job, qi *store.QueueItem, eventType string, data map[string]any) {
	b, _ := json.Marshal(data)
	h := &store.History{
		BookID: qi.BookID, SeriesID: qi.SeriesID, Series: qi.Series, Title: qi.Title, Num: qi.Num,
		EventType: eventType, Source: qi.Source, DownloadID: qi.CandidateMD5, Data: string(b),
	}
	_ = d.DB.CreateHistory(ctx, h)
}

func upsertVerifiedFile(ctx context.Context, d *Deps, bookID int64, path, relpath, format string,
	size, pages *int64, md5, source string) *store.File {
	existing, err := d.DB.GetFileByPath(ctx, path)
	if err == nil && existing != nil {
		existing.BookID = bookID
		existing.Relpath = relpath
		existing.Format = format
		existing.Size = size
		existing.PageCount = pages
		existing.Source = source
		existing.ExistsFlag = true
		existing.Verified = true
		if md5 != "" {
			existing.Md5 = md5
		}
		_ = d.DB.UpdateFile(ctx, existing)
		return existing
	}
	f := &store.File{
		BookID: bookID, Path: path, Relpath: relpath, Format: format, Size: size, PageCount: pages,
		Md5: md5, Source: source, ExistsFlag: true, Verified: true,
	}
	_ = d.DB.CreateFile(ctx, f)
	return f
}

func handleSearchMissing(ctx context.Context, j *store.Job, d *Deps, l *Logger) (any, error) {
	activateConfig(d)
	args := parseArgs(j)
	grab := settingRawBool(ctx, d.DB, "search.grab_after_search", true)
	if v, ok := args["grab"].(bool); ok {
		grab = v
	}
	limit := 0
	if v, ok := args["limit"].(float64); ok {
		limit = int(v)
	}
	query, _ := args["query"].(string)
	series, err := resolveSeriesScope(ctx, d, j)
	if err != nil {
		return nil, err
	}
	stats, err := scanAndQueue(ctx, j, d, l, series, scanOptions{
		Grab: grab, Limit: limit, Query: query, MaxPerSeries: 3,
	})
	if err != nil {
		return nil, err
	}
	return map[string]any{
		"series_scanned": stats.SeriesScanned,
		"candidates":     stats.Candidates,
		"queued":         stats.Queued,
		"imported":       stats.Imported,
		"errors":         stats.Errors,
	}, nil
}

func handleRSSSync(ctx context.Context, j *store.Job, d *Deps, l *Logger) (any, error) {
	activateConfig(d)
	args := parseArgs(j)
	grab := false
	if v, ok := args["grab"].(bool); ok {
		grab = v
	}
	limit := 0
	if v, ok := args["limit"].(float64); ok {
		limit = int(v)
	}
	query, _ := args["query"].(string)
	series, err := resolveSeriesScope(ctx, d, j)
	if err != nil {
		return nil, err
	}
	stats, err := scanAndQueue(ctx, j, d, l, series, scanOptions{
		Grab: grab, Limit: limit, NewOnly: true, Query: query, MaxPerSeries: 3,
	})
	if err != nil {
		return nil, err
	}
	return map[string]any{
		"series_scanned": stats.SeriesScanned,
		"new_volumes":    stats.NewVolumes,
		"queued":         stats.Queued,
	}, nil
}

// ---- ImportScan ----

func handleImportScan(ctx context.Context, j *store.Job, d *Deps, l *Logger) (any, error) {
	activateConfig(d)
	args := parseArgs(j)
	pathFilter, _ := args["path"].(string)
	rows, err := d.DB.ListQueueForImportScan(ctx)
	if err != nil {
		return nil, err
	}
	scanned, imported, already, missing := 0, 0, 0, 0
	for i := range rows {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		q := rows[i]
		p := firstNonEmptyStr(q.LibraryPath, q.LocalPath, q.File)
		if p == "" {
			missing++
			scanned++
			continue
		}
		if pathFilter != "" && !strings.Contains(p, pathFilter) {
			continue
		}
		scanned++
		exists := fileExistsLocal(p)
		if !exists && d.Cfg != nil && d.Cfg.Backend == "ssh" && d.Cfg.SSHHost != "" {
			if err := exec.CommandContext(ctx, "ssh", "-o", "BatchMode=yes", "-o", "ConnectTimeout=5",
				d.Cfg.SSHHost, "test", "-f", p).Run(); err == nil {
				exists = true
			}
		}
		if !exists {
			missing++
			l.Logf("missing file for queue %d: %s", q.ID, p)
			continue
		}
		// Already verified and file row present?
		if q.Verified && q.BookID != nil {
			if _, ferr := d.DB.GetFileByPath(ctx, p); ferr == nil {
				already++
				continue
			}
		}
		if q.BookID == nil {
			// Cannot attach a file without a book; count as missing.
			missing++
			continue
		}
		format := q.Ext
		if format == "" {
			format = strings.TrimPrefix(strings.ToLower(filepath.Ext(p)), ".")
		}
		if format == "" {
			format = "epub"
		}
		var size *int64
		if q.Size != nil {
			size = q.Size
		} else if st, serr := os.Stat(p); serr == nil {
			sz := st.Size()
			size = &sz
		}
		relpath := q.LibraryPath
		if relpath == "" {
			relpath = p
		}
		upsertVerifiedFile(ctx, d, *q.BookID, p, relpath, format, size, q.Pages, q.CandidateMD5, "queue")
		q.Verified = true
		if q.Stage == "" || q.Stage != "verified" {
			q.Stage = "verified"
		}
		q.Status = "completed"
		if err := d.DB.UpdateQueueItem(ctx, &q); err != nil {
			l.Logf("update queue %d failed: %v", q.ID, err)
			continue
		}
		if b, berr := d.DB.GetBook(ctx, *q.BookID); berr == nil && b.Status != "imported" {
			b.Status = "imported"
			_ = d.DB.UpdateBook(ctx, b)
		}
		has, herr := d.DB.HasImportedHistory(ctx, *q.BookID, p)
		if herr == nil && !has {
			data, _ := json.Marshal(map[string]any{
				"origin": "job", "job_id": j.ID, "path": p, "md5": q.CandidateMD5,
			})
			h := &store.History{
				BookID: q.BookID, SeriesID: q.SeriesID, Series: q.Series, Title: q.Title, Num: q.Num,
				EventType: "imported", Source: firstNonEmptyStr(q.Source, "queue"), DownloadID: q.CandidateMD5, Data: string(data),
			}
			_ = d.DB.CreateHistory(ctx, h)
		}
		imported++
		l.Logf("imported queue %d: %s", q.ID, p)
	}
	return map[string]any{
		"scanned":          scanned,
		"imported":         imported,
		"already_imported": already,
		"missing_file":     missing,
	}, nil
}

func fileExistsLocal(p string) bool {
	st, err := os.Stat(p)
	return err == nil && !st.IsDir()
}

// ---- Backup ----

func handleBackup(ctx context.Context, j *store.Job, d *Deps, l *Logger) (any, error) {
	home := "."
	if d.Cfg != nil && d.Cfg.Home != "" {
		home = d.Cfg.Home
	}
	backupDir := filepath.Join(home, "backups")
	if err := os.MkdirAll(backupDir, 0o700); err != nil {
		return nil, err
	}
	stamp := d.now().UTC().Format("20060102-150405")
	dbFile := filepath.Join(backupDir, "librarry-"+stamp+".db")
	// VACUUM INTO needs a literal path (no bound parameters on all builds).
	quoted := "'" + strings.ReplaceAll(dbFile, "'", "''") + "'"
	if _, err := d.DB.ExecContext(ctx, "VACUUM INTO "+quoted); err != nil {
		l.Logf("VACUUM INTO failed (%v); falling back to file copy", err)
		if _, cerr := d.DB.ExecContext(ctx, "PRAGMA wal_checkpoint(TRUNCATE)"); cerr != nil {
			l.Logf("checkpoint failed: %v", cerr)
		}
		if cpErr := copyFileSame(d.DB.Path, dbFile); cpErr != nil {
			return nil, fmt.Errorf("backup failed: %w", cpErr)
		}
	}
	f, err := os.Open(dbFile)
	if err != nil {
		return nil, err
	}
	_ = f.Sync()
	f.Close()
	if err := os.Chmod(dbFile, 0o600); err != nil {
		return nil, err
	}
	// Copy secret.key next to the DB.
	keySrc := filepath.Join(home, "secret.key")
	keyDst := filepath.Join(backupDir, "librarry-"+stamp+"-secret.key")
	if raw, kerr := os.ReadFile(keySrc); kerr == nil {
		if werr := os.WriteFile(keyDst, raw, 0o600); werr != nil {
			return nil, werr
		}
		_ = os.Chmod(keyDst, 0o600)
		if kf, kerr2 := os.Open(keyDst); kerr2 == nil {
			_ = kf.Sync()
			kf.Close()
		}
	} else {
		l.Logf("secret.key not found at %s (skipped)", keySrc)
	}
	// Prune to backup.keep newest pairs.
	keep := settingRawInt(ctx, d.DB, "backup.keep", 7)
	if keep <= 0 {
		keep = 7
	}
	kept := pruneBackups(backupDir, keep)
	st, _ := os.Stat(dbFile)
	var size int64
	if st != nil {
		size = st.Size()
	}
	l.Logf("backup written: %s (%d bytes), kept=%d", dbFile, size, kept)
	return map[string]any{
		"path":       dbFile,
		"size_bytes": size,
		"kept":       kept,
	}, nil
}

func pruneBackups(dir string, keep int) int {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return 0
	}
	var dbs []string
	for _, e := range entries {
		name := e.Name()
		if !e.IsDir() && strings.HasPrefix(name, "librarry-") && strings.HasSuffix(name, ".db") && !strings.HasSuffix(name, "-secret.key") {
			dbs = append(dbs, name)
		}
	}
	sort.Sort(sort.Reverse(sort.StringSlice(dbs)))
	for i := len(dbs); i > keep; i-- {
		name := dbs[i-1]
		_ = os.Remove(filepath.Join(dir, name))
		_ = os.Remove(filepath.Join(dir, strings.TrimSuffix(name, ".db")+"-secret.key"))
	}
	if len(dbs) < keep {
		return len(dbs)
	}
	return keep
}

// ---- HealthCheck ----

func handleHealthCheck(ctx context.Context, j *store.Job, d *Deps, l *Logger) (any, error) {
	keyPath := ""
	home := "."
	if d.Cfg != nil {
		home = d.Cfg.Home
	}
	keyPath = filepath.Join(home, "secret.key")
	res := health.Run(ctx, health.Options{DB: d.DB, Cfg: d.Cfg, KeyPath: keyPath})
	prevStatus := ""
	if raw, err := d.DB.GetSetting(ctx, "health.last"); err == nil {
		var prev struct {
			Status string `json:"status"`
		}
		if json.Unmarshal([]byte(raw), &prev) == nil {
			prevStatus = prev.Status
		}
	}
	raw, _ := json.Marshal(res)
	_ = d.DB.SetSetting(ctx, "health.last", string(raw))
	_ = d.DB.SetSetting(ctx, "health.last_at", jsonString(store.Now()))
	// Sweep expired/revoked sessions as part of HealthCheck.
	if n, serr := d.DB.SweepExpiredSessions(ctx); serr == nil && n > 0 {
		l.Logf("swept %d expired sessions", n)
	}
	// No-op notification sender: only on status change and only when rows exist.
	if prevStatus != res.Status {
		notifs, _ := d.DB.ListNotifications(ctx)
		for _, n := range notifs {
			if n.Enabled && n.OnHealth {
				l.Logf("notification %q (%s) on_health: status=%s (phase 2 sender is a no-op)", n.Name, n.Kind, res.Status)
			}
		}
	}
	l.Logf("health status=%s checks=%d", res.Status, len(res.Checks))
	return map[string]any{
		"status":     res.Status,
		"checked_at": res.CheckedAt,
		"checks":     res.Checks,
	}, nil
}

// ---- small shared helpers ----

func jsonString(s string) string {
	b, _ := json.Marshal(s)
	return string(b)
}

func truncateStr(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n]
}

func firstNonEmptyStr(vals ...string) string {
	for _, v := range vals {
		if v != "" {
			return v
		}
	}
	return ""
}

func getStr(m map[string]any, key string) string {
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

func copyFileSame(src, dst string) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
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
	if err := os.Rename(tmp, dst); err != nil {
		os.Remove(tmp)
		return err
	}
	return nil
}

// wrappers keep handlers decoupled from watch internals without importing helpers twice.
var _ = errors.New
var _ = time.Now
