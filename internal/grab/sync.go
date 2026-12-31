package grab

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/Cameron356/librarry/internal/downloadclients"
	"github.com/Cameron356/librarry/internal/store"
)

type pickSnapshot struct {
	IndexerID int64  `json:"indexer_id"`
	Indexer   string `json:"indexer"`
	Kind      string `json:"kind"`
	Protocol  string `json:"protocol"`
	GUID      string `json:"guid"`
	Title     string `json:"title"`
	Author    string `json:"author"`
	Format    string `json:"format"`
	SizeBytes int64  `json:"size_bytes"`
	InfoHash  string `json:"infohash"`
	MagnetURL string `json:"magnet_url"`
	MD5       string `json:"md5"`
}

func parsePick(raw string) pickSnapshot {
	var p pickSnapshot
	_ = json.Unmarshal([]byte(raw), &p)
	return p
}

func pickIndexer(e *Env, ctx context.Context, qi *store.QueueItem, pick pickSnapshot) *store.Indexer {
	if pick.IndexerID > 0 {
		if row, err := e.DB.GetIndexer(ctx, pick.IndexerID); err == nil && row != nil {
			return row
		}
	}
	name := pick.Indexer
	if name == "" {
		name = qi.Source
	}
	return &store.Indexer{ID: pick.IndexerID, Name: name, Kind: pick.Kind}
}

func lookupStatus(statuses map[string]downloadclients.Status, id string) downloadclients.Status {
	if st, ok := statuses[id]; ok {
		return st
	}
	if st, ok := statuses[strings.ToLower(id)]; ok {
		return st
	}
	if st, ok := statuses[strings.ToUpper(id)]; ok {
		return st
	}
	return downloadclients.Status{ID: id, State: "unknown"}
}

func parseTS(s string) (time.Time, bool) {
	if strings.TrimSpace(s) == "" {
		return time.Time{}, false
	}
	if t, err := time.Parse(store.TimeFormat, s); err == nil {
		return t, true
	}
	if t, err := time.Parse(time.RFC3339Nano, s); err == nil {
		return t, true
	}
	if t, err := time.Parse(time.RFC3339, s); err == nil {
		return t, true
	}
	return time.Time{}, false
}

// SyncQueueResult holds the QueueSync job counters.
type SyncQueueResult struct {
	ClientsPolled int
	RowsPolled    int
	Progressed    int
	Completed     int
	Failed        int
	Blocklisted   int
	Errors        int
}

func (r SyncQueueResult) Map() map[string]any {
	return map[string]any{
		"clients_polled": r.ClientsPolled,
		"rows_polled":    r.RowsPolled,
		"progressed":     r.Progressed,
		"completed":      r.Completed,
		"failed":         r.Failed,
		"blocklisted":    r.Blocklisted,
		"errors":         r.Errors,
	}
}

