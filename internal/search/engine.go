package search

import (
	"context"
	"fmt"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/Cameron356/librarry/internal/config"
	"github.com/Cameron356/librarry/internal/indexers"
	"github.com/Cameron356/librarry/internal/queue"
	"github.com/Cameron356/librarry/internal/store"
)

// Mode selects automatic (grab-eligible only) or interactive search.
type Mode string

const (
	ModeAutomatic   Mode = "automatic"
	ModeInteractive Mode = "interactive"
)

// Request is one engine search request.
type Request struct {
	Query      string
	Title      string
	Author     string
	Series     string
	Num        string
	Year       int
	SeriesID   *int64
	BookID     *int64
	IndexerIDs []int64
	Limit      int
	Mode       Mode
	Categories []int
	// Queries, when set, are the per-indexer queries (watch search rows).
	Queries         []string
	MatchTokens     []string
	PreferredFormat string
}

// SearchError is a per-indexer failure.
type SearchError struct {
	Indexer   string `json:"indexer"`
	IndexerID int64  `json:"indexer_id"`
	Message   string `json:"message"`
}

// Hit is one scored + decided release.
type Hit struct {
	Release   indexers.Release
	Score     float64
	Recall    float64
	Precision float64
	Decision  Decision
	AlsoOn    []string
}

// Result is the engine output.
type Result struct {
	Releases    []Hit         `json:"results"`
	SourcesUsed []string      `json:"sources_used"`
	Errors      []SearchError `json:"errors"`
	ElapsedMS   int64         `json:"elapsed_ms"`
	// TotalItems/Blocklisted/Owned are internal counters for job result summaries.
	TotalItems  int `json:"-"`
	Blocklisted int `json:"-"`
	Owned       int `json:"-"`
}

// Engine runs multi-indexer searches.
type Engine struct {
	DB  *store.DB
	Cfg *config.Settings
	// Timeout overrides the per-indexer timeout (tests).
	Timeout time.Duration
}

// NewEngine builds an engine.
func NewEngine(db *store.DB, cfg *config.Settings) *Engine {
	return &Engine{DB: db, Cfg: cfg}
}

type indexerMeta struct {
	ix       indexers.Indexer
	row      store.Indexer
	priority int
	gated    bool
	gateMsg  string
}

func defaultAllowedFormats() []string {
	return []string{"epub", "pdf", "mobi", "azw3", "azw"}
}

type engineSettings struct {
	allowed       []string
	recallGate    float64
	minScore      float64
	autoMax       int
	interLimit    int
	allowZlibAuto bool
	timeout       time.Duration
	preferred     string
}

func (e *Engine) loadSettings(ctx context.Context) engineSettings {
	s := engineSettings{
		allowed:       defaultAllowedFormats(),
		recallGate:    0.75,
		minScore:      0.1,
		autoMax:       3,
		interLimit:    25,
		allowZlibAuto: false,
		timeout:       20 * time.Second,
		preferred:     "epub",
	}
	if e.DB != nil {
		s.allowed = e.DB.SettingStringList(ctx, "search.allowed_formats", s.allowed)
		if len(s.allowed) == 0 {
			s.allowed = defaultAllowedFormats()
		}
		s.recallGate = e.DB.SettingFloat(ctx, "search.recall_gate", s.recallGate)
		s.minScore = e.DB.SettingFloat(ctx, "search.min_score", s.minScore)
		s.autoMax = e.DB.SettingInt(ctx, "search.automatic_max_per_series", s.autoMax)
		s.interLimit = e.DB.SettingInt(ctx, "search.interactive_default_limit", s.interLimit)
		s.allowZlibAuto = e.DB.SettingBool(ctx, "search.allow_zlib_phone_automatic", false)
		to := e.DB.SettingInt(ctx, "indexer.request_timeout_seconds", 20)
		if to > 0 {
			s.timeout = time.Duration(to) * time.Second
		}
		s.preferred = e.DB.SettingString(ctx, "import.preferred_format", s.preferred)
	}
	if e.Timeout > 0 {
		s.timeout = e.Timeout
	}
	if s.autoMax <= 0 {
		s.autoMax = 3
	}
	if s.interLimit <= 0 {
		s.interLimit = 25
	}
	return s
}

