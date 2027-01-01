package jobs

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/Cameron356/librarry/internal/config"
	"github.com/Cameron356/librarry/internal/grab"
	"github.com/Cameron356/librarry/internal/indexers"
	"github.com/Cameron356/librarry/internal/search"
	"github.com/Cameron356/librarry/internal/store"
)

type engineScanOptions struct {
	Grab         bool
	Limit        int
	NewOnly      bool
	Query        string
	MaxPerSeries int
}

type engineScanStats struct {
	SeriesScanned int
	Candidates    int
	Queued        int
	Imported      int
	Errors        int
	NewVolumes    int
	SkippedSeen   int
	Blocklisted   int
	RSSItems      int
	IndexerErrors int
	Grabbed       int
	IndexersUsed  []string
}

func queueStatusOf(qi *store.QueueItem) string {
	if qi == nil {
		return ""
	}
	return qi.Status
}

func seriesQueries(s *store.Series, override string) []string {
	out := []string{}
	seen := map[string]bool{}
	add := func(q string) {
		q = strings.TrimSpace(strings.Join(strings.Fields(q), " "))
		if q == "" || seen[strings.ToLower(q)] {
			return
		}
		seen[strings.ToLower(q)] = true
		out = append(out, q)
	}
	if strings.TrimSpace(override) != "" {
		add(override)
	}
	if strings.TrimSpace(s.Query) != "" {
		add(s.Query)
	}
	series := strings.TrimSpace(s.Name)
	author := config.NormalizeAuthor(s.Author)
	surname := ""
	if author != "" && author != "Unknown Author" {
		f := strings.Fields(author)
		if len(f) > 0 {
			surname = strings.ToLower(f[len(f)-1])
		}
	}
	if surname != "" && series != "" {
		add(series + " " + surname)
	}
	if author != "" && author != "Unknown Author" && series != "" {
		add(series + " " + author)
	}
	if series != "" {
		add(series)
	}
	return out
}

func loadSeenSearchTitles(ctx context.Context, d *store.DB, s *store.Series, since string) map[string]bool {
	out := map[string]bool{}
	f := store.HistoryFilter{EventType: "search", Since: since, Limit: 100000}
	if s.ID > 0 {
		sid := s.ID
		f.SeriesID = &sid
	}
	rows, _, err := d.ListHistory(ctx, f)
	if err != nil {
		return out
	}
	for _, h := range rows {
		if s.ID > 0 && h.SeriesID != nil && *h.SeriesID != s.ID {
			continue
		}
		if s.ID == 0 && h.Series != s.Name {
			continue
		}
		if tn := store.TitleNorm(h.Title); tn != "" {
			out[tn] = true
		}
	}
	return out
}

func releasePickSnapshot(hit search.Hit) map[string]any {
	rel := hit.Release
	cats := rel.Categories
	if cats == nil {
		cats = []int{}
	}
	reasons := hit.Decision.RejectReasons
	if reasons == nil {
		reasons = []string{}
	}
	return map[string]any{
		"indexer_id":     rel.IndexerID,
		"indexer":        rel.Indexer,
		"kind":           rel.Kind,
		"protocol":       rel.Protocol,
		"guid":           rel.GUID,
		"title":          rel.Title,
		"author":         rel.Author,
		"year":           rel.Year,
		"format":         rel.Format,
		"ext":            rel.Format,
		"lang":           rel.Language,
		"size_bytes":     rel.SizeBytes,
		"md5":            rel.MD5,
		"infohash":       rel.InfoHash,
		"magnet_url":     rel.MagnetURL,
		"info_url":       rel.InfoURL,
		"categories":     cats,
		"score":          hit.Score,
		"recall":         hit.Recall,
		"precision":      hit.Precision,
		"reject_reasons": reasons,
		"also_on":        hit.AlsoOn,
	}
}

func candidateSummaries(hits []search.Hit, limit int) []map[string]any {
	out := []map[string]any{}
	for i, h := range hits {
		if limit > 0 && i >= limit {
			break
		}
		rel := h.Release
		out = append(out, map[string]any{
			"md5": rel.MD5, "infohash": rel.InfoHash, "guid": rel.GUID,
			"title": rel.Title, "author": rel.Author, "year": rel.Year,
			"lang": rel.Language, "ext": rel.Format, "size_bytes": rel.SizeBytes,
			"indexer": rel.Indexer, "indexer_id": rel.IndexerID,
			"score": h.Score, "recall": h.Recall, "precision": h.Precision,
		})
	}
	return out
}

