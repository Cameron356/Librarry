---
name: librarry
description: Use when asked to add, find, monitor, grab or troubleshoot books in Librarry (the Radarr-for-books service) — inspect wanted/queue/search/history, add or update series, grab releases, retry or cancel downloads, run jobs — via the librarry mcp MCP server, the /api/v1 REST API, or the librarry CLI. Covers auth (x-api-key / LIBRARRY_API_KEY_FILE), safe vs destructive calls, and secret handling.
category: self-hosting
---

# Librarry (Radarr-for-books) — agent driver

Librarry is the Go service at `/home/manicca/librarry` (single binary `librarry`):
monitors book series/books, searches indexers (torznab/newznab/libgen/z-lib phone) and
lending sources (Libby, Internet Archive, Hoopla, z-lib), grabs releases into a download
client (SABnzbd/qBittorrent/builtin), verifies/imports files, and serves a web UI, the
`/api/v1` REST API, the `librarry` CLI and an MCP stdio server (`librarry mcp`).

Read [`docs/agent-surfaces.md`](/home/manicca/librarry/docs/agent-surfaces.md) (surfaces,
rules), [`docs/MCP.md`](/home/manicca/librarry/docs/MCP.md) (full tool reference + client
config) and [`docs/openapi.yaml`](/home/manicca/librarry/docs/openapi.yaml) (every
endpoint) before doing anything non-trivial.

## When to use

- "What's missing / what's in the queue / why didn't X download?" → wanted/queue/history.
- "Add <series> / grab <book> / retry failures / cancel that download" → state-changing tools.
- "Is Librarry healthy? What indexers/lending credentials are configured?" → status tools.
- Any request about the Librarry service (distinct from the older Kavita + LazyLibrarian
  stack in the `book-library` skill — check which system the owner means by which URL
  answers).

## How to call it

Librarry must be running (`librarry serve`, or a container; default
`http://127.0.0.1:8787`). Pick the easiest surface:

1. **MCP (preferred when the client has MCP configured):** server command `librarry`,
   args `["mcp"]`; env `LIBRARRY_URL` (default `http://127.0.0.1:8787`) and
   `LIBRARRY_API_KEY` or `LIBRARRY_API_KEY_FILE`. Hermes config:

   ```yaml
   mcp_servers:
     librarry:
       command: "librarry"
       args: ["mcp"]
       env:
         LIBRARRY_URL: "http://127.0.0.1:8787"
         LIBRARRY_API_KEY_FILE: "/home/manicca/.librarry-api-key"
   ```

   In Docker: `docker exec -i -e LIBRARRY_API_KEY_FILE=/config/api-key librarry librarry mcp`
   (`-i`, never `-t`). Tools appear as `mcp_librarry_<tool>` in Hermes.
2. **REST API:** `http://127.0.0.1:8787/api/v1/...` with header `x-api-key: $KEY`.
   Public: `GET /api/v1/system/health` and `POST /api/v1/auth/login` only.
   Errors: `{"error":{"code","message","status","details","request_id"}}`.
3. **CLI (admin setup + local ops):**
   - create a key: `librarry apikey create --name hermes` (prints once)
   - `librarry user list`, `librarry backup`, `librarry restore --list`, `librarry db-info`,
     `librarry doctor`, `librarry config show`, `librarry serve`

Key handling: store the key in a 0600 file and use `LIBRARRY_API_KEY_FILE`; export
`LIBRARRY_API_KEY` only in a process env; never paste the key into chat, logs or
committed files. Writes need an admin-role key.

## Read-only (safe — call freely)

| Tool | Use |
|---|---|
| `system_status` | counts, version, scheduler, auth, health summary — **call first** |
| `system_health` | per-check health report (includes `http_status: 503` when unhealthy) |
| `search` | candidate releases: `{query\|series_id\|book_id, author, limit, mode, indexers}` |
| `series_list` / `series_get` | series catalogue / one series with `books[]` |
| `wanted_missing` / `wanted_cutoff` | missing books / owned-but-below-quality books |
| `queue_list` | active queue; `status: "all"` or `"failed"` for completed/errors |
| `history_list` | events: grabbed, imported, download_failed, verify_failed, … |
| `calendar` / `notifications_list` | new/missing volumes; notification log |
| `indexer_list` / `credential_list` / `sources_list` | config with secrets **masked** |
| `loans_list` / `holds_list` | lending loans and holds |

