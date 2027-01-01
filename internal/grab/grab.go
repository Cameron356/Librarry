package grab

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/Cameron356/librarry/internal/config"
	"github.com/Cameron356/librarry/internal/crypto"
	"github.com/Cameron356/librarry/internal/downloadclients"
	"github.com/Cameron356/librarry/internal/enrich"
	"github.com/Cameron356/librarry/internal/indexers/torznab"
	"github.com/Cameron356/librarry/internal/queue"
	"github.com/Cameron356/librarry/internal/search"
	"github.com/Cameron356/librarry/internal/seriesmap"
	"github.com/Cameron356/librarry/internal/sources/libgen"
	"github.com/Cameron356/librarry/internal/sources/zlibphone"
	"github.com/Cameron356/librarry/internal/store"
	"github.com/Cameron356/librarry/internal/verify"
)

// Sentinel errors returned by Grab.
var (
	ErrIndexer     = errors.New("indexer not found or disabled")
	ErrBlocklisted = errors.New("release is blocklisted")
	ErrOwned       = errors.New("release is already owned")
)

// GrabRequest is the single input to Grab.
type GrabRequest struct {
	IndexerID int64
	GUID      string
	Title     string
	Author    string
	Format    string
	Protocol  string
	InfoHash  string
	MagnetURL string
	Series    string
	Num       string
	Query     string
	SizeBytes int64
	SeriesID  *int64
	BookID    *int64
	Force     bool   // api only: override blocklist/owned
	Origin    string // "job:SearchMissing" | "job:RSSSync" | "api"
}

// Env holds the grab/queue-sync dependencies and test seams.
type Env struct {
	DB  *store.DB
	Cfg *config.Settings
	Box *crypto.Box
	Log *slog.Logger
	// Logf receives job-style log lines when set (jobs handler).
	Logf func(string)
	// Now overrides time.Now for tests.
	Now func() time.Time
	// ClientFor selects a download client by protocol (tests override).
	ClientFor func(ctx context.Context, protocol string) (downloadclients.Client, *store.DownloadClient, error)
	// ClientByID builds a download client by row id (QueueSync/delete).
	ClientByID func(ctx context.Context, id int64) (downloadclients.Client, *store.DownloadClient, error)
	// Import overrides the library ingest step (tests avoid ssh).
	Import ImportFunc
	// Remote overrides the ssh ingest/Kavita pipeline (jobs fake remote).
	Remote RemotePipeline
	// IngestOnInbox overrides the inbox registration step (tests).
	IngestOnInbox func(item map[string]any, state map[string]any, log func(string)) (map[string]any, error)
	// ScpFrom overrides downloading a remote completed file (tests).
	ScpFrom func(remotePath, localPath string) error
	// EnqueueQueueSync is called after a successful grab (deduped QueueSync).
	EnqueueQueueSync func(ctx context.Context)
}

var (
	defaultMu  sync.RWMutex
	defaultEnv *Env
)

// Configure sets the package-level Env used by Grab when called directly.
func Configure(e *Env) {
	defaultMu.Lock()
	defaultEnv = e
	defaultMu.Unlock()
}

func packageEnv() *Env {
	defaultMu.RLock()
	e := defaultEnv
	defaultMu.RUnlock()
	if e == nil {
		return &Env{}
	}
	cp := *e
	return &cp
}

// Grab is the package-level entry point using the configured Env.
func Grab(ctx context.Context, req GrabRequest) (*store.QueueItem, bool, error) {
	return packageEnv().Grab(ctx, req)
}

func (e *Env) now() time.Time {
	if e.Now != nil {
		return e.Now().UTC()
	}
	return time.Now().UTC()
}

func (e *Env) logf(msg string) {
	if e.Logf != nil {
		e.Logf(msg)
		return
	}
	if e.Log != nil {
		e.Log.Info("grab", "msg", msg)
	}
}

func (e *Env) withDefaults() *Env {
	cp := *e
	if cp.Log == nil {
		cp.Log = slog.Default()
	}
	if cp.Now == nil {
		cp.Now = time.Now
	}
	if cp.Cfg != nil {
		config.SetActive(cp.Cfg)
	}
	return &cp
}

func (e *Env) clientFor(ctx context.Context, protocol string) (downloadclients.Client, *store.DownloadClient, error) {
	if e.ClientFor != nil {
		return e.ClientFor(ctx, protocol)
	}
	return downloadclients.For(ctx, e.DB, e.Box, protocol)
}

func (e *Env) clientByID(ctx context.Context, id int64) (downloadclients.Client, *store.DownloadClient, error) {
	if e.ClientByID != nil {
		return e.ClientByID(ctx, id)
	}
	dc, err := e.DB.GetDownloadClient(ctx, id)
	if err != nil {
		return nil, nil, err
	}
	if !dc.Enabled {
		return nil, dc, errors.New("download client disabled")
	}
	c, err := downloadclients.Build(ctx, dc, e.Box)
	if err != nil {
		return nil, dc, err
	}
	return c, dc, nil
}

// DefaultProtocol returns the protocol a stored indexer row implies.
func DefaultProtocol(row *store.Indexer) string {
	if row == nil {
		return ""
	}
	switch row.Kind {
	case "libgen", "zlib_phone":
		return "http"
	case "newznab":
		return "nzb"
	case "torznab":
		extra := map[string]any{}
		_ = json.Unmarshal([]byte(row.Extra), &extra)
		if p, ok := extra["protocol"].(string); ok {
			switch strings.ToLower(strings.TrimSpace(p)) {
			case "usenet", "nzb", "newznab":
				return "nzb"
			case "torrent", "torznab":
				return "torrent"
			}
		}
		return "torrent"
	}
	if row.Kind == "newznab" || strings.Contains(strings.ToLower(row.Kind), "nzb") {
		return "nzb"
	}
	return ""
}

