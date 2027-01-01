package jobs

import (
	"context"
	"fmt"
	"math"
	"strconv"
	"strings"

	"github.com/Cameron356/librarry/internal/config"
	"github.com/Cameron356/librarry/internal/hardcover"
	"github.com/Cameron356/librarry/internal/notify"
	"github.com/Cameron356/librarry/internal/store"
)

// maxInstallmentPosition is the upper bound for a plausible numbered
// installment; Hardcover rows beyond this are community-data artifacts.
const maxInstallmentPosition = 1000

// refreshOutcome is the result of refreshing one series' metadata.
type refreshOutcome struct {
	Provider   string // "hardcover" | "none"
	BooksAdded int
	NewVolumes int // non-bundle Hardcover volumes not in the DB title set
	Bundles    int
	Skipped    int // unnumbered/out-of-range/position-colliding Hardcover rows
	Completed  bool
	Hardcover  int64
	Series     *store.Series
}

func activeCfg(d *Deps) *config.Settings {
	if d != nil && d.Cfg != nil {
		return d.Cfg
	}
	return config.GetSettings()
}

func ownedTitlesForSeries(ctx context.Context, d *Deps, seriesID int64) []string {
	if seriesID <= 0 {
		return nil
	}
	books, _, err := d.DB.ListBooks(ctx, store.BookFilter{SeriesID: &seriesID, Limit: 100000})
	if err != nil {
		return nil
	}
	out := make([]string, 0, len(books))
	for _, b := range books {
		out = append(out, b.Title)
	}
	return out
}

// ownedPositionsForSeries returns the series positions of books that have a
// verified file on disk. Only verified owned books block a Hardcover candidate
// slot (a wanted/missing placeholder should never suppress the real volume).
func ownedPositionsForSeries(ctx context.Context, d *Deps, seriesID int64) []float64 {
	if seriesID <= 0 {
		return nil
	}
	hasFile := true
	books, _, err := d.DB.ListBooks(ctx, store.BookFilter{SeriesID: &seriesID, HasFile: &hasFile, Limit: 100000})
	if err != nil {
		return nil
	}
	out := make([]float64, 0, len(books))
	for _, b := range books {
		pos := 0.0
		if b.SeriesIndex != nil {
			pos = *b.SeriesIndex
		} else if raw := strings.TrimSpace(b.SeriesIndexRaw); raw != "" {
			if f, perr := strconv.ParseFloat(raw, 64); perr == nil {
				pos = f
			}
		}
		if pos > 0 {
			out = append(out, pos)
		}
	}
	return out
}

// isInstallmentPosition reports whether a Hardcover position looks like a real
// numbered installment: positive, bounded, and not colliding with an owned
// book's position (box-set/edition artifacts reuse an owned slot, e.g. a
// "Horrendous Heap" bundle at position 1 when book 1 is already owned).
func isInstallmentPosition(pos float64, ownedPositions []float64) bool {
	if math.IsNaN(pos) || math.IsInf(pos, 0) || pos <= 0 || pos > maxInstallmentPosition {
		return false
	}
	for _, owned := range ownedPositions {
		if math.Abs(pos-owned) <= 0.001 {
			return false
		}
	}
	return true
}

func findHardcoverSeries(ctx context.Context, c *hardcover.Client, name string) (*hardcover.SeriesHit, error) {
	hits, err := c.SearchSeries(ctx, name)
	if err != nil {
		return nil, err
	}
	want := store.NormName(name)
	for i := range hits {
		if store.NormName(hits[i].Name) == want {
			return &hits[i], nil
		}
	}
	return nil, nil
}