// SyncQueue runs one QueueSync tick: polls clients, advances rows, imports
// completed downloads, retries/blocks failures and re-imports leftover rows.
func (e *Env) SyncQueue(ctx context.Context) (SyncQueueResult, error) {
	e = e.withDefaults()
	res := SyncQueueResult{}
	if e.DB == nil {
		return res, errors.New("queue sync: no database")
	}
	rows, err := e.DB.ListQueueByClients(ctx, []string{StatusQueued, StatusDownloading})
	if err != nil {
		return res, err
	}
	// Crash-left importing rows are re-imported idempotently.
	importing, _, ierr := e.DB.ListQueue(ctx, store.QueueFilter{Statuses: []string{StatusImporting}, Limit: 100000})
	if ierr != nil {
		return res, ierr
	}

	byClient := map[int64][]store.QueueItem{}
	activeIDs := map[int64]bool{}
	for _, r := range rows {
		activeIDs[r.ID] = true
		if r.DownloadClientID == nil {
			continue
		}
		byClient[*r.DownloadClientID] = append(byClient[*r.DownloadClientID], r)
	}
	clientIDs := make([]int64, 0, len(byClient))
	for id := range byClient {
		clientIDs = append(clientIDs, id)
	}
	sort.Slice(clientIDs, func(i, j int) bool { return clientIDs[i] < clientIDs[j] })

	for _, cid := range clientIDs {
		res.ClientsPolled++
		client, dc, cerr := e.clientByID(ctx, cid)
		if cerr != nil || client == nil || dc == nil || !dc.Enabled {
			reason := "download client removed"
			for i := range byClient[cid] {
				qi := byClient[cid][i]
				res.RowsPolled++
				e.failMissingClient(ctx, &qi, reason, &res)
			}
			continue
		}
		ids := []string{}
		for _, r := range byClient[cid] {
			if r.DownloadID != "" {
				ids = append(ids, r.DownloadID)
			}
		}
		statuses, serr := client.Status(ctx, ids)
		if serr != nil {
			res.Errors++
			e.logf(fmt.Sprintf("queuesync: client %s status failed: %v", dc.Name, serr))
			continue
		}
		for i := range byClient[cid] {
			qi := byClient[cid][i]
			res.RowsPolled++
			e.syncRow(ctx, client, dc, &qi, statuses, &res)
		}
	}

	for i := range importing {
		qi := importing[i]
		if activeIDs[qi.ID] {
			continue
		}
		res.RowsPolled++
		path := firstNonEmpty(qi.File, qi.LocalPath, qi.LibraryPath)
		e.importCompletedRow(ctx, nil, &qi, path, &res)
	}
	return res, nil
}

func (e *Env) failMissingClient(ctx context.Context, qi *store.QueueItem, reason string, res *SyncQueueResult) {
	pick := parsePick(qi.Pick)
	ix := pickIndexer(e, ctx, qi, pick)
	bl, failed := e.recordDownloadFailure(ctx, qi, ix, GrabRequest{Origin: "QueueSync"}, false, reason, reason, nil, pick.Protocol)
	if bl {
		res.Blocklisted++
	}
	if failed {
		res.Failed++
	}
}