func (e *Env) settingInt(ctx context.Context, key string, def int) int {
	if e.DB == nil {
		return def
	}
	v := e.DB.SettingInt(ctx, key, def)
	if v <= 0 {
		return def
	}
	return v
}

func (e *Env) settingString(ctx context.Context, key, def string) string {
	if e.DB == nil {
		return def
	}
	v := e.DB.SettingString(ctx, key, def)
	if strings.TrimSpace(v) == "" {
		return def
	}
	return v
}

func (e *Env) settingBool(ctx context.Context, key string, def bool) bool {
	if e.DB == nil {
		return def
	}
	return e.DB.SettingBool(ctx, key, def)
}

func parseBackoff(raw string) []time.Duration {
	out := []time.Duration{}
	for _, part := range strings.Split(raw, ",") {
		part = strings.TrimSpace(part)
		if part == "" {
			continue
		}
		d, err := time.ParseDuration(part)
		if err != nil {
			if secs, serr := strconv.Atoi(part); serr == nil {
				d = time.Duration(secs) * time.Second
			} else {
				continue
			}
		}
		out = append(out, d)
	}
	if len(out) == 0 {
		out = []time.Duration{30 * time.Second, 2 * time.Minute, 10 * time.Minute}
	}
	return out
}

func (e *Env) backoffAt(ctx context.Context, idx int) time.Duration {
	bo := parseBackoff(e.settingString(ctx, "queue.retry_backoff", "30s,2m,10m"))
	if idx < 0 {
		idx = 0
	}
	if idx >= len(bo) {
		idx = len(bo) - 1
	}
	return bo[idx]
}

func (e *Env) maxRetries(ctx context.Context) int {
	return e.settingInt(ctx, "queue.max_retries", 3)
}

func (e *Env) graceSeconds(ctx context.Context) int {
	return e.settingInt(ctx, "queue.client_grace_seconds", 120)
}

func firstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if strings.TrimSpace(v) != "" {
			return v
		}
	}
	return ""
}

func releaseHash(req GrabRequest) string {
	return strings.ToLower(strings.TrimSpace(firstNonEmpty(req.InfoHash, req.GUID)))
}

func cleanTitleNorm(title string) string {
	return store.TitleNorm(search.CleanTitle(title))
}

// isOwned checks whether a release title matches an active/completed queue row
// or a book with a verified file (token subset/superset).
func (e *Env) isOwned(ctx context.Context, req GrabRequest, title string) bool {
	tt := queue.Tokens(title)
	if len(tt) == 0 {
		return false
	}
	subset := func(a, b map[string]bool) bool {
		if len(a) == 0 || len(b) == 0 {
			return false
		}
		for k := range a {
			if !b[k] {
				return false
			}
		}
		return true
	}
	hit := func(candidate string) bool {
		ct := queue.Tokens(candidate)
		if len(ct) == 0 {
			return false
		}
		return subset(ct, tt) || subset(tt, ct)
	}
	// Scope to series when known.
	var seriesID *int64
	if req.SeriesID != nil {
		seriesID = req.SeriesID
	} else if req.BookID != nil {
		if b, err := e.DB.GetBook(ctx, *req.BookID); err == nil && b.SeriesID != nil {
			seriesID = b.SeriesID
		}
	}
	qf := store.QueueFilter{Limit: 100000}
	if seriesID != nil {
		qf.SeriesID = seriesID
	}
	items, _, err := e.DB.ListQueue(ctx, qf)
	releaseKey := releaseHash(req)
	if err == nil {
		for _, q := range items {
			if q.Status == StatusCancelled || q.Status == StatusFailed {
				continue
			}
			// The same release is a dedupe, not "owned"; let step 3 return it.
			if releaseKey != "" && strings.EqualFold(strings.TrimSpace(q.CandidateMD5), releaseKey) {
				continue
			}
			if hit(q.Title) {
				return true
			}
		}
	}
	hasFile := true
	bf := store.BookFilter{HasFile: &hasFile, Limit: 100000}
	if seriesID != nil {
		bf.SeriesID = seriesID
	}
	books, _, err := e.DB.ListBooks(ctx, bf)
	if err == nil {
		for _, b := range books {
			if hit(b.Title) {
				return true
			}
		}
	}
	return false
}

// findTarget resolves an existing book/series without mutating the DB.
func (e *Env) findTarget(ctx context.Context, req GrabRequest, titleNorm string) (*store.Book, *store.Series) {
	if req.BookID != nil {
		if b, err := e.DB.GetBook(ctx, *req.BookID); err == nil {
			var s *store.Series
			if b.SeriesID != nil {
				if ser, serr := e.DB.GetSeries(ctx, *b.SeriesID); serr == nil {
					s = ser
				}
			}
			return b, s
		}
	}
	var s *store.Series
	if req.SeriesID != nil {
		if ser, err := e.DB.GetSeries(ctx, *req.SeriesID); err == nil {
			s = ser
		}
	} else if strings.TrimSpace(req.Series) != "" {
		if ser, err := e.DB.SeriesByNorm(ctx, store.NormName(req.Series)); err == nil {
			s = ser
		}
	}
	var b *store.Book
	if titleNorm != "" {
		var sid *int64
		if s != nil {
			sid = &s.ID
		} else if req.SeriesID != nil {
			sid = req.SeriesID
		}
		if found, err := e.DB.BookBySeriesTitle(ctx, sid, titleNorm); err == nil {
			b = found
		}
	}
	if b != nil && s == nil && b.SeriesID != nil {
		if ser, err := e.DB.GetSeries(ctx, *b.SeriesID); err == nil {
			s = ser
		}
	}
	return b, s
}

