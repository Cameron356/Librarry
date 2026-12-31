package mcp

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"

	"github.com/Cameron356/librarry/internal/apiclient"
)

// allowedCommands mirrors the command names accepted by POST /api/v1/command
// (see internal/api/command.go and store.ValidJobName).
var allowedCommands = []string{
	"RefreshSeries", "SearchMissing", "SearchSeries", "RSSSync", "ImportScan",
	"Backup", "HealthCheck", "QueueSync", "NewReleases",
	"LoanSync", "ReturnDueLoans", "HoldSync",
}

func isAllowedCommand(name string) bool {
	for _, c := range allowedCommands {
		if c == name {
			return true
		}
	}
	return false
}

func (s *Server) buildTools() []Tool {
	return []Tool{
		{
			Name: "system_status",
			Description: "Get Librarry daemon status: version/build, uptime, database path/schema/size, " +
				"row counts (series, books, files, queue, history, blocklist, jobs), scheduler state, " +
				"auth mode and health summary. Read-only. Call this first to confirm the daemon is " +
				"reachable and see how much the library tracks.",
			InputSchema: objectSchema(nil),
			Annotations: readOnlyAnnotations(),
			Call:        s.toolSystemStatus,
		},
		{
			Name: "system_health",
			Description: "Run Librarry's health checks (database, secret key, directories, backend). " +
				"Read-only. With an API key configured the response includes the per-check checks[] " +
				"array; an unhealthy server still returns the report with status=error (and " +
				"http_status=503).",
			InputSchema: objectSchema(nil),
			Annotations: readOnlyAnnotations(),
			Call:        s.toolSystemHealth,
		},
		{
			Name: "search",
			Description: "Search configured indexers (torznab/newznab/libgen/z-lib) for book releases. " +
				"Give a free-text query, an author, and/or a series_id or book_id (at least one is " +
				"required). Returns scored release candidates with indexer_id, guid, title, author, " +
				"format, size, score, canGrab and reject_reasons. Read-only: nothing is queued or " +
				"downloaded. Pass a result's indexer_id and guid to search_grab to grab it.",
			InputSchema: objectSchema(map[string]any{
				"query":     strProp("Free-text title/series query (mapped to q). Required unless series_id or book_id is given."),
				"author":    strProp("Optional author name to narrow results."),
				"series_id": intProp("Search for the books of this series (id from series_list)."),
				"book_id":   intProp("Search for this specific book (id from book endpoints)."),
				"limit":     intRangeProp("Max releases to return (1-250, default 25).", 1, 250),
				"mode":      strEnumProp("Scoring mode: interactive returns all candidates (default); automatic applies the automatic selection rules.", "interactive", "automatic"),
				"indexers":  intListProp("Optional list of indexer ids to restrict the search to."),
			}),
			Annotations: readOnlyAnnotations(),
			Call:        s.toolSearch,
		},
		{
			Name: "search_grab",
			Description: "Grab a specific release from search results and enqueue it for download. " +
				"State-changing: creates a queue row and sends the download to the configured download " +
				"client (admin role required). Requires indexer_id and guid exactly as returned by " +
				"search. Refuses blocklisted or already-owned releases unless force=true.",
			InputSchema: objectSchema(map[string]any{
				"indexer_id": intProp("Indexer id of the release (required)."),
				"guid":       strProp("Release GUID from search results (required)."),
				"title":      strProp("Release title."),
				"author":     strProp("Author name."),
				"format":     strProp("Book format, e.g. epub."),
				"protocol":   strEnumProp("Release protocol; defaults to the indexer's protocol.", "http", "nzb", "torrent"),
				"info_hash":  strProp("Torrent info hash, when applicable."),
				"magnet_url": strProp("Magnet URL, when applicable."),
				"size_bytes": intProp("Release size in bytes."),
				"series":     strProp("Series name to attach the queue item to."),
				"num":        strProp("Volume number within the series (string)."),
				"series_id":  intProp("Series id to attach the queue item to."),
				"book_id":    intProp("Book id to attach the queue item to."),
				"query":      strProp("Search query that produced the release."),
				"force":      boolProp("Grab even if the release is blocklisted/owned (default false)."),
			}, "indexer_id", "guid"),
			Annotations: writeAnnotations(false),
			Call:        s.toolSearchGrab,
		},
		{
			Name: "series_list",
			Description: "List monitored/book series with pagination and filters. Read-only. " +
				"Each item includes id, name, author, monitored, last_num, status, book/file counts and " +
				"match tokens. Use q to search by name.",
			InputSchema: objectSchema(map[string]any{
				"q":         strProp("Filter by series name (case-insensitive substring)."),
				"monitored": boolProp("Filter by monitored flag."),
				"author_id": intProp("Filter by author id."),
				"status":    strEnumProp("Filter by series status.", "continuing", "ended", "unknown"),
				"sort":      strEnumProp("Sort field (default name).", "name", "added_at", "last_num"),
				"order":     strEnumProp("Sort order.", "asc", "desc"),
				"page":      intRangeProp("Page number, starting at 1.", 1, 0),
				"page_size": intRangeProp("Items per page (1-250, default 50).", 1, 250),
			}),
			Annotations: readOnlyAnnotations(),
			Call:        s.toolSeriesList,
		},
		{
			Name: "series_get",
			Description: "Get one series by id, including its books[] (with monitored/series_index/status). " +
				"Read-only.",
			InputSchema: objectSchema(map[string]any{
				"id": intRangeProp("Series id.", 1, 0),
			}, "id"),
			Annotations: readOnlyAnnotations(),
			Call:        s.toolSeriesGet,
		},
		{
			Name: "series_add",
			Description: "Add a series to monitor. State-changing (admin role required). Returns 409 " +
				"conflict if a series with the same normalized name already exists (use series_update " +
				"for an existing series). Only the fields you supply are sent.",
			InputSchema: objectSchema(map[string]any{
				"name":            strProp("Series name (required)."),
				"author":          strProp("Author name."),
				"monitored":       boolProp("Whether the series is monitored (default false)."),
				"last_num":        intProp("Highest volume number already known/owned."),
				"match":           strListProp("Title tokens that identify a book in this series."),
				"query":           strProp("Override search query for this series."),
				"status":          strEnumProp("Publication status (default continuing).", "continuing", "ended", "unknown"),
				"library_relpath": strProp("Relative path of the series inside the library."),
			}, "name"),
			Annotations: writeAnnotations(false),
			Call:        s.toolSeriesAdd,
		},
		{
			Name: "series_update",
			Description: "Partially update a series (PATCH semantics: only the fields you send change). " +
				"Use for toggling monitored, bumping last_num, editing match tokens/query, status or " +
				"library_relpath. State-changing (admin role required).",
			InputSchema: objectSchema(map[string]any{
				"id":              intRangeProp("Series id (required).", 1, 0),
				"name":            strProp("New series name."),
				"author":          strProp("Author name."),
				"monitored":       boolProp("Monitored flag."),
				"last_num":        intProp("Highest volume number known/owned."),
				"match":           strListProp("Title tokens that identify a book in this series."),
				"query":           strProp("Override search query."),
				"status":          strEnumProp("Publication status.", "continuing", "ended", "unknown"),
				"library_relpath": strProp("Relative path of the series inside the library."),
			}, "id"),
			Annotations: writeAnnotations(false),
			Call:        s.toolSeriesUpdate,
		},
		{
			Name: "wanted_missing",
			Description: "List monitored books that have no verified file yet (the 'missing' wanted " +
				"list), with the last queue reason. Read-only. Filter by series name/id or monitored flag.",
			InputSchema: objectSchema(map[string]any{
				"series":    strProp("Series name or numeric series id to restrict to."),
				"monitored": boolProp("Include only books of monitored series (default true)."),
				"page":      intRangeProp("Page number, starting at 1.", 1, 0),
				"page_size": intRangeProp("Items per page (1-250, default 50).", 1, 250),
			}),
			Annotations: readOnlyAnnotations(),
			Call:        s.toolWantedMissing,
		},
		{
			Name: "wanted_cutoff",
			Description: "List owned books whose current file is below the import quality cutoff " +
				"(non-preferred format, too few pages, or media errors). Read-only.",
			InputSchema: objectSchema(map[string]any{
				"series":    strProp("Series name or numeric series id to restrict to."),
				"page":      intRangeProp("Page number, starting at 1.", 1, 0),
				"page_size": intRangeProp("Items per page (1-250, default 50).", 1, 250),
			}),
			Annotations: readOnlyAnnotations(),
			Call:        s.toolWantedCutoff,
		},
		{
			Name: "queue_list",
			Description: "List queue items (pending/queued/searching/downloading/importing by default; " +
				"status=all includes completed/failed/cancelled). Read-only. Each item shows id, " +
				"book_id, series, num, title, author, status, stage, verified, source, attempts, reason.",
			InputSchema: objectSchema(map[string]any{
				"status": strEnumProp("Status filter (default active).", "active", "all",
					"pending", "queued", "searching", "downloading", "importing", "completed",
					"failed", "missing", "nopick", "cancelled", "paused"),
				"series_id": intProp("Filter by series id."),
				"page":      intRangeProp("Page number, starting at 1.", 1, 0),
				"page_size": intRangeProp("Items per page (1-250, default 50).", 1, 250),
			}),
			Annotations: readOnlyAnnotations(),
			Call:        s.toolQueueList,
		},
		{
			Name: "queue_delete",
			Description: "Cancel a queue item (DELETE /queue/{id}). State-changing and destructive " +
				"(admin role required). remove_from_client attempts to remove the download from its " +
				"download client first — if that fails the call fails with 500 and the queue row is left " +
				"untouched. delete_files (default true) removes the work-dir file when it is under the " +
				"work directory. blocklist=true adds the release to the blocklist so future searches " +
				"skip it. Returns {\"ok\":true} on success (HTTP 204).",
			InputSchema: objectSchema(map[string]any{
				"id":                 intRangeProp("Queue item id (required).", 1, 0),
				"remove_from_client": boolProp("Also remove the download from its download client (default false)."),
				"delete_files":       boolProp("Delete the downloaded work-dir file (default true)."),
				"blocklist":          boolProp("Blocklist the release hash so it is not grabbed again (default false)."),
			}, "id"),
			Annotations: writeAnnotations(true),
			Call:        s.toolQueueDelete,
		},
		{
			Name: "queue_retry",
			Description: "Requeue a failed or paused queue item (POST /queue/{id}/retry): resets attempts " +
				"and moves it back to queued. State-changing (admin role required). Returns 409 if the " +
				"item is not failed/paused.",
			InputSchema: objectSchema(map[string]any{
				"id": intRangeProp("Queue item id.", 1, 0),
			}, "id"),
			Annotations: writeAnnotations(false),
			Call:        s.toolQueueRetry,
		},
		{
			Name: "queue_sync",
			Description: "Enqueue the QueueSync job to reconcile queue rows with download-client state " +
				"(POST /queue/sync). State-changing but safe to repeat: concurrent requests deduplicate " +
				"onto the queued job. Returns the job (HTTP 202, or 200 when deduplicated).",
			InputSchema: objectSchema(nil),
			Annotations: writeAnnotations(false),
			Call:        s.toolQueueSync,
		},
		{
			Name: "history_list",
			Description: "List history events (grabbed/download_failed/imported/import_failed/" +
				"verify_failed/deleted/renamed/blocked/search) with pagination. Read-only.",
			InputSchema: objectSchema(map[string]any{
				"event_type": strEnumProp("Filter by event type.",
					"grabbed", "download_failed", "imported", "import_failed", "verify_failed",
					"deleted", "renamed", "blocked", "search"),
				"book_id":   intProp("Filter by book id."),
				"series_id": intProp("Filter by series id."),
				"since":     strProp("Only events at/after this RFC3339 timestamp."),
				"page":      intRangeProp("Page number, starting at 1.", 1, 0),
				"page_size": intRangeProp("Items per page (1-250, default 50).", 1, 250),
			}),
			Annotations: readOnlyAnnotations(),
			Call:        s.toolHistoryList,
		},
		{
			Name: "calendar",
			Description: "List upcoming/new book releases tracked in the calendar, optionally for one " +
				"series. Read-only.",
			InputSchema: objectSchema(map[string]any{
				"series":    strProp("Series name or numeric series id."),
				"series_id": intProp("Series id filter."),
				"page":      intRangeProp("Page number, starting at 1.", 1, 0),
				"page_size": intRangeProp("Items per page (1-250, default 50).", 1, 250),
			}),
			Annotations: readOnlyAnnotations(),
			Call:        s.toolCalendar,
		},
		{
			Name: "notifications_list",
			Description: "List recorded notification events (grab/import/failure/health) with " +
				"pagination. Read-only.",
			InputSchema: objectSchema(map[string]any{
				"event":     strProp("Filter by event name."),
				"page":      intRangeProp("Page number, starting at 1.", 1, 0),
				"page_size": intRangeProp("Items per page (1-250, default 50).", 1, 250),
			}),
			Annotations: readOnlyAnnotations(),
			Call:        s.toolNotificationsList,
		},
		{
			Name: "command_run",
			Description: "Enqueue a Librarry job/command (POST /command {name}). State-changing. " +
				"Allowed names: RefreshSeries, SearchMissing, SearchSeries, RSSSync, ImportScan, Backup, " +
				"HealthCheck, QueueSync, NewReleases, LoanSync, ReturnDueLoans, HoldSync. Admin role is " +
				"required for RefreshSeries, Backup, HealthCheck, NewReleases, LoanSync, ReturnDueLoans " +
				"and HoldSync. SearchSeries requires seriesId. Accepted args (whitelisted server-side): " +
				"SearchMissing/SearchSeries/RSSSync/NewReleases -> grab(bool), limit(int), query(string); " +
				"RefreshSeries -> force(bool); ImportScan -> path(string); LoanSync/HoldSync -> " +
				"credentialId(int), dryRun(bool); ReturnDueLoans -> loanId(int), dryRun(bool). Returns " +
				"the job (202, or 200 when deduplicated).",
			InputSchema: objectSchema(map[string]any{
				"name":     strEnumProp("Job name (required).", allowedCommands...),
				"seriesId": intProp("Series id, for series-scoped jobs such as SearchSeries."),
				"bookId":   intProp("Book id, for book-scoped jobs."),
				"args":     objectProp("Job-specific arguments (whitelisted per job, see description)."),
			}, "name"),
			Annotations: writeAnnotations(false),
			Call:        s.toolCommandRun,
		},
		{
			Name: "indexer_list",
			Description: "List configured indexers (torznab/newznab/libgen/zlib_phone) with url, " +
				"categories, priority, enabled flags, last test result and a masked api_key. Read-only; " +
				"API keys are never returned in clear text.",
			InputSchema: objectSchema(nil),
			Annotations: readOnlyAnnotations(),
			Call:        s.toolIndexerList,
		},
		{
			Name: "indexer_test",
			Description: "Test connectivity/reachability of an indexer. With id: tests the saved " +
				"indexer (POST /indexer/{id}/test) and records last_test_ok. Without id: tests an " +
				"unsaved configuration (POST /indexer/test) — requires kind and usually url/api_key. " +
				"Returns {ok, message, elapsed_ms, details}. May make an outbound request to the " +
				"indexer; does not modify saved settings except recording the test result for a saved id.",
			InputSchema: objectSchema(map[string]any{
				"id":                        intRangeProp("Saved indexer id to test.", 1, 0),
				"name":                      strProp("Unsaved indexer name."),
				"kind":                      strEnumProp("Indexer kind (required for unsaved tests).", "torznab", "newznab", "libgen", "zlib_phone"),
				"url":                       strProp("Indexer base URL."),
				"api_key":                   strProp("Indexer API key (write-only; never echoed)."),
				"api_path":                  strProp("API path, e.g. /api."),
				"categories":                intListProp("Newznab category ids to query (default [7000])."),
				"priority":                  intProp("Priority (lower runs first)."),
				"enabled":                   boolProp("Enabled flag."),
				"enable_automatic_search":   boolProp("Allow automatic searches."),
				"enable_interactive_search": boolProp("Allow interactive searches."),
				"extra":                     objectProp("Kind-specific extra settings."),
			}),
			Annotations: writeAnnotations(false),
			Call:        s.toolIndexerTest,
		},
		{
			Name: "credential_list",
			Description: "List lending/library credential records (libby, ia, hoopla, zlib, …), " +
				"optionally filtered by kind. Read-only and safe: secrets are never returned — only " +
				"masked metadata (secret_mask, secret_set, secret_fields), settings, status, quota, " +
				"priority and enabled flag.",
			InputSchema: objectSchema(map[string]any{
				"kind": strProp("Filter by credential kind (e.g. libby, ia, hoopla, zlib)."),
			}),
			Annotations: readOnlyAnnotations(),
			Call:        s.toolCredentialList,
		},
		{
			Name: "loans_list",
			Description: "List lending loans (borrowed library books) with pagination and filters. " +
				"Read-only. Each item shows source, credential, title/author, state, borrowed/expiry " +
				"timestamps and import state.",
			InputSchema: objectSchema(map[string]any{
				"state":         strEnumProp("Loan state filter.", "active", "returned", "expired", "failed"),
				"source":        strProp("Source filter (e.g. libby, ia, hoopla)."),
				"credential_id": intProp("Credential id filter."),
				"book_id":       intProp("Book id filter."),
				"page":          intRangeProp("Page number, starting at 1.", 1, 0),
				"page_size":     intRangeProp("Items per page (1-250, default 50).", 1, 250),
			}),
			Annotations: readOnlyAnnotations(),
			Call:        s.toolLoansList,
		},
		{
			Name: "holds_list",
			Description: "List lending holds (placed library holds) with optional state/source/" +
				"credential filters. Read-only.",
			InputSchema: objectSchema(map[string]any{
				"state":         strProp("Hold state filter (e.g. waiting, ready, borrowed, cancelled)."),
				"source":        strProp("Source filter (e.g. libby, ia)."),
				"credential_id": intProp("Credential id filter."),
			}),
			Annotations: readOnlyAnnotations(),
			Call:        s.toolHoldsList,
		},
		{
			Name: "sources_list",
			Description: "List supported lending source kinds and their configured credentials " +
				"(status, quota, capabilities, schema fields, usable flag). Read-only; secrets are not " +
				"exposed.",
			InputSchema: objectSchema(nil),
			Annotations: readOnlyAnnotations(),
			Call:        s.toolSourcesList,
		},
	}
}