func nonEmpty(vals ...string) string {
	for _, v := range vals {
		if strings.TrimSpace(v) != "" {
			return strings.TrimSpace(v)
		}
	}
	return ""
}

// Search executes a multi-indexer search.
func (e *Engine) Search(ctx context.Context, req Request) (Result, error) {
	start := time.Now()
	res := Result{Releases: []Hit{}, SourcesUsed: []string{}, Errors: []SearchError{}}
	if req.Mode == "" {
		req.Mode = ModeAutomatic
	}
	interactive := req.Mode == ModeInteractive
	st := e.loadSettings(ctx)

	// Resolve the target Want and scope objects.
	var book *store.Book
	var series *store.Series
	if req.BookID != nil && e.DB != nil {
		b, err := e.DB.GetBook(ctx, *req.BookID)
		if err != nil {
			return res, err
		}
		book = b
	}
	if req.SeriesID != nil && e.DB != nil {
		s, err := e.DB.GetSeries(ctx, *req.SeriesID)
		if err != nil {
			return res, err
		}
		series = s
	}
	want := Want{
		Title:           nonEmpty(req.Query, req.Title),
		Author:          nonEmpty(req.Author),
		Series:          nonEmpty(req.Series),
		Num:             nonEmpty(req.Num),
		Year:            req.Year,
		PreferredFormat: nonEmpty(req.PreferredFormat, st.preferred),
	}
	if book != nil {
		if want.Title == "" {
			want.Title = book.Title
		}
		if want.Author == "" {
			want.Author = book.Author
		}
		if want.Num == "" {
			want.Num = book.SeriesIndexRaw
		}
		if want.Year == 0 && book.Year != nil {
			want.Year = int(*book.Year)
		}
		if want.Series == "" && book.Series != "" {
			want.Series = book.Series
		}
	}
	if series != nil {
		if want.Title == "" {
			want.Title = series.Name
		}
		if want.Author == "" {
			want.Author = series.Author
		}
		if want.Series == "" {
			want.Series = series.Name
		}
	}
	if want.Title == "" {
		want.Title = nonEmpty(req.Series)
	}

	metas, buildErrs := e.buildIndexers(ctx, req, interactive, st.allowZlibAuto)
	res.Errors = append(res.Errors, buildErrs...)

	// Query text: single query or watch multi-queries.
	qlist := []string{}
	if len(req.Queries) > 0 {
		for _, q := range req.Queries {
			if strings.TrimSpace(q) != "" {
				qlist = append(qlist, strings.TrimSpace(q))
			}
		}
	}
	if len(qlist) == 0 {
		qtext := nonEmpty(req.Query, req.Title, want.Title, req.Series)
		qlist = []string{qtext}
	}

	type fanResult struct {
		idx      int
		releases []indexers.Release
		err      error
	}
	results := make([]fanResult, len(metas))
	var wg sync.WaitGroup
	for i := range metas {
		meta := metas[i]
		wg.Add(1)
		go func(idx int, m indexerMeta) {
			defer wg.Done()
			cctx, cancel := context.WithTimeout(ctx, st.timeout)
			defer cancel()
			seen := map[string]bool{}
			all := []indexers.Release{}
			var lastErr error
			anyOK := false
			for _, qq := range qlist {
				if cctx.Err() != nil {
					lastErr = cctx.Err()
					break
				}
				q := indexers.Query{
					Query:       qq,
					Title:       nonEmpty(req.Title, want.Title),
					Author:      nonEmpty(req.Author, want.Author),
					Categories:  req.Categories,
					Limit:       req.Limit,
					Interactive: interactive,
				}
				rows, err := m.ix.Search(cctx, q)
				if err != nil {
					lastErr = err
					continue
				}
				anyOK = true
				for _, r := range rows {
					k := strings.ToLower(nonEmpty(r.InfoHash, r.MD5, r.GUID, r.Title))
					if k != "" && seen[k] {
						continue
					}
					if k != "" {
						seen[k] = true
					}
					all = append(all, r)
				}
			}
			var outErr error
			if !anyOK && lastErr != nil {
				outErr = lastErr
			}
			results[idx] = fanResult{idx: idx, releases: all, err: outErr}
		}(i, meta)
	}
	wg.Wait()

	// Collect releases + sources/errors in meta order.
	type entry struct {
		rel    indexers.Release
		meta   indexerMeta
		alsoOn []string
	}
	entries := []entry{}
	for i, m := range metas {
		r := results[i]
		if r.err != nil {
			res.Errors = append(res.Errors, SearchError{
				Indexer:   m.ix.Name(),
				IndexerID: indexers.IDOf(m.ix),
				Message:   indexers.ScrubSecret(r.err.Error(), m.row.APIKey),
			})
			continue
		}
		res.SourcesUsed = append(res.SourcesUsed, m.ix.Name())
		res.TotalItems += len(r.releases)
		for _, rel := range r.releases {
			entries = append(entries, entry{rel: rel, meta: m})
		}
	}

	// Dedupe across indexers preferring higher priority (lower number).
	sort.SliceStable(entries, func(i, j int) bool {
		pi, pj := entries[i].meta.priority, entries[j].meta.priority
		if pi != pj {
			return pi < pj
		}
		return false
	})
	deduped := []entry{}
	byRelease := map[string]int{}
	byIndexerGUID := map[string]int{}
	for _, en := range entries {
		primary := strings.ToLower(strings.TrimSpace(nonEmpty(en.rel.InfoHash, en.rel.MD5, en.rel.GUID)))
		ig := fmt.Sprintf("%d:%s", en.rel.IndexerID, strings.ToLower(strings.TrimSpace(en.rel.GUID)))
		hitIdx := -1
		if primary != "" {
			if idx, ok := byRelease[primary]; ok {
				hitIdx = idx
			}
		}
		if hitIdx < 0 && en.rel.GUID != "" {
			if idx, ok := byIndexerGUID[ig]; ok {
				hitIdx = idx
			}
		}
		if hitIdx >= 0 {
			existing := &deduped[hitIdx]
			if existing.rel.Indexer != en.rel.Indexer && !containsFold(existing.alsoOn, en.rel.Indexer) {
				existing.alsoOn = append(existing.alsoOn, en.rel.Indexer)
				if existing.rel.Attrs == nil {
					existing.rel.Attrs = map[string]string{}
				}
				existing.rel.Attrs["also_on"] = strings.Join(existing.alsoOn, ",")
			}
			continue
		}
		idx := len(deduped)
		deduped = append(deduped, en)
		if primary != "" {
			byRelease[primary] = idx
		}
		if en.rel.GUID != "" {
			byIndexerGUID[ig] = idx
		}
	}

	// Load owned + blocklist context once.
	owned := e.loadOwnedSets(ctx, req)
	blockHashes, blockTitles := e.loadBlocklist(ctx)

	// Score + decide.
	hits := []Hit{}
	matchSet := map[string]bool{}
	for _, m := range req.MatchTokens {
		if strings.TrimSpace(m) != "" {
			matchSet[strings.TrimSpace(m)] = true
		}
	}
	for _, en := range deduped {
		rel := en.rel
		if !interactive && len(matchSet) > 0 {
			if !intersects(queue.Tokens(rel.Title), matchSet) {
				continue
			}
		}
		score, recall, precision, ok := Score(rel, want, st.allowed)
		if !ok {
			continue
		}
		phoneGated := en.meta.gated
		dec := Decide(rel, score, recall, precision, DecisionContext{
			OwnedSets:       owned,
			BlocklistHashes: blockHashes,
			BlocklistTitle: func(tn string) bool {
				return blockTitleMatch(blockTitles, req.BookID, tn)
			},
			AllowedFormats: st.allowed,
			RecallGate:     st.recallGate,
			MinScore:       st.minScore,
			Automatic:      !interactive,
			PhoneGated:     phoneGated,
			BookID:         req.BookID,
		})
		if dec.Blocklisted {
			res.Blocklisted++
		}
		if dec.Owned {
			res.Owned++
		}
		if !interactive && !dec.CanGrab {
			continue
		}
		hits = append(hits, Hit{
			Release: rel, Score: score, Recall: recall, Precision: precision,
			Decision: dec, AlsoOn: en.alsoOn,
		})
	}

	sort.SliceStable(hits, func(i, j int) bool {
		if hits[i].Score != hits[j].Score {
			return hits[i].Score > hits[j].Score
		}
		if hits[i].Recall != hits[j].Recall {
			return hits[i].Recall > hits[j].Recall
		}
		gi := strings.ToLower(hits[i].Release.GUID)
		gj := strings.ToLower(hits[j].Release.GUID)
		return gi < gj
	})

	if !interactive {
		hits = collapseVolumes(hits)
		if len(hits) > st.autoMax {
			hits = hits[:st.autoMax]
		}
	}
	limit := req.Limit
	if limit <= 0 {
		if interactive {
			limit = st.interLimit
		} else {
			limit = st.autoMax
		}
	}
	if len(hits) > limit {
		hits = hits[:limit]
	}
	res.Releases = hits
	res.ElapsedMS = time.Since(start).Milliseconds()
	return res, nil
}