func (e *Env) ensureTarget(ctx context.Context, req GrabRequest, title string) (*store.Book, *store.Series, error) {
	titleNorm := store.TitleNorm(title)
	b, s := e.findTarget(ctx, req, titleNorm)
	if b != nil {
		return b, s, nil
	}
	if s == nil {
		seriesName := strings.TrimSpace(req.Series)
		if seriesName == "" && req.SeriesID == nil {
			// Standalone book.
			nb := &store.Book{Title: title, Author: config.NormalizeAuthor(req.Author), Monitored: true, Sources: []string{"api"}}
			if err := e.DB.CreateBook(ctx, nb); err != nil {
				return nil, nil, err
			}
			return nb, nil, nil
		}
		if req.SeriesID != nil {
			ser, err := e.DB.GetSeries(ctx, *req.SeriesID)
			if err != nil {
				return nil, nil, err
			}
			s = ser
		} else {
			author := config.NormalizeAuthor(req.Author)
			ns := &store.Series{Name: seriesName, Author: author, Monitored: false, Status: "continuing", Sources: []string{"api"}}
			if author != "" && author != "Unknown Author" {
				if id, name, err := e.DB.EnsureAuthor(ctx, author); err == nil {
					ns.AuthorID = &id
					ns.Author = name
				}
			}
			if err := e.DB.CreateSeries(ctx, ns); err != nil {
				return nil, nil, err
			}
			s = ns
		}
	}
	author := firstNonEmpty(req.Author, s.Author)
	nb := &store.Book{
		Title:          title,
		SeriesIndexRaw: strings.TrimSpace(req.Num),
		Author:         config.NormalizeAuthor(author),
		Monitored:      true,
		Status:         "wanted",
		Sources:        []string{"api"},
	}
	if s != nil {
		sid := s.ID
		nb.SeriesID = &sid
		nb.Series = s.Name
	}
	if nb.SeriesIndexRaw != "" {
		if f, perr := strconv.ParseFloat(nb.SeriesIndexRaw, 64); perr == nil {
			nb.SeriesIndex = &f
		}
	}
	if err := e.DB.CreateBook(ctx, nb); err != nil {
		return nil, s, err
	}
	return nb, s, nil
}

// buildSnapJSON builds the pick release snapshot (capped at 8 KiB).
func buildSnapJSON(ix *store.Indexer, req GrabRequest, protocol string) string {
	base := map[string]any{
		"indexer_id": ix.ID,
		"indexer":    ix.Name,
		"kind":       ix.Kind,
		"protocol":   protocol,
		"guid":       req.GUID,
		"title":      req.Title,
		"author":     req.Author,
		"format":     req.Format,
		"size_bytes": req.SizeBytes,
		"infohash":   req.InfoHash,
		"magnet_url": req.MagnetURL,
		"info_url":   "",
		"series":     req.Series,
		"num":        req.Num,
		"categories": []int{},
	}
	raw, _ := json.Marshal(base)
	if len(raw) <= 8192 {
		return string(raw)
	}
	// Drop or trim fields until the snapshot fits.
	delete(base, "info_url")
	delete(base, "author")
	delete(base, "categories")
	raw, _ = json.Marshal(base)
	if len(raw) <= 8192 {
		return string(raw)
	}
	magnet := req.MagnetURL
	for len(magnet) > 64 {
		magnet = magnet[:len(magnet)/2]
		base["magnet_url"] = magnet
		title := req.Title
		if len(title) > 128 {
			title = title[:128]
		}
		base["title"] = title
		raw, _ = json.Marshal(base)
		if len(raw) <= 8192 {
			return string(raw)
		}
	}
	return string(raw)
}

func (e *Env) cancelRowForSupersede(ctx context.Context, r *store.QueueItem) {
	r.Status = StatusCancelled
	r.Reason = "superseded by new release"
	r.RetryAfter = nil
	_ = e.DB.UpdateQueueItem(ctx, r)
	if r.DownloadClientID != nil && r.DownloadID != "" {
		if c, _, err := e.clientByID(ctx, *r.DownloadClientID); err == nil {
			_ = c.Remove(ctx, r.DownloadID, true)
		}
	}
	if r.BookID != nil {
		if b, err := e.DB.GetBook(ctx, *r.BookID); err == nil && b.Status == "grabbed" {
			b.Status = "wanted"
			_ = e.DB.UpdateBook(ctx, b)
		}
	}
}