// --- handlers ---

func (s *Server) toolSystemStatus(ctx context.Context, _ Args) (json.RawMessage, error) {
	return s.client.Get(ctx, "/system/status", nil)
}

func (s *Server) toolSystemHealth(ctx context.Context, _ Args) (json.RawMessage, error) {
	resp, err := s.client.DoRaw(ctx, http.MethodGet, "/system/health", nil, nil)
	if err != nil {
		return nil, err
	}
	body := bytes.TrimSpace(resp.Body)
	if resp.Status >= 400 {
		// /system/health answers 503 with the health report itself when a
		// required check fails; surface the report instead of an API error.
		var m map[string]any
		if json.Unmarshal(body, &m) == nil && m["status"] != nil {
			if _, hasErr := m["error"]; !hasErr {
				m["http_status"] = resp.Status
				raw, merr := json.Marshal(m)
				if merr == nil {
					return raw, nil
				}
			}
		}
		return nil, apiclient.ErrorFromResponse(resp.Status, resp.Body)
	}
	if len(body) == 0 {
		return json.RawMessage(`{"ok":true}`), nil
	}
	return json.RawMessage(body), nil
}

func (s *Server) toolSearch(ctx context.Context, a Args) (json.RawMessage, error) {
	query, err := a.String("query")
	if err != nil {
		return nil, err
	}
	if query == "" && !a.Has("series_id") && !a.Has("book_id") {
		return nil, fmt.Errorf("%w: provide query, series_id or book_id", ErrInvalidParams)
	}
	if err := checkRange(a, "limit", 1, 250); err != nil {
		return nil, err
	}
	mode, err := a.String("mode")
	if err != nil {
		return nil, err
	}
	if mode != "" && mode != "interactive" && mode != "automatic" {
		return nil, fmt.Errorf("%w: argument \"mode\" must be automatic or interactive", ErrInvalidParams)
	}
	q, err := newQuery(a).str("author").integer("series_id").integer("book_id").
		integer("limit").str("mode").intsCSV("indexers").values()
	if err != nil {
		return nil, err
	}
	if query != "" {
		q.Set("q", query)
	}
	return s.client.Get(ctx, "/search", q)
}