// refreshSeriesOne refreshes one series from Hardcover when a token is
// configured. Hardcover failures (or a missing token) fall back to the existing
// behaviour: only last_refreshed_at is updated. It never returns an error for a
// metadata/network failure so grabs and imports are never blocked.
func refreshSeriesOne(ctx context.Context, d *Deps, s *store.Series, l *Logger) refreshOutcome {
	out := refreshOutcome{Provider: "none", Series: s}
	now := store.Now()
	cfg := activeCfg(d)
	client := hardcover.New(cfg)
	if !client.Enabled() {
		t := now
		s.LastRefreshedAt = &t
		if err := d.DB.UpdateSeries(ctx, s); err != nil {
			l.Logf("series %q update failed: %v", s.Name, err)
		}
		return out
	}

	hid := int64(0)
	if s.HardcoverID != nil && *s.HardcoverID > 0 {
		hid = *s.HardcoverID
	} else {
		hit, err := findHardcoverSeries(ctx, client, s.Name)
		if err != nil {
			l.Logf("hardcover search failed for %q: %s (falling back)", s.Name, truncateStr(err.Error(), 160))
			t := now
			s.LastRefreshedAt = &t
			_ = d.DB.UpdateSeries(ctx, s)
			return out
		}
		if hit == nil {
			l.Logf("hardcover: no series match for %q (falling back)", s.Name)
			t := now
			s.LastRefreshedAt = &t
			_ = d.DB.UpdateSeries(ctx, s)
			return out
		}
		hid = hit.ID
	}
	fetched, err := client.GetSeries(ctx, hid)
	if err != nil {
		l.Logf("hardcover series %d failed for %q: %s (falling back)", hid, s.Name, truncateStr(err.Error(), 160))
		t := now
		s.LastRefreshedAt = &t
		_ = d.DB.UpdateSeries(ctx, s)
		return out
	}
	if hid > 0 {
		s.HardcoverID = &hid
		if s.MetaRef == "" {
			s.MetaRef = fmt.Sprintf("hc:%d", hid)
		}
		out.Hardcover = hid
	}
	s.IsCompleted = fetched.IsCompleted
	if fetched.IsCompleted {
		s.Status = "ended"
	}
	out.Completed = fetched.IsCompleted

	owned := ownedTitlesForSeries(ctx, d, s.ID)
	diff := hardcover.DiffVolumes(fetched.Volumes, owned, s.Name)
	ownedPositions := ownedPositionsForSeries(ctx, d, s.ID)
	eligible := make([]hardcover.Volume, 0, len(diff.New))
	for _, v := range diff.New {
		title := strings.TrimSpace(v.Title)
		if !isInstallmentPosition(v.Position, ownedPositions) {
			out.Skipped++
			l.Logf("hardcover: skip non-installment volume %q (pos %s) for %q",
				title, hardcover.FormatPosition(v.Position), s.Name)
			continue
		}
		eligible = append(eligible, v)
	}
	out.NewVolumes = len(eligible)
	out.Bundles = len(diff.Bundles)

	for _, v := range eligible {
		if ctx.Err() != nil {
			break
		}
		title := strings.TrimSpace(v.Title)
		if title == "" {
			continue
		}
		raw := hardcover.FormatPosition(v.Position)
		nb := &store.Book{
			Title:          title,
			SeriesIndexRaw: raw,
			Author:         s.Author,
			Monitored:      true,
			Status:         "wanted",
			Sources:        []string{"hardcover"},
		}
		if s.ID > 0 {
			sid := s.ID
			// Cheap duplicate guard: never re-create a book whose normalised
			// title already exists for the series, regardless of status.
			if existing, berr := d.DB.BookBySeriesTitle(ctx, &sid, store.TitleNorm(title)); berr == nil && existing != nil {
				l.Logf("hardcover: skip duplicate title %q for %q (existing id=%d status=%s)", title, s.Name, existing.ID, existing.Status)
				continue
			}
			nb.SeriesID = &sid
			nb.Series = s.Name
		}
		if raw != "" {
			if f, perr := strconv.ParseFloat(raw, 64); perr == nil {
				nb.SeriesIndex = &f
			}
		}
		if err := d.DB.CreateBook(ctx, nb); err != nil {
			l.Logf("hardcover: create book %q for %q failed: %v", title, s.Name, err)
			continue
		}
		out.BooksAdded++
		l.Logf("hardcover: added wanted volume %q (pos %s) to %q", title, raw, s.Name)
	}

	maxPos := hardcover.MaxVolumePosition(fetched.Volumes, s.Name)
	if maxPos > 0 && (s.LastNum == nil || int64(maxPos) > *s.LastNum) {
		n := int64(maxPos)
		s.LastNum = &n
	}
	t := now
	s.LastRefreshedAt = &t
	if err := d.DB.UpdateSeries(ctx, s); err != nil {
		l.Logf("series %q update failed: %v", s.Name, err)
	}
	out.Provider = "hardcover"
	l.Logf("hardcover: refreshed %q id=%d books_added=%d new_volumes=%d bundles_skipped=%d non_installments_skipped=%d completed=%v",
		s.Name, hid, out.BooksAdded, out.NewVolumes, out.Bundles, out.Skipped, out.Completed)
	return out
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
		// Bulk refresh only touches monitored series; unmonitored series would
		// otherwise get wanted editions created by metadata refresh.
		mon := true
		list, _, err := d.DB.ListSeries(ctx, store.SeriesFilter{Monitored: &mon, Limit: 100000})
		if err != nil {
			return nil, err
		}
		series = list
	}
	refreshed, booksAdded, newVolumes, bundles, skipped, completed, hcCount := 0, 0, 0, 0, 0, 0, 0
	for i := range series {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		s := series[i]
		// Preserve existing no-provider compatibility: always stamp refresh time.
		if s.LastRefreshedAt == nil {
			s.LastRefreshedAt = &now
		}
		out := refreshSeriesOne(ctx, d, &s, l)
		refreshed++
		booksAdded += out.BooksAdded
		newVolumes += out.NewVolumes
		bundles += out.Bundles
		skipped += out.Skipped
		if out.Completed {
			completed++
		}
		if out.Provider == "hardcover" {
			hcCount++
			// Update the slice copy so later loops see fresh state.
			series[i] = *out.Series
		}
	}
	provider := "none"
	if hcCount > 0 {
		provider = "hardcover"
	}
	l.Logf("refreshed %d series (provider %s, books_added=%d, new_volumes=%d, bundles=%d, non_installments_skipped=%d)",
		refreshed, provider, booksAdded, newVolumes, bundles, skipped)
	return map[string]any{
		"series_refreshed":         refreshed,
		"books_added":              booksAdded,
		"provider":                 provider,
		"new_volumes":              newVolumes,
		"bundles_skipped":          bundles,
		"non_installments_skipped": skipped,
		"is_completed":             completed,
	}, nil
}