func (e *Env) syncRow(ctx context.Context, client downloadclients.Client, dc *store.DownloadClient,
	qi *store.QueueItem, statuses map[string]downloadclients.Status, res *SyncQueueResult) {
	pick := parsePick(qi.Pick)
	ix := pickIndexer(e, ctx, qi, pick)
	switch qi.Status {
	case StatusQueued:
		// Respect retry_after backoff.
		if qi.RetryAfter != nil && strings.TrimSpace(*qi.RetryAfter) != "" {
			if ra, ok := parseTS(*qi.RetryAfter); ok && e.now().Before(ra) {
				return
			}
		}
		if qi.DownloadID != "" {
			st := lookupStatus(statuses, qi.DownloadID)
			if st.State != "unknown" && st.State != "" {
				if st.State == "failed" {
					msg := firstNonEmpty(st.Message, "download failed")
					bl, failed := e.recordDownloadFailure(ctx, qi, ix, GrabRequest{Origin: "QueueSync"}, true, msg, msg, client, pick.Protocol)
					if bl {
						res.Blocklisted++
					}
					if failed {
						res.Failed++
					}
					return
				}
				if err := setStatus(qi, StatusDownloading); err == nil {
					qi.Stage = "downloading"
					qi.Progress = floatPtr(st.Progress)
					if st.SizeBytes > 0 {
						sz := int64(st.SizeBytes)
						qi.Size = &sz
					}
					if st.SizeLeftBytes >= 0 {
						sl := int64(st.SizeLeftBytes)
						qi.SizeLeft = &sl
					}
					qi.Reason = ""
					qi.RetryAfter = nil
					_ = e.DB.UpdateQueueItem(ctx, qi)
					res.Progressed++
					return
				}
			}
			// Unknown id: only re-add after the grace window has elapsed.
			if upd, ok := parseTS(qi.UpdatedAt); ok {
				grace := time.Duration(e.graceSeconds(ctx)) * time.Second
				if e.now().Sub(upd) <= grace {
					return
				}
			}
		}
		// Re-attempt Add.
		protocol := firstNonEmpty(pick.Protocol, dc.Protocol)
		req := GrabRequest{
			IndexerID: pick.IndexerID, GUID: pick.GUID, Title: firstNonEmpty(qi.Title, pick.Title),
			Author: pick.Author, Format: firstNonEmpty(qi.Ext, pick.Format), Protocol: protocol,
			InfoHash: pick.InfoHash, MagnetURL: pick.MagnetURL, Series: qi.Series, Num: qi.Num,
			SizeBytes: pick.SizeBytes, Origin: "QueueSync",
		}
		addURL, uerr := addURLFor(req, ix, protocol)
		if uerr != nil {
			bl, failed := e.recordDownloadFailure(ctx, qi, ix, req, true, uerr.Error(), uerr.Error(), nil, protocol)
			if bl {
				res.Blocklisted++
			}
			if failed {
				res.Failed++
			}
			return
		}
		addReq := downloadclients.AddRequest{
			Name: dc.Name, URL: addURL, Category: dc.Category,
			SavePath: extraStr(dc.Extra, "save_path"), Title: qi.Title,
			Protocol: protocol, InfoHash: pick.InfoHash,
		}
		id, aerr := client.Add(ctx, addReq)
		if aerr != nil {
			permanent := downloadclients.IsPermanent(aerr)
			bl, failed := e.recordDownloadFailure(ctx, qi, ix, req, permanent, aerr.Error(), aerr.Error(), client, protocol)
			if bl {
				res.Blocklisted++
			}
			if failed {
				res.Failed++
			}
			return
		}
		if err := setStatus(qi, StatusDownloading); err != nil {
			return
		}
		qi.DownloadID = id
		qi.Stage = "downloading"
		qi.Progress = floatPtr(0)
		if pick.SizeBytes > 0 {
			sz := pick.SizeBytes
			qi.Size = &sz
			qi.SizeLeft = &sz
		}
		qi.Reason = ""
		qi.RetryAfter = nil
		_ = e.DB.UpdateQueueItem(ctx, qi)
		res.Progressed++

	case StatusDownloading:
		st := lookupStatus(statuses, qi.DownloadID)
		switch st.State {
		case "downloading", "paused", "queued":
			qi.Progress = floatPtr(st.Progress)
			if st.SizeBytes > 0 {
				sz := int64(st.SizeBytes)
				qi.Size = &sz
			}
			if st.SizeLeftBytes >= 0 {
				sl := int64(st.SizeLeftBytes)
				qi.SizeLeft = &sl
			}
			if st.State == "paused" {
				// paused stays downloading per spec
				qi.Stage = "downloading"
			}
			_ = e.DB.UpdateQueueItem(ctx, qi)
			res.Progressed++
		case "completed":
			if err := setStatus(qi, StatusImporting); err != nil {
				return
			}
			qi.Stage = "downloaded"
			qi.Progress = floatPtr(100)
			zero := int64(0)
			qi.SizeLeft = &zero
			if st.SizeBytes > 0 {
				sz := int64(st.SizeBytes)
				qi.Size = &sz
			}
			qi.File = st.SavePath
			qi.LocalPath = st.SavePath
			_ = e.DB.UpdateQueueItem(ctx, qi)
			res.Progressed++
			e.importCompletedRow(ctx, client, qi, st.SavePath, res)
		case "failed":
			msg := firstNonEmpty(st.Message, "download failed")
			bl, failed := e.recordDownloadFailure(ctx, qi, ix, GrabRequest{Origin: "QueueSync"}, true, msg, msg, client, pick.Protocol)
			if bl {
				res.Blocklisted++
			}
			if failed {
				res.Failed++
			}
		default: // unknown
			if upd, ok := parseTS(qi.UpdatedAt); ok {
				grace := time.Duration(e.graceSeconds(ctx)) * time.Second
				if e.now().Sub(upd) > grace {
					bl, failed := e.recordDownloadFailure(ctx, qi, ix, GrabRequest{Origin: "QueueSync"}, false,
						"download id unknown past grace", "download id unknown past grace", client, pick.Protocol)
					if bl {
						res.Blocklisted++
					}
					if failed {
						res.Failed++
					}
				}
			}
		}
	}
}