func (s *Server) toolSearchGrab(ctx context.Context, a Args) (json.RawMessage, error) {
	id, err := requiredID(a, "indexer_id")
	if err != nil {
		return nil, err
	}
	guid, err := a.String("guid")
	if err != nil {
		return nil, err
	}
	if guid == "" {
		return nil, fmt.Errorf("%w: argument \"guid\" must not be empty", ErrInvalidParams)
	}
	body, err := buildBody(a,
		fld("indexer_id", "int"), fld("guid", "string"), fld("title", "string"),
		fld("author", "string"), fld("format", "string"), fld("protocol", "string"),
		fld("info_hash", "string"), fld("magnet_url", "string"), fld("size_bytes", "int"),
		fld("series", "string"), fld("num", "string"), fld("series_id", "int"),
		fld("book_id", "int"), fld("query", "string"), fld("force", "bool"),
	)
	if err != nil {
		return nil, err
	}
	body["indexer_id"] = id
	body["guid"] = guid
	return s.client.Post(ctx, "/search/grab", body)
}

func (s *Server) toolSeriesList(ctx context.Context, a Args) (json.RawMessage, error) {
	if err := checkRange(a, "page", 1, 0); err != nil {
		return nil, err
	}
	if err := checkRange(a, "page_size", 1, 250); err != nil {
		return nil, err
	}
	q, err := newQuery(a).str("q").boolean("monitored").integer("author_id").
		str("status").str("sort").str("order").integer("page").integer("page_size").values()
	if err != nil {
		return nil, err
	}
	return s.client.Get(ctx, "/series", q)
}