// ---- NewReleases ----

func seriesHasWantedBooks(ctx context.Context, d *Deps, seriesID int64) bool {
	if seriesID <= 0 {
		return false
	}
	books, _, err := d.DB.ListBooks(ctx, store.BookFilter{SeriesID: &seriesID, Limit: 100000})
	if err != nil {
		return false
	}
	for _, b := range books {
		if !b.Monitored {
			continue
		}
		if b.Status == "wanted" || b.Status == "missing" {
			return true
		}
	}
	return false
}

func handleNewReleases(ctx context.Context, j *store.Job, d *Deps, l *Logger) (any, error) {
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

	refreshed, booksAdded, newVolumes, bundles, skipped, completed, hcCount := 0, 0, 0, 0, 0, 0, 0
	toSearch := []store.Series{}
	for i := range series {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		s := series[i]
		out := refreshSeriesOne(ctx, d, &s, l)
		refreshed++
		booksAdded += out.BooksAdded
		bundles += out.Bundles
		skipped += out.Skipped
		if out.Provider == "hardcover" {
			hcCount++
		}
		if out.Completed {
			completed++
			// Respect is_completed: a finished series never surfaces or
			// auto-grabs "new" volumes.
			l.Logf("newreleases: series %q is_completed; skipping new-release search", s.Name)
			continue
		}
		newVolumes += out.NewVolumes
		if out.NewVolumes > 0 || seriesHasWantedBooks(ctx, d, s.ID) {
			toSearch = append(toSearch, *out.Series)
		}
	}
	provider := "none"
	if hcCount > 0 {
		provider = "hardcover"
	}

	stats := &engineScanStats{IndexersUsed: []string{}}
	if len(toSearch) > 0 {
		res, serr := scanSeriesWithEngine(ctx, j, d, l, toSearch, engineScanOptions{
			Grab: grab, Limit: limit, Query: query, MaxPerSeries: 3,
		})
		if serr != nil {
			return nil, serr
		}
		stats = res
	}
	l.Logf("newreleases: refreshed=%d books_added=%d new_volumes=%d searched_series=%d queued=%d grabbed=%d imported=%d",
		refreshed, booksAdded, newVolumes, len(toSearch), stats.Queued, stats.Grabbed, stats.Imported)
	return map[string]any{
		"series_scanned":           refreshed,
		"series_refreshed":         refreshed,
		"books_added":              booksAdded,
		"new_volumes":              newVolumes,
		"bundles_skipped":          bundles,
		"non_installments_skipped": skipped,
		"is_completed":             completed,
		"provider":                 provider,
		"searched_series":          len(toSearch),
		"candidates":               stats.Candidates,
		"queued":                   stats.Queued,
		"grabbed":                  stats.Grabbed,
		"imported":                 stats.Imported,
		"errors":                   stats.Errors,
		"indexers_used":            stats.IndexersUsed,
		"blocklisted":              stats.Blocklisted,
	}, nil
}

// ---- notifications helper ----

func dispatcherFor(d *Deps) *notify.Dispatcher {
	disp := notify.New(d.DB, d.HTTPClient)
	disp.Log = d.Log
	if d.Now != nil {
		disp.Now = d.Now
	}
	return disp
}

// dispatchNotify logs and sends an event; delivery failures never fail a job.
func dispatchNotify(ctx context.Context, d *Deps, event, title, message string, data map[string]any) {
	if d == nil || d.DB == nil {
		return
	}
	if err := dispatcherFor(d).Dispatch(ctx, event, title, message, data); err != nil {
		if d.Log != nil {
			d.Log.Warn("notification delivery failed", "event", event, "err", err)
		}
	}
}