func scanSeriesWithEngine(ctx context.Context, j *store.Job, d *Deps, l *Logger, series []store.Series, opts engineScanOptions) (*engineScanStats, error) {
	stats := &engineScanStats{IndexersUsed: []string{}}
	eng := search.NewEngine(d.DB, d.Cfg)
	indexerSet := map[string]bool{}
	windowDays := 60
	if d.DB != nil {
		windowDays = d.DB.SettingInt(ctx, "search.dedupe_window_days", 60)
	}
	if windowDays <= 0 {
		windowDays = 60
	}
	since := time.Now().UTC().Add(-time.Duration(windowDays) * 24 * time.Hour).Format(store.TimeFormat)

	for si := range series {
		if ctx.Err() != nil {
			return stats, ctx.Err()
		}
		if opts.Limit > 0 && stats.Queued >= opts.Limit {
			break
		}
		s := series[si]
		stats.SeriesScanned++
		if opts.NewOnly && s.LastNum == nil {
			l.Logf("rss: series %q has no last_num; skipping new-volume detection", s.Name)
			continue
		}
		queries := seriesQueries(&s, opts.Query)
		req := search.Request{
			Author:      s.Author,
			Series:      s.Name,
			Queries:     queries,
			MatchTokens: s.Match,
			Mode:        search.ModeAutomatic,
		}
		if s.ID > 0 {
			sid := s.ID
			req.SeriesID = &sid
		} else if s.BookID != nil {
			req.BookID = s.BookID
		} else if j != nil && j.BookID != nil {
			req.BookID = j.BookID
		}
		res, err := eng.Search(ctx, req)
		if err != nil {
			return stats, err
		}
		stats.IndexerErrors += len(res.Errors)
		stats.Errors += len(res.Errors)
		for _, e := range res.Errors {
			l.Logf("indexer %s error: %s", e.Indexer, e.Message)
		}
		for _, src := range res.SourcesUsed {
			if !indexerSet[src] {
				indexerSet[src] = true
				stats.IndexersUsed = append(stats.IndexersUsed, src)
			}
		}
		stats.RSSItems += res.TotalItems
		stats.Blocklisted += res.Blocklisted
		if opts.NewOnly {
			// Candidates filtered by the engine's owned set (e.g. an active
			// pending queue row from a previous run) count as already seen.
			stats.NewVolumes += res.Owned
			stats.SkippedSeen += res.Owned
		}
		stats.Candidates += len(res.Releases)

		seenTitles := map[string]bool{}
		if opts.NewOnly {
			seenTitles = loadSeenSearchTitles(ctx, d.DB, &s, since)
		}
		nextNum := nextVolumeNumber(ctx, d.DB, &s)
		summaries := candidateSummaries(res.Releases, 20)
		queriesJSON, _ := json.Marshal(queries)

		for ci, hit := range res.Releases {
			if opts.Limit > 0 && stats.Queued >= opts.Limit {
				break
			}
			rel := hit.Release
			pt := indexers.ParseBookTitle(rel.Title)
			title := watchCleanTitle(firstNonEmptyStr(pt.Title, rel.Title))
			if title == "" {
				continue
			}
			if opts.NewOnly {
				stats.NewVolumes++
				if len(s.Match) > 0 && !watchIntersects(title, s.Match) {
					continue
				}
			}
			var book *store.Book
			titleNorm := store.TitleNorm(title)
			if s.ID > 0 {
				if b, berr := d.DB.BookBySeriesTitle(ctx, &s.ID, titleNorm); berr == nil {
					book = b
				}
			} else if s.BookID != nil {
				// Standalone book scope: bind every hit to the target book
				// rather than creating a duplicate standalone row.
				if b, berr := d.DB.GetBook(ctx, *s.BookID); berr == nil {
					book = b
				}
			}
			itemKey := s.Name + "|" + title
			var existing *store.QueueItem
			if q, qerr := d.DB.QueueByItemKey(ctx, itemKey); qerr == nil {
				existing = q
			}
			hash := strings.ToLower(firstNonEmptyStr(rel.MD5, rel.InfoHash, rel.GUID))
			downloadID := rel.GUID
			if downloadID == "" {
				downloadID = hash
			}

			if opts.NewOnly {
				idxID := rel.IndexerID
				seen, herr := d.DB.HistoryReleaseSeen(ctx, &idxID, downloadID, since)
				if herr == nil && seen {
					stats.SkippedSeen++
					continue
				}
				if seenTitles[titleNorm] {
					stats.SkippedSeen++
					continue
				}
				if existing != nil {
					switch existing.Status {
					case "pending", "queued", "searching", "downloading", "importing", "failed":
						stats.SkippedSeen++
						continue
					}
				}
				var bookID *int64
				if book != nil {
					bid := book.ID
					bookID = &bid
				}
				blocked, berr := d.DB.BlocklistMatch(ctx, bookID, hash, store.TitleNorm(search.CleanTitle(rel.Title)))
				if berr == nil && blocked {
					stats.Blocklisted++
					continue
				}
			} else if existing != nil {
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
			pickJSON, _ := json.Marshal(releasePickSnapshot(hit))
			candsJSON, _ := json.Marshal(summaries)
			if len(summaries) == 0 {
				candsJSON = []byte("[]")
			}
			qi := &store.QueueItem{
				BookID:       &book.ID,
				Series:       s.Name,
				Num:          num,
				Title:        title,
				Author:       s.Author,
				Query:        opts.Query,
				ItemKey:      itemKey,
				Status:       "pending",
				Source:       rel.Indexer,
				CandidateMD5: hash,
				Pick:         string(pickJSON),
				Queries:      string(queriesJSON),
				Candidates:   string(candsJSON),
			}
			if s.ID > 0 {
				sid := s.ID
				qi.SeriesID = &sid
			}
			if existing != nil {
				existing.Status = "pending"
				existing.Reason = ""
				existing.Source = rel.Indexer
				existing.CandidateMD5 = hash
				existing.Pick = string(pickJSON)
				existing.Queries = string(queriesJSON)
				existing.Candidates = string(candsJSON)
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
			seenTitles[titleNorm] = true

			histData, _ := json.Marshal(map[string]any{
				"origin":     "job",
				"job_id":     j.ID,
				"indexer_id": rel.IndexerID,
				"indexer":    rel.Indexer,
				"guid":       rel.GUID,
				"md5":        rel.MD5,
				"infohash":   rel.InfoHash,
				"title":      title,
				"title_norm": titleNorm,
				"queries":    queries,
				"candidates": len(res.Releases),
			})
			idxID := rel.IndexerID
			var sidPtr *int64
			if s.ID > 0 {
				sid := s.ID
				sidPtr = &sid
			}
			h := &store.History{
				BookID: qi.BookID, SeriesID: sidPtr, Series: s.Name, Title: title, Num: num,
				EventType: "search", Source: rel.Indexer, IndexerID: &idxID,
				DownloadID: downloadID, Data: string(histData),
			}
			if err := d.DB.CreateHistory(ctx, h); err != nil {
				l.Logf("create history failed: %v", err)
			}

			if opts.Grab {
				origin := "job:SearchMissing"
				if opts.NewOnly {
					origin = "job:RSSSync"
				}
				var seriesIDPtr *int64
				if s.ID > 0 {
					sid := s.ID
					seriesIDPtr = &sid
				}
				bookID := book.ID
				gi, dedup, gerr := grabEnv(d, l).Grab(ctx, grab.GrabRequest{
					IndexerID: rel.IndexerID,
					GUID:      rel.GUID,
					Title:     title,
					Author:    s.Author,
					Format:    rel.Format,
					Protocol:  rel.Protocol,
					InfoHash:  rel.InfoHash,
					MagnetURL: rel.MagnetURL,
					Series:    s.Name,
					Num:       num,
					Query:     opts.Query,
					SizeBytes: rel.SizeBytes,
					SeriesID:  seriesIDPtr,
					BookID:    &bookID,
					Origin:    origin,
				})
				if gerr != nil {
					if errors.Is(gerr, grab.ErrBlocklisted) {
						stats.Blocklisted++
						l.Logf("grab %s skipped: blocklisted", title)
					} else {
						stats.Errors++
						l.Logf("grab %s failed: %v", title, gerr)
						dispatchNotify(ctx, d, "failure", s.Name+" #"+num,
							fmt.Sprintf("grab failed for %s: %s", title, truncateStr(gerr.Error(), 180)),
							map[string]any{"series": s.Name, "num": num, "title": title, "reason": gerr.Error()})
					}
					continue
				}
				if dedup {
					continue
				}
				stats.Grabbed++
				dispatchNotify(ctx, d, "grab", s.Name+" #"+num,
					fmt.Sprintf("grabbed %s (%s #%s)", title, s.Name, num),
					map[string]any{"series": s.Name, "num": num, "title": title, "source": rel.Indexer,
						"status": queueStatusOf(gi)})
				if gi != nil && gi.Status == "completed" {
					stats.Imported++
					dispatchNotify(ctx, d, "import", s.Name+" #"+num,
						fmt.Sprintf("imported %s (%s #%s)", title, s.Name, num),
						map[string]any{"series": s.Name, "num": num, "title": title, "library_path": gi.LibraryPath})
				} else if gi != nil && gi.Status == "failed" {
					dispatchNotify(ctx, d, "failure", s.Name+" #"+num,
						fmt.Sprintf("import failed for %s: %s", title, truncateStr(gi.Reason, 180)),
						map[string]any{"series": s.Name, "num": num, "title": title, "reason": gi.Reason})
				}
				if opts.NewOnly && s.ID > 0 {
					n := int64(nextNum + ci)
					s.LastNum = &n
					if uerr := d.DB.UpdateSeries(ctx, &s); uerr != nil {
						l.Logf("bump last_num failed: %v", uerr)
					}
				}
			}
		}
		l.Logf("scanned series %q: candidates=%d", s.Name, len(res.Releases))
	}
	sort.Strings(stats.IndexersUsed)
	return stats, nil
}