func (s *Server) toolSeriesGet(ctx context.Context, a Args) (json.RawMessage, error) {
	id, err := requiredID(a, "id")
	if err != nil {
		return nil, err
	}
	return s.client.Get(ctx, fmt.Sprintf("/series/%d", id), nil)
}

func (s *Server) toolSeriesAdd(ctx context.Context, a Args) (json.RawMessage, error) {
	name, err := a.String("name")
	if err != nil {
		return nil, err
	}
	if name == "" {
		return nil, fmt.Errorf("%w: argument \"name\" must not be empty", ErrInvalidParams)
	}
	body, err := buildBody(a,
		fld("name", "string"), fld("author", "string"), fld("monitored", "bool"),
		fld("last_num", "int"), fld("match", "strings"), fld("query", "string"),
		fld("status", "string"), fld("library_relpath", "string"),
	)
	if err != nil {
		return nil, err
	}
	body["name"] = name
	return s.client.Post(ctx, "/series", body)
}

func (s *Server) toolSeriesUpdate(ctx context.Context, a Args) (json.RawMessage, error) {
	id, err := requiredID(a, "id")
	if err != nil {
		return nil, err
	}
	body, err := buildBody(a,
		fld("name", "string"), fld("author", "string"), fld("monitored", "bool"),
		fld("last_num", "int"), fld("match", "strings"), fld("query", "string"),
		fld("status", "string"), fld("library_relpath", "string"),
	)
	if err != nil {
		return nil, err
	}
	if len(body) == 0 {
		return nil, fmt.Errorf("%w: provide at least one field to update", ErrInvalidParams)
	}
	return s.client.Patch(ctx, fmt.Sprintf("/series/%d", id), body)
}