// Grab is the only entry point for automatic search, RSS and POST /search/grab.
func (e *Env) Grab(ctx context.Context, req GrabRequest) (*store.QueueItem, bool, error) {
	e = e.withDefaults()
	if e.DB == nil {
		return nil, false, errors.New("grab: no database")
	}
	ix, err := e.DB.GetIndexer(ctx, req.IndexerID)
	if err != nil || ix == nil || !ix.Enabled {
		return nil, false, fmt.Errorf("%w: %d", ErrIndexer, req.IndexerID)
	}
	title := strings.TrimSpace(req.Title)
	if title == "" {
		title = strings.TrimSpace(req.GUID)
	}
	if title == "" {
		return nil, false, errors.New("grab: title or guid required")
	}
	if req.Origin == "" {
		req.Origin = "api"
	}
	protocol := strings.TrimSpace(req.Protocol)
	if protocol == "" {
		protocol = DefaultProtocol(ix)
	}
	releaseKey := releaseHash(req)
	titleNorm := cleanTitleNorm(title)

	// 1. Blocklist re-check (hash + global title before any DB mutation).
	if !req.Force {
		blocked, berr := e.DB.BlocklistMatch(ctx, req.BookID, releaseKey, titleNorm)
		if berr != nil {
			return nil, false, berr
		}
		if blocked {
			return nil, false, ErrBlocklisted
		}
	}

	// Resolve existing target before owned/dedupe checks (no creation yet).
	book, series := e.findTarget(ctx, req, store.TitleNorm(title))
	if book != nil && !req.Force {
		blocked, berr := e.DB.BlocklistMatch(ctx, &book.ID, releaseKey, titleNorm)
		if berr != nil {
			return nil, false, berr
		}
		if blocked {
			return nil, false, ErrBlocklisted
		}
	}

	// Owned check for API grabs.
	if req.Origin == "api" && !req.Force {
		if e.isOwned(ctx, req, title) {
			return nil, false, ErrOwned
		}
	}

	// 3. Dedupe / supersede.
	seriesName := strings.TrimSpace(req.Series)
	if book != nil && book.Series != "" {
		seriesName = book.Series
	}
	if seriesName == "" && series != nil {
		seriesName = series.Name
	}
	itemKey := seriesName + "|" + title

	allRows, _, lerr := e.DB.ListQueue(ctx, store.QueueFilter{Limit: 100000})
	if lerr != nil {
		return nil, false, lerr
	}
	sameItem := []store.QueueItem{}
	for _, r := range allRows {
		if r.ItemKey == itemKey {
			sameItem = append(sameItem, r)
		}
	}
	sort.SliceStable(sameItem, func(i, j int) bool { return sameItem[i].ID > sameItem[j].ID })

	var reuse *store.QueueItem
	for i := range sameItem {
		r := sameItem[i]
		sameRelease := strings.EqualFold(strings.TrimSpace(r.CandidateMD5), releaseKey) && releaseKey != ""
		switch r.Status {
		case StatusCompleted:
			if sameRelease {
				cp := r
				return &cp, true, nil
			}
		case StatusPending, StatusQueued, StatusSearching, StatusDownloading, StatusImporting:
			if sameRelease {
				if r.Status == StatusPending && strings.HasPrefix(req.Origin, "job:") {
					if reuse == nil {
						cp := r
						reuse = &cp
					}
					continue
				}
				cp := r
				return &cp, true, nil
			}
			// Active different release: cancel it (and remove from its client),
			// then reuse the row (queue.item_key is unique) for the new release.
			cp := r
			e.cancelRowForSupersede(ctx, &cp)
			if reuse == nil {
				reuse = &cp
			}
		}
	}
	if reuse == nil {
		for i := range sameItem {
			r := sameItem[i]
			if r.Status == StatusFailed || r.Status == StatusCancelled || r.Status == StatusPending {
				cp := r
				reuse = &cp
				break
			}
		}
	}

	// 2. Ensure the book/series exist.
	book, series, err = e.ensureTarget(ctx, req, title)
	if err != nil {
		return nil, false, err
	}
	author := firstNonEmpty(req.Author, book.Author)
	if seriesName == "" && series != nil {
		seriesName = series.Name
	}
	if seriesName == "" && book.Series != "" {
		seriesName = book.Series
	}
	itemKey = seriesName + "|" + title

	snap := buildSnapJSON(ix, req, protocol)

	var qi *store.QueueItem
	if reuse != nil {
		qi = reuse
		qi.BookID = &book.ID
		if series != nil {
			sid := series.ID
			qi.SeriesID = &sid
		} else {
			qi.SeriesID = book.SeriesID
		}
		qi.Series = seriesName
		qi.Num = strings.TrimSpace(req.Num)
		if qi.Num == "" {
			qi.Num = book.SeriesIndexRaw
		}
		qi.Title = title
		qi.Author = author
		qi.Query = req.Query
		qi.ItemKey = itemKey
		qi.Status = StatusQueued
		qi.Stage = ""
		qi.FailedStage = ""
		qi.Verified = false
		qi.Reason = ""
		qi.Source = ix.Name
		qi.DownloadClientID = nil
		qi.DownloadID = ""
		qi.CandidateMD5 = releaseKey
		qi.File = ""
		qi.Ext = req.Format
		qi.LocalPath = ""
		qi.LibraryPath = ""
		qi.Pick = snap
		qi.Queries = "[]"
		qi.Candidates = "[]"
		qi.MetadataEnrichment = ""
		qi.Attempts = 0
		qi.RetryAfter = nil
		if req.SizeBytes > 0 {
			sz := req.SizeBytes
			qi.Size = &sz
		} else {
			qi.Size = nil
		}
		qi.Pages = nil
		qi.MediaErrors = nil
		qi.KavitaSeriesID = nil
		qi.KavitaVolumeID = nil
		progress := float64(0)
		qi.Progress = &progress
		if err := e.DB.UpdateQueueItem(ctx, qi); err != nil {
			return nil, false, err
		}
	} else {
		qi = &store.QueueItem{
			BookID:       &book.ID,
			Series:       seriesName,
			Num:          strings.TrimSpace(req.Num),
			Title:        title,
			Author:       author,
			Query:        req.Query,
			ItemKey:      itemKey,
			Status:       StatusQueued,
			Source:       ix.Name,
			CandidateMD5: releaseKey,
			Pick:         snap,
			Queries:      "[]",
			Candidates:   "[]",
			Ext:          req.Format,
		}
		if qi.Num == "" {
			qi.Num = book.SeriesIndexRaw
		}
		if series != nil {
			sid := series.ID
			qi.SeriesID = &sid
		} else {
			qi.SeriesID = book.SeriesID
		}
		if req.SizeBytes > 0 {
			sz := req.SizeBytes
			qi.Size = &sz
		}
		progress := float64(0)
		qi.Progress = &progress
		before := qi.Status
		qi.Status = ""
		if err := e.DB.CreateQueueItem(ctx, qi); err != nil {
			return nil, false, err
		}
		qi.Status = StatusQueued
		_ = before
	}
	// Book status -> grabbed.
	book.Status = "grabbed"
	_ = e.DB.UpdateBook(ctx, book)

	if protocol == "http" {
		return e.grabDirect(ctx, qi, ix, req, protocol)
	}
	return e.grabClient(ctx, qi, ix, req, protocol)
}