## Bold (state-changing — confirm before destructive)

- `search_grab {indexer_id, guid}` — queues a release and downloads it. Use the exact
  `indexer_id` + `guid` from `search`; 409 if blocklisted/owned unless `force: true`.
- `series_add {name, author, monitored: true, last_num}` / `series_update {id, …}` —
  409 if the series already exists (then update instead).
- `queue_retry {id}` — only failed/paused items (409 otherwise).
- `queue_sync` — reconcile queue with download clients (safe to repeat).
- `command_run {name, seriesId?, args?}` — names: RefreshSeries, SearchMissing,
  SearchSeries (needs `seriesId`), RSSSync, ImportScan, Backup, HealthCheck, QueueSync,
  NewReleases, LoanSync, ReturnDueLoans, HoldSync. Several need admin.
- `indexer_test {id}` or `{kind, url, api_key, …}` — outbound probe; saved id records
  last_test_ok.
- **`queue_delete {id}` is destructive:** default `delete_files: true` removes the
  work-dir file; `remove_from_client: true` also deletes the download in the client;
  `blocklist: true` blocks the release. Confirm first and pass `delete_files: false`
  if the file should stay.
- REST-only writes (no MCP tool): book/blocklist/downloadclient/credential CRUD, holds,
  loan return/renew/download, settings/config, backups, users/API keys. Don't touch the
  SQLite DB directly — it bypasses validation, history, jobs and WAL durability.

## Recipes

- **Find and grab a missing book:**
  1. `search {query: "<title>", author: "<author>", limit: 10}`
  2. pick a result with `canGrab: true`, `format: "epub"`, sane size; if none, try
     `search` with the title alone (author terms often break AND-matching)
  3. `search_grab {indexer_id, guid, book_id?, series_id?}`
  4. `queue_list` / `history_list` to verify; `queue_sync` if the download client is
     out of step.
- **Add a series and let it search:** `series_add {name, author, monitored: true}`
  → `command_run {name: "SearchSeries", seriesId: <id>}` (or `SearchMissing`).
- **Diagnose "nothing downloads":** `system_health`, `queue_list {status: "all"}`,
  `history_list {event_type: "download_failed"}`, `indexer_list` (masked), then
  `indexer_test {id}` on suspects, then `queue_sync`.
- **Retry failures:** `queue_list {status: "failed"}` → `queue_retry {id}` each.
- **API smoke check:** `curl -s -H "x-api-key: $KEY" http://127.0.0.1:8787/api/v1/system/status`.

## Pitfalls

- **MCP stdout is JSON-RPC only.** Never print banners to stdout from `librarry mcp`;
  logs are stderr (`--verbose` for per-request diagnostics). A TTY (`docker exec -t`)
  corrupts the stream.
- **MCP error semantics:** unknown tool / bad arguments are JSON-RPC `-32602`; API
  failures (401/403/404/409/422/5xx) come back as `isError: true` with JSON text
  `{"ok":false,"error":{...}}`. 403 = "admin role required" — use an admin key.
- **Secrets are masked and stay masked.** Values starting with the mask prefix (`••••`)
  are ignored on update, so sending a GET response back unchanged preserves the secret.
  Never read `secret.key`, the DB or config files to recover credentials.
- **Search query shape matters:** author terms break Newznab AND-matching — if
  `query + author` returns 0, retry with a 2–3 word title only before calling a book
  absent. Check `sources_used` and `errors` in the search response.
- **Repo work:** don't modify `internal/lending/*`, `Dockerfile` or `README.md` unless the
  task says so. Verify with `go build -o librarry ./cmd/librarry`, `go vet ./...`,
  `go test ./...`, and the acceptance suite
  (`cd /home/manicca/book-acquire-tests && BOOK_ACQUIRE_DIR=/home/manicca/librarry python3 acceptance.py /home/manicca/librarry/librarry` → FAIL=0).

## References

- `docs/MCP.md` — transport, error codes, all 24 tools with arguments, Hermes/Claude/Docker setup
- `docs/openapi.yaml` — OpenAPI 3.1 for `/api/v1`
- `docs/agent-surfaces.md` — surfaces table, safe vs state-changing, agent rules
- `docs/PHASE7.md` — Docker, Readarr shim, Torznab, backup/restore
- `book-library` skill — the older Kavita + LazyLibrarian stack and acquisition lore