func (s *Server) toolWantedMissing(ctx context.Context, a Args) (json.RawMessage, error) {
	if err := checkRange(a, "page", 1, 0); err != nil {
		return nil, err
	}
	if err := checkRange(a, "page_size", 1, 250); err != nil {
		return nil, err
	}
	q, err := newQuery(a).str("series").boolean("monitored").integer("page").integer("page_size").values()
	if err != nil {
		return nil, err
	}
	return s.client.Get(ctx, "/wanted/missing", q)
}

func (s *Server) toolWantedCutoff(ctx context.Context, a Args) (json.RawMessage, error) {
	if err := checkRange(a, "page", 1, 0); err != nil {
		return nil, err
	}
	if err := checkRange(a, "page_size", 1, 250); err != nil {
		return nil, err
	}
	q, err := newQuery(a).str("series").integer("page").integer("page_size").values()
	if err != nil {
		return nil, err
	}
	return s.client.Get(ctx, "/wanted/cutoff", q)
}

func (s *Server) toolQueueList(ctx context.Context, a Args) (json.RawMessage, error) {
	if err := checkRange(a, "page", 1, 0); err != nil {
		return nil, err
	}
	if err := checkRange(a, "page_size", 1, 250); err != nil {
		return nil, err
	}
	q, err := newQuery(a).str("status").integer("series_id").integer("page").integer("page_size").values()
	if err != nil {
		return nil, err
	}
	return s.client.Get(ctx, "/queue", q)
}