// addURLFor resolves the URL handed to SAB/qB. Magnet URIs are only accepted
// from the stored request (never the NZB link); NZB links are built server-side
// from the indexer row's t=get endpoint.
func addURLFor(req GrabRequest, ix *store.Indexer, protocol string) (string, error) {
	if protocol == "torrent" {
		if strings.HasPrefix(strings.TrimSpace(req.MagnetURL), "magnet:") {
			return req.MagnetURL, nil
		}
		if strings.TrimSpace(req.InfoHash) != "" {
			return fmt.Sprintf("magnet:?xt=urn:btih:%s&dn=%s", req.InfoHash, url.QueryEscape(req.Title)), nil
		}
	}
	if ix == nil {
		return "", errors.New("missing indexer")
	}
	if ix.Kind == "torznab" || ix.Kind == "newznab" {
		c := torznab.New(ix, nil)
		guid := req.GUID
		if guid == "" {
			guid = req.InfoHash
		}
		return c.GetURL(guid)
	}
	if strings.HasPrefix(strings.TrimSpace(req.MagnetURL), "magnet:") {
		return req.MagnetURL, nil
	}
	return "", fmt.Errorf("no download link for %s release (protocol %s)", ix.Kind, protocol)
}

func (e *Env) grabClient(ctx context.Context, qi *store.QueueItem, ix *store.Indexer, req GrabRequest, protocol string) (*store.QueueItem, bool, error) {
	client, dc, cerr := e.clientFor(ctx, protocol)
	if cerr != nil {
		var noClient downloadclients.ErrNoClient
		reason := cerr.Error()
		if errors.As(cerr, &noClient) {
			reason = "no download client for " + protocol
		}
		qi.Status = StatusFailed
		qi.FailedStage = "download"
		qi.Reason = reason
		qi.RetryAfter = nil
		_ = e.DB.UpdateQueueItem(ctx, qi)
		e.recordHistory(ctx, qi, "download_failed", map[string]any{
			"origin": req.Origin, "reason": reason, "retryable": false, "indexer": ix.Name, "guid": req.GUID,
		})
		e.logf(fmt.Sprintf("grab failed %s: %s", qi.Title, reason))
		return qi, false, nil
	}
	addURL, uerr := addURLFor(req, ix, protocol)
	if uerr != nil {
		_, _ = e.recordDownloadFailure(ctx, qi, ix, req, true, uerr.Error(), uerr.Error(), nil, protocol)
		return qi, false, nil
	}
	addReq := downloadclients.AddRequest{
		Name: dc.Name, URL: addURL, Category: dc.Category,
		SavePath: extraStr(dc.Extra, "save_path"),
		Title:    qi.Title, Protocol: protocol, InfoHash: req.InfoHash,
	}
	id, aerr := client.Add(ctx, addReq)
	if aerr != nil {
		permanent := downloadclients.IsPermanent(aerr)
		_, _ = e.recordDownloadFailure(ctx, qi, ix, req, permanent, aerr.Error(), aerr.Error(), client, protocol)
		e.logf(fmt.Sprintf("grab add failed %s (%s): %s", qi.Title, protocol, aerr.Error()))
		return qi, false, nil
	}
	dcID := dc.ID
	qi.DownloadClientID = &dcID
	qi.DownloadID = id
	qi.Status = StatusDownloading
	qi.Stage = "downloading"
	qi.Progress = floatPtr(0)
	if req.SizeBytes > 0 {
		sz := req.SizeBytes
		qi.Size = &sz
		qi.SizeLeft = &sz
	}
	qi.Reason = ""
	qi.RetryAfter = nil
	if err := e.DB.UpdateQueueItem(ctx, qi); err != nil {
		return nil, false, err
	}
	idxID := ix.ID
	e.recordHistoryFull(ctx, qi, "grabbed", &idxID, &dcID, id, map[string]any{
		"origin": req.Origin, "indexer": ix.Name, "guid": req.GUID, "protocol": protocol,
		"title": qi.Title, "size": req.SizeBytes, "download_id": id,
	})
	if e.EnqueueQueueSync != nil {
		e.EnqueueQueueSync(ctx)
	}
	e.logf(fmt.Sprintf("grabbed %s via %s (id=%s)", qi.Title, dc.Name, id))
	return qi, false, nil
}

func floatPtr(v float64) *float64 { return &v }

func extraStr(raw, key string) string {
	m := map[string]any{}
	_ = json.Unmarshal([]byte(raw), &m)
	if v, ok := m[key].(string); ok {
		return strings.TrimSpace(v)
	}
	return ""
}

func pickInfohash(pick string) string {
	m := map[string]any{}
	if json.Unmarshal([]byte(pick), &m) == nil {
		if v, ok := m["infohash"].(string); ok {
			return v
		}
	}
	return ""
}