func (e *Env) importCompletedRow(ctx context.Context, client downloadclients.Client, qi *store.QueueItem, path string, res *SyncQueueResult) {
	pick := parsePick(qi.Pick)
	ix := pickIndexer(e, ctx, qi, pick)
	hash := strings.ToLower(firstNonEmpty(pick.InfoHash, pick.MD5, qi.DownloadID, qi.CandidateMD5))
	maxRetries := e.maxRetries(ctx)
	if strings.TrimSpace(path) == "" {
		qi.Attempts++
		qi.Stage = "downloaded"
		qi.FailedStage = "ingest"
		qi.Reason = "client reported completion without a usable save path"
		if qi.Attempts >= maxRetries {
			qi.Status = StatusFailed
			_ = e.DB.UpdateQueueItem(ctx, qi)
			e.recordHistoryFull(ctx, qi, "import_failed", &ix.ID, qi.DownloadClientID, qi.DownloadID, map[string]any{
				"origin": "QueueSync", "stage": "ingest", "reason": qi.Reason, "retryable": false, "attempt": qi.Attempts,
			})
			e.addBlocklistAndHistory(ctx, qi, &ix.ID, hash, "import_failed", qi.Reason)
			res.Failed++
			res.Blocklisted++
		} else {
			_ = e.DB.UpdateQueueItem(ctx, qi)
		}
		return
	}
	if qi.Status == StatusDownloading {
		qi.Status = StatusImporting
	}
	qi.Stage = "downloaded"
	qi.Progress = floatPtr(100)
	zero := int64(0)
	qi.SizeLeft = &zero
	if qi.File == "" {
		qi.File = path
	}
	if qi.LocalPath == "" {
		qi.LocalPath = path
	}
	_ = e.DB.UpdateQueueItem(ctx, qi)
	out, ierr := e.runImport(ctx, qi, path, true, e.logf)
	if ierr != nil {
		qi.Attempts++
		qi.Stage = "downloaded"
		qi.FailedStage = "ingest"
		reason := truncateStr(ierr.Error(), 300)
		var se *StageError
		if errors.As(ierr, &se) {
			if se.Stage != "" {
				qi.FailedStage = se.Stage
			}
			if se.Reason != "" {
				reason = truncateStr(se.Reason, 300)
			}
		}
		qi.Reason = reason
		if qi.Attempts >= maxRetries {
			qi.Status = StatusFailed
			_ = e.DB.UpdateQueueItem(ctx, qi)
			e.recordHistoryFull(ctx, qi, "import_failed", &ix.ID, qi.DownloadClientID, qi.DownloadID, map[string]any{
				"origin": "QueueSync", "stage": qi.FailedStage, "reason": reason, "retryable": false, "attempt": qi.Attempts,
			})
			e.addBlocklistAndHistory(ctx, qi, &ix.ID, hash, "import_failed", reason)
			res.Failed++
			res.Blocklisted++
			if client != nil && qi.DownloadID != "" {
				_ = client.Remove(ctx, qi.DownloadID, true)
			}
		} else {
			qi.Status = StatusImporting
			_ = e.DB.UpdateQueueItem(ctx, qi)
			e.recordHistoryFull(ctx, qi, "import_failed", &ix.ID, qi.DownloadClientID, qi.DownloadID, map[string]any{
				"origin": "QueueSync", "stage": qi.FailedStage, "reason": reason, "retryable": true, "attempt": qi.Attempts,
			})
		}
		return
	}
	ext := strings.ToLower(strings.TrimPrefix(qi.Ext, "."))
	if ext == "" {
		ext = "epub"
	}
	if qi.CandidateMD5 != "" && hash == "" {
		hash = qi.CandidateMD5
	}
	if qi.DownloadID != "" {
		qi.CandidateMD5 = strings.ToLower(firstNonEmpty(qi.CandidateMD5, qi.DownloadID))
	}
	e.finishImportSuccess(ctx, qi, ix, "QueueSync", out, hash, ext, true)
	res.Completed++
	res.Progressed++
}