func (s *Server) toolQueueDelete(ctx context.Context, a Args) (json.RawMessage, error) {
	id, err := requiredID(a, "id")
	if err != nil {
		return nil, err
	}
	q, err := newQuery(a).boolean("remove_from_client").boolean("delete_files").boolean("blocklist").values()
	if err != nil {
		return nil, err
	}
	return s.client.Delete(ctx, fmt.Sprintf("/queue/%d", id), q)
}

func (s *Server) toolQueueRetry(ctx context.Context, a Args) (json.RawMessage, error) {
	id, err := requiredID(a, "id")
	if err != nil {
		return nil, err
	}
	return s.client.Post(ctx, fmt.Sprintf("/queue/%d/retry", id), nil)
}

func (s *Server) toolQueueSync(ctx context.Context, _ Args) (json.RawMessage, error) {
	return s.client.Post(ctx, "/queue/sync", nil)
}

func (s *Server) toolHistoryList(ctx context.Context, a Args) (json.RawMessage, error) {
	if err := checkRange(a, "page", 1, 0); err != nil {
		return nil, err
	}
	if err := checkRange(a, "page_size", 1, 250); err != nil {
		return nil, err
	}
	q, err := newQuery(a).str("event_type").integer("book_id").integer("series_id").
		str("since").integer("page").integer("page_size").values()
	if err != nil {
		return nil, err
	}
	return s.client.Get(ctx, "/history", q)
}