// recordDownloadFailure applies the phase-4 retry/blocklist policy. It reports
// whether the release was blocklisted and whether the row became failed.
func (e *Env) recordDownloadFailure(ctx context.Context, qi *store.QueueItem, ix *store.Indexer, req GrabRequest,
	permanent bool, reason, message string, client downloadclients.Client, protocol string) (bool, bool) {
	maxRetries := e.maxRetries(ctx)
	idxID := ix.ID
	if qi.DownloadID == "" && qi.CandidateMD5 != "" {
		// keep candidate for blocklist
	}
	if permanent {
		qi.Status = StatusFailed
		qi.FailedStage = "download"
		qi.Reason = truncateStr(message, 300)
		qi.RetryAfter = nil
		_ = e.DB.UpdateQueueItem(ctx, qi)
		e.recordHistoryFull(ctx, qi, "download_failed", &idxID, qi.DownloadClientID, qi.DownloadID, map[string]any{
			"origin": req.Origin, "retryable": false, "permanent": true, "attempt": qi.Attempts,
			"reason": reason, "indexer": ix.Name, "protocol": protocol,
		})
		hash := strings.ToLower(firstNonEmpty(pickInfohash(qi.Pick), qi.DownloadID, qi.CandidateMD5))
		e.addBlocklistAndHistory(ctx, qi, &idxID, hash, "download_failed", truncateStr(message, 300))
		if client != nil && qi.DownloadID != "" {
			_ = client.Remove(ctx, qi.DownloadID, true)
		}
		return true, true
	}
	qi.Attempts++
	if qi.Attempts < maxRetries {
		delay := e.backoffAt(ctx, qi.Attempts-1)
		ra := e.now().Add(delay).Format(store.TimeFormat)
		qi.Status = StatusQueued
		qi.Reason = truncateStr(reason, 300)
		qi.RetryAfter = &ra
		qi.DownloadID = ""
		qi.Progress = floatPtr(0)
		_ = e.DB.UpdateQueueItem(ctx, qi)
		e.recordHistoryFull(ctx, qi, "download_failed", &idxID, qi.DownloadClientID, "", map[string]any{
			"origin": req.Origin, "retryable": true, "attempt": qi.Attempts, "reason": reason,
			"retry_after": ra, "indexer": ix.Name, "protocol": protocol,
		})
		return false, false
	}
	qi.Status = StatusFailed
	qi.FailedStage = "download"
	qi.Reason = truncateStr(reason, 300)
	qi.RetryAfter = nil
	_ = e.DB.UpdateQueueItem(ctx, qi)
	e.recordHistoryFull(ctx, qi, "download_failed", &idxID, qi.DownloadClientID, qi.DownloadID, map[string]any{
		"origin": req.Origin, "retryable": false, "attempt": qi.Attempts, "reason": reason,
		"indexer": ix.Name, "protocol": protocol,
	})
	hash := strings.ToLower(firstNonEmpty(pickInfohash(qi.Pick), qi.DownloadID, qi.CandidateMD5))
	e.addBlocklistAndHistory(ctx, qi, &idxID, hash, "retries_exhausted", truncateStr(reason, 300))
	if client != nil && qi.DownloadID != "" {
		_ = client.Remove(ctx, qi.DownloadID, true)
	}
	return true, true
}

func (e *Env) addBlocklistAndHistory(ctx context.Context, qi *store.QueueItem, indexerID *int64, hash, reason, message string) {
	if hash == "" && qi.Title == "" {
		return
	}
	entry := &store.BlocklistEntry{
		BookID: qi.BookID, SeriesID: qi.SeriesID, Title: qi.Title, Hash: hash,
		Source: qi.Source, IndexerID: indexerID, Reason: reason, Message: message,
	}
	_ = e.DB.BlocklistAddEntry(ctx, entry)
	e.recordHistoryFull(ctx, qi, "blocked", indexerID, qi.DownloadClientID, qi.DownloadID, map[string]any{
		"hash": hash, "reason": reason, "had_blocklist": true, "title": qi.Title,
	})
}

func (e *Env) recordHistory(ctx context.Context, qi *store.QueueItem, eventType string, data map[string]any) {
	e.recordHistoryFull(ctx, qi, eventType, nil, qi.DownloadClientID, qi.DownloadID, data)
}

func (e *Env) recordHistoryFull(ctx context.Context, qi *store.QueueItem, eventType string, indexerID, clientID *int64, downloadID string, data map[string]any) {
	b, _ := json.Marshal(data)
	if downloadID == "" {
		downloadID = qi.CandidateMD5
	}
	h := &store.History{
		BookID: qi.BookID, SeriesID: qi.SeriesID, Series: qi.Series, Title: qi.Title, Num: qi.Num,
		EventType: eventType, Source: qi.Source, IndexerID: indexerID, DownloadClientID: clientID,
		DownloadID: downloadID, Data: string(b),
	}
	_ = e.DB.CreateHistory(ctx, h)
}

// ---- direct (http / libgen / zlib_phone) grab ----