func intersects(a, b map[string]bool) bool {
	for k := range a {
		if b[k] {
			return true
		}
	}
	return false
}

func collapseVolumes(hits []Hit) []Hit {
	picked := []Hit{}
	seenSets := [][]string{}
	for _, h := range hits {
		ct := queue.Tokens(h.Release.Title)
		same := false
		for _, s := range seenSets {
			set := map[string]bool{}
			for _, t := range s {
				set[t] = true
			}
			inter := 0
			union := map[string]bool{}
			for k := range ct {
				union[k] = true
				if set[k] {
					inter++
				}
			}
			for k := range set {
				union[k] = true
			}
			ul := len(union)
			if ul < 1 {
				ul = 1
			}
			if float64(inter)/float64(ul) >= 0.5 {
				same = true
				break
			}
		}
		if same {
			continue
		}
		picked = append(picked, h)
		keys := make([]string, 0, len(ct))
		for k := range ct {
			keys = append(keys, k)
		}
		seenSets = append(seenSets, keys)
	}
	return picked
}

func (e *Engine) loadOwnedSets(ctx context.Context, req Request) []map[string]bool {
	out := []map[string]bool{}
	if e.DB == nil {
		return out
	}
	var items []store.QueueItem
	if req.SeriesID != nil {
		items, _, _ = e.DB.ListQueue(ctx, store.QueueFilter{SeriesID: req.SeriesID, Limit: 100000})
	} else {
		items, _, _ = e.DB.ListQueue(ctx, store.QueueFilter{Limit: 100000})
	}
	for _, q := range items {
		if q.Status == "cancelled" {
			continue
		}
		if t := queue.Tokens(q.Title); len(t) > 0 {
			out = append(out, t)
		}
	}
	hasFile := true
	var books []store.Book
	if req.SeriesID != nil {
		books, _, _ = e.DB.ListBooks(ctx, store.BookFilter{SeriesID: req.SeriesID, HasFile: &hasFile, Limit: 100000})
	} else {
		books, _, _ = e.DB.ListBooks(ctx, store.BookFilter{HasFile: &hasFile, Limit: 100000})
	}
	for _, b := range books {
		if t := queue.Tokens(b.Title); len(t) > 0 {
			out = append(out, t)
		}
	}
	return out
}