func (s *Server) toolCalendar(ctx context.Context, a Args) (json.RawMessage, error) {
	if err := checkRange(a, "page", 1, 0); err != nil {
		return nil, err
	}
	if err := checkRange(a, "page_size", 1, 250); err != nil {
		return nil, err
	}
	q, err := newQuery(a).str("series").integer("series_id").integer("page").integer("page_size").values()
	if err != nil {
		return nil, err
	}
	return s.client.Get(ctx, "/calendar", q)
}

func (s *Server) toolNotificationsList(ctx context.Context, a Args) (json.RawMessage, error) {
	if err := checkRange(a, "page", 1, 0); err != nil {
		return nil, err
	}
	if err := checkRange(a, "page_size", 1, 250); err != nil {
		return nil, err
	}
	q, err := newQuery(a).str("event").integer("page").integer("page_size").values()
	if err != nil {
		return nil, err
	}
	return s.client.Get(ctx, "/notifications", q)
}

func (s *Server) toolCommandRun(ctx context.Context, a Args) (json.RawMessage, error) {
	name, err := a.String("name")
	if err != nil {
		return nil, err
	}
	if name == "" {
		return nil, fmt.Errorf("%w: argument \"name\" is required", ErrInvalidParams)
	}
	if !isAllowedCommand(name) {
		return nil, fmt.Errorf("%w: unknown command %q (allowed: %v)", ErrInvalidParams, name, allowedCommands)
	}
	if name == "SearchSeries" && !a.Has("seriesId") {
		return nil, fmt.Errorf("%w: SearchSeries requires seriesId", ErrInvalidParams)
	}
	body, err := buildBody(a,
		fld("name", "string"), fld("seriesId", "int"), fld("bookId", "int"), fld("args", "object"),
	)
	if err != nil {
		return nil, err
	}
	body["name"] = name
	if _, ok := body["args"]; !ok {
		body["args"] = map[string]any{}
	}
	return s.client.Post(ctx, "/command", body)
}