func (e *Env) grabDirect(ctx context.Context, qi *store.QueueItem, ix *store.Indexer, req GrabRequest, protocol string) (*store.QueueItem, bool, error) {
	if err := setStatus(qi, StatusDownloading); err != nil {
		return nil, false, err
	}
	qi.Stage = "downloading"
	if err := e.DB.UpdateQueueItem(ctx, qi); err != nil {
		return nil, false, err
	}
	cfg := e.Cfg
	if cfg == nil {
		cfg = config.GetSettings()
	}
	workdir := filepath.Join(cfg.Work, "queue-"+strconv.FormatInt(qi.ID, 10))
	if err := os.MkdirAll(workdir, 0o755); err != nil {
		return nil, false, err
	}
	item := map[string]any{
		"series": qi.Series, "num": qi.Num, "title": qi.Title,
		"author": qi.Author, "query": req.Query,
	}
	maxCand := e.settingInt(ctx, "grab.max_candidates", 3)
	var res map[string]any
	var ferr error
	if ix.Kind == "zlib_phone" {
		zsrc := zlibphone.New(workdir)
		func() {
			defer func() {
				if rec := recover(); rec != nil {
					res = map[string]any{"status": "failed", "source": "zlib-phone",
						"reason": fmt.Sprintf("phone exception: %s", truncateStr(fmt.Sprintf("%v", rec), 150))}
				}
			}()
			res = zsrc.FetchItem(item, e.logf)
		}()
	} else {
		res, ferr = libgen.FetchItem(item, workdir, e.logf, maxCand, 0)
	}
	if ferr != nil {
		qi.Status = StatusFailed
		qi.FailedStage = "fetch"
		qi.Reason = fmt.Sprintf("libgen exception: %s", truncateStr(ferr.Error(), 180))
		_ = e.DB.UpdateQueueItem(ctx, qi)
		idxID := ix.ID
		e.recordHistoryFull(ctx, qi, "download_failed", &idxID, nil, qi.CandidateMD5, map[string]any{
			"origin": req.Origin, "reason": qi.Reason, "retryable": false,
		})
		return qi, false, nil
	}
	// Blocklist candidates rejected by epub verification.
	if e.settingBool(ctx, "blocklist.auto_on_verify_failure", true) {
		if rej, ok := res["verify_rejected"].([]map[string]any); ok {
			for _, r := range rej {
				md5, _ := r["md5"].(string)
				reason, _ := r["reason"].(string)
				if strings.TrimSpace(md5) == "" {
					continue
				}
				idxID := ix.ID
				entry := &store.BlocklistEntry{
					BookID: qi.BookID, SeriesID: qi.SeriesID, Title: qi.Title,
					Hash: strings.ToLower(md5), Source: ix.Name, IndexerID: &idxID,
					Reason: "verify_failed", Message: reason,
				}
				_ = e.DB.BlocklistAddEntry(ctx, entry)
				e.recordHistoryFull(ctx, qi, "blocked", &idxID, nil, md5, map[string]any{
					"hash": strings.ToLower(md5), "reason": "verify_failed", "had_blocklist": true, "message": reason,
				})
			}
		}
	}
	if mapStr(res, "status") != "downloaded" {
		reason := mapStr(res, "reason")
		if reason == "" {
			reason = mapStr(res, "status")
		}
		qi.Status = StatusFailed
		qi.FailedStage = "fetch"
		qi.Reason = truncateStr(reason, 300)
		if src := mapStr(res, "source"); src != "" {
			qi.Source = src
		}
		_ = e.DB.UpdateQueueItem(ctx, qi)
		idxID := ix.ID
		e.recordHistoryFull(ctx, qi, "download_failed", &idxID, nil, qi.CandidateMD5, map[string]any{
			"origin": req.Origin, "reason": qi.Reason, "retryable": false,
		})
		return qi, false, nil
	}
	file := mapStr(res, "file")
	ext := strings.ToLower(mapStr(res, "ext"))
	if ext == "" {
		ext = "epub"
	}
	md5 := strings.ToLower(mapStr(res, "md5"))
	if md5 == "" {
		md5 = strings.ToLower(qi.CandidateMD5)
	}
	// Metadata/cover enrichment for epubs, same as the CLI pipeline.
	enrichDownloadedEpub(res, item, e.logf)
	if qi.MetadataEnrichment == "" {
		if me, ok := res["metadata_enrichment"]; ok && me != nil {
			if b, merr := json.Marshal(me); merr == nil {
				qi.MetadataEnrichment = string(b)
			}
		}
	}
	qi.File = file
	qi.Ext = ext
	if src := mapStr(res, "source"); src != "" {
		qi.Source = src
	}
	if st, serr := os.Stat(file); serr == nil {
		sz := st.Size()
		qi.Size = &sz
	} else if size, ok := anyInt64(res["size"]); ok {
		sz := size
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
	qi.DownloadID = md5
	qi.CandidateMD5 = md5

	if err := setStatus(qi, StatusImporting); err != nil {
		return nil, false, err
	}
	qi.Stage = "downloaded"
	if err := e.DB.UpdateQueueItem(ctx, qi); err != nil {
		return nil, false, err
	}
	out, ierr := e.runImport(ctx, qi, file, false, e.logf)
	if ierr != nil {
		idxID := ix.ID
		var se *StageError
		stage := "ingest"
		reason := truncateStr(ierr.Error(), 300)
		if errors.As(ierr, &se) && se.Stage != "" {
			stage = se.Stage
			if se.Reason != "" {
				reason = truncateStr(se.Reason, 300)
			}
		}
		qi.Status = StatusFailed
		qi.Stage = "downloaded"
		qi.FailedStage = stage
		qi.Reason = reason
		qi.Verified = false
		_ = e.DB.UpdateQueueItem(ctx, qi)
		if stage == "verify" {
			e.recordHistoryFull(ctx, qi, "verify_failed", &idxID, nil, md5, map[string]any{
				"origin": req.Origin, "stage": "verify", "reason": reason, "md5": md5, "path": qi.LibraryPath,
			})
			e.logf(fmt.Sprintf("verify FAILED %s: %s", qi.Title, reason))
		} else {
			e.recordHistoryFull(ctx, qi, "import_failed", &idxID, nil, md5, map[string]any{
				"origin": req.Origin, "stage": stage, "reason": reason, "md5": md5, "ext": ext, "source": qi.Source,
			})
			e.logf(fmt.Sprintf("ingest FAILED %s: %s", qi.Title, reason))
		}
		return qi, false, nil
	}
	e.finishImportSuccess(ctx, qi, ix, req.Origin, out, md5, ext, false)
	return qi, false, nil
}

func enrichDownloadedEpub(res map[string]any, item map[string]any, log func(string)) {
	if mapStr(res, "status") != "downloaded" || strings.ToLower(mapStr(res, "ext")) != "epub" {
		return
	}
	file := mapStr(res, "file")
	if file == "" {
		return
	}
	func() {
		defer func() {
			if rec := recover(); rec != nil {
				res["metadata_enrichment"] = map[string]any{
					"performed": false, "error": truncateStr(fmt.Sprintf("%v", rec), 200),
				}
				if log != nil {
					log(fmt.Sprintf("  enrichment error (continuing): %s", truncateStr(fmt.Sprintf("%v", rec), 150)))
				}
			}
		}()
		var smMap map[string]any
		if m, ok := res["source_meta"].(map[string]any); ok {
			smMap = m
		}
		info := enrich.EnrichEpub(file, queue.Item(item), enrich.EnrichOptions{
			SourceMeta: enrich.SourceMetaFromMap(smMap),
			Log:        log,
		})
		res["metadata_enrichment"] = info
		if info.Performed && log != nil {
			lookupSrc := "None"
			if info.Lookup != nil {
				lookupSrc = info.Lookup.Source
			}
			errStr := "None"
			if info.Error != nil {
				errStr = *info.Error
			}
			log(fmt.Sprintf("  enrichment %s: cover_embedded=%v lookup=%s error=%s",
				itemDisplay(item), info.CoverEmbedded, lookupSrc, errStr))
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
	series := queue.Str(item, "series")
	title := queue.Str(item, "title")
	num := queue.Str(item, "num")
	if series == "" {
		return title
	}
	return fmt.Sprintf("%s #%s — %s", series, num, title)
}

// finishImportSuccess applies a successful import outcome to the queue row,
// book, verified file row and history.
func (e *Env) finishImportSuccess(ctx context.Context, qi *store.QueueItem, ix *store.Indexer, origin string,
	out *ImportOutcome, md5, ext string, clientCompleted bool) {
	if out.LibraryPath != "" {
		qi.LibraryPath = out.LibraryPath
	}
	if out.LocalPath != "" {
		qi.LocalPath = out.LocalPath
	} else if qi.LocalPath == "" {
		qi.LocalPath = qi.File
	}
	if out.Size != nil {
		qi.Size = out.Size
	}
	if out.Pages != nil {
		qi.Pages = out.Pages
	}
	if out.MediaErrors != nil {
		qi.MediaErrors = out.MediaErrors
	}
	if out.KavitaSeriesID != nil {
		qi.KavitaSeriesID = out.KavitaSeriesID
	}
	if out.KavitaVolumeID != nil {
		qi.KavitaVolumeID = out.KavitaVolumeID
	}
	qi.Status = StatusCompleted
	qi.Stage = "verified"
	qi.FailedStage = ""
	qi.Reason = ""
	qi.RetryAfter = nil
	qi.Verified = true
	_ = e.DB.UpdateQueueItem(ctx, qi)

	var idxID *int64
	if ix != nil {
		id := ix.ID
		idxID = &id
	}
	// grabbed history (for direct grabs; client grabs record it at add time).
	if !clientCompleted {
		e.recordHistoryFull(ctx, qi, "grabbed", idxID, nil, md5, map[string]any{
			"origin": origin, "md5": md5, "ext": ext, "source": qi.Source,
		})
	}
	if qi.BookID != nil {
		item := itemForQueue(qi)
		format := ext
		if format == "" {
			format = strings.TrimPrefix(strings.ToLower(filepath.Ext(qi.LibraryPath)), ".")
		}
		if format == "" {
			format = "epub"
		}
		rel := seriesmap.ExpectedLibraryRelpath(item, format)
		upsertVerifiedFile(ctx, e, *qi.BookID, qi.LibraryPath, rel, format, qi.Size, qi.Pages, md5, "queue")
		if b, err := e.DB.GetBook(ctx, *qi.BookID); err == nil {
			b.Status = "imported"
			_ = e.DB.UpdateBook(ctx, b)
		}
		_ = e.DB.ReconcileRequestsForBook(ctx, *qi.BookID)
		data := map[string]any{
			"origin": origin, "path": qi.LibraryPath, "md5": md5, "pages": qi.Pages,
		}
		if qi.MediaErrors != nil {
			data["mediaerrors"] = *qi.MediaErrors
		}
		if qi.KavitaSeriesID != nil {
			data["kavita_series_id"] = *qi.KavitaSeriesID
		}
		if qi.KavitaVolumeID != nil {
			data["kavita_volume_id"] = *qi.KavitaVolumeID
		}
		e.recordHistoryFull(ctx, qi, "imported", idxID, qi.DownloadClientID, md5, data)
	}
	if out.MapAction != "" {
		e.logf(fmt.Sprintf("series-map %s", out.MapAction))
	}
	e.logf(fmt.Sprintf("imported %s -> %s", qi.Title, qi.LibraryPath))
}

func upsertVerifiedFile(ctx context.Context, e *Env, bookID int64, path, relpath, format string,
	size, pages *int64, md5, source string) *store.File {
	if existing, err := e.DB.GetFileByPath(ctx, path); err == nil && existing != nil {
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
		_ = e.DB.UpdateFile(ctx, existing)
		return existing
	}
	f := &store.File{
		BookID: bookID, Path: path, Relpath: relpath, Format: format, Size: size, PageCount: pages,
		Md5: md5, Source: source, ExistsFlag: true, Verified: true,
	}
	_ = e.DB.CreateFile(ctx, f)
	return f
}