type blockTitleEntry struct {
	bookID *int64
	norm   string
}

func (e *Engine) loadBlocklist(ctx context.Context) (map[string]bool, []blockTitleEntry) {
	hashes := map[string]bool{}
	titles := []blockTitleEntry{}
	if e.DB == nil {
		return hashes, titles
	}
	rows, _, err := e.DB.BlocklistList(ctx, store.BlocklistFilter{Limit: 100000})
	if err != nil {
		return hashes, titles
	}
	for _, b := range rows {
		if h := strings.ToLower(strings.TrimSpace(b.Hash)); h != "" {
			hashes[h] = true
		}
		if b.TitleNorm != "" {
			titles = append(titles, blockTitleEntry{bookID: b.BookID, norm: b.TitleNorm})
		}
	}
	return hashes, titles
}

func blockTitleMatch(titles []blockTitleEntry, bookID *int64, norm string) bool {
	if norm == "" {
		return false
	}
	for _, t := range titles {
		if t.norm != norm {
			continue
		}
		if t.bookID == nil {
			return true
		}
		if bookID != nil && *t.bookID == *bookID {
			return true
		}
	}
	return false
}

func (e *Engine) buildIndexers(ctx context.Context, req Request, interactive, allowZlibAuto bool) ([]indexerMeta, []SearchError) {
	out := []indexerMeta{}
	errs := []SearchError{}
	addRow := func(row *store.Indexer) {
		if row == nil || !row.Enabled {
			return
		}
		if row.Kind == "zlib_phone" {
			if !interactive && !allowZlibAuto {
				return
			}
			// gate check
		}
		ix, err := indexers.BuildWithDB(row, e.Cfg, e.DB)
		if err != nil {
			errs = append(errs, SearchError{Indexer: row.Name, IndexerID: row.ID, Message: err.Error()})
			return
		}
		meta := indexerMeta{ix: ix, row: *row, priority: row.Priority}
		if gater, ok := ix.(indexers.Gater); ok {
			g := gater.Gate(ctx)
			if !g.OK {
				if !interactive {
					return // automatic excludes gated zlib
				}
				meta.gated = true
				meta.gateMsg = g.Reason
			}
		}
		out = append(out, meta)
	}
	if len(req.IndexerIDs) > 0 && e.DB != nil {
		for _, id := range req.IndexerIDs {
			row, err := e.DB.GetIndexer(ctx, id)
			if err != nil {
				errs = append(errs, SearchError{IndexerID: id, Message: "indexer not found"})
				continue
			}
			addRow(row)
		}
		return out, errs
	}
	if e.DB == nil {
		return out, errs
	}
	use := func(r *store.Indexer) bool {
		if interactive {
			return r.EnableInteractiveSearch
		}
		return r.EnableAutomaticSearch
	}
	adapters, err := indexers.Enabled(ctx, e.DB, e.Cfg, use)
	if err != nil {
		return out, append(errs, SearchError{Message: err.Error()})
	}
	for _, ix := range adapters {
		id := indexers.IDOf(ix)
		row, err := e.DB.GetIndexer(ctx, id)
		if err != nil {
			continue
		}
		if row.Kind == "zlib_phone" {
			if !interactive && !allowZlibAuto {
				continue
			}
		}
		meta := indexerMeta{ix: ix, row: *row, priority: row.Priority}
		if gater, ok := ix.(indexers.Gater); ok {
			g := gater.Gate(ctx)
			if !g.OK {
				if !interactive {
					continue
				}
				meta.gated = true
				meta.gateMsg = g.Reason
			}
		}
		out = append(out, meta)
	}
	return out, errs
}