func (s *Server) toolIndexerList(ctx context.Context, _ Args) (json.RawMessage, error) {
	return s.client.Get(ctx, "/indexer", nil)
}

func (s *Server) toolIndexerTest(ctx context.Context, a Args) (json.RawMessage, error) {
	hasID := a.Has("id")
	hasKind := a.Has("kind")
	switch {
	case hasID && hasKind:
		return nil, fmt.Errorf("%w: provide either id (saved indexer) or kind/url (unsaved), not both", ErrInvalidParams)
	case hasID:
		id, err := requiredID(a, "id")
		if err != nil {
			return nil, err
		}
		return s.client.Post(ctx, fmt.Sprintf("/indexer/%d/test", id), nil)
	case hasKind:
		body, err := buildBody(a,
			fld("name", "string"), fld("kind", "string"), fld("url", "string"),
			fld("api_key", "string"), fld("api_path", "string"), fld("categories", "ints"),
			fld("priority", "int"), fld("enabled", "bool"),
			fld("enable_automatic_search", "bool"), fld("enable_interactive_search", "bool"),
			fld("extra", "object"),
		)
		if err != nil {
			return nil, err
		}
		kind, _ := body["kind"].(string)
		switch kind {
		case "torznab", "newznab", "libgen", "zlib_phone":
		default:
			return nil, fmt.Errorf("%w: unknown indexer kind %q", ErrInvalidParams, kind)
		}
		return s.client.Post(ctx, "/indexer/test", body)
	default:
		return nil, fmt.Errorf("%w: provide id (saved indexer) or kind (unsaved indexer)", ErrInvalidParams)
	}
}

func (s *Server) toolCredentialList(ctx context.Context, a Args) (json.RawMessage, error) {
	q, err := newQuery(a).str("kind").values()
	if err != nil {
		return nil, err
	}
	return s.client.Get(ctx, "/credential", q)
}

func (s *Server) toolLoansList(ctx context.Context, a Args) (json.RawMessage, error) {
	if err := checkRange(a, "page", 1, 0); err != nil {
		return nil, err
	}
	if err := checkRange(a, "page_size", 1, 250); err != nil {
		return nil, err
	}
	q, err := newQuery(a).str("state").str("source").integer("credential_id").
		integer("book_id").integer("page").integer("page_size").values()
	if err != nil {
		return nil, err
	}
	return s.client.Get(ctx, "/loans", q)
}

func (s *Server) toolHoldsList(ctx context.Context, a Args) (json.RawMessage, error) {
	q, err := newQuery(a).str("state").str("source").integer("credential_id").values()
	if err != nil {
		return nil, err
	}
	return s.client.Get(ctx, "/holds", q)
}

func (s *Server) toolSourcesList(ctx context.Context, _ Args) (json.RawMessage, error) {
	return s.client.Get(ctx, "/sources", nil)
}
