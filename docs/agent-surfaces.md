# Agent surfaces & operating Librarry as an AI agent

Librarry is a **Radarr-for-books** service: one Go binary (Go 1.27) that tracks book
series and books, searches indexers (torznab/newznab/libgen/z-lib phone) and lending
sources (Libby, Internet Archive, Hoopla, z-lib), grabs releases into a download client
(SABnzbd/qBittorrent/builtin), verifies and imports the files, and serves a web UI,
a REST API (`/api/v1`), a CLI (`librarry`) and an MCP stdio server (`librarry mcp`).

This page lists every surface an agent can use and the rules for using them safely.

## Surfaces at a glance

| Surface | Entry point | Best for | Reference |
|---|---|---|---|
| **MCP stdio server** | `librarry mcp` (command) | Tool-calling agents (Hermes, Claude, …): 24 typed tools mapped to `/api/v1` | [`docs/MCP.md`](MCP.md) |
| **REST API** | `http://127.0.0.1:8787/api/v1` + `x-api-key` header (or session cookie) | any HTTP client; full CRUD surface | [`docs/openapi.yaml`](openapi.yaml) |
| **CLI** | `librarry <cmd>` | admin setup with no API equivalent: `apikey create`, `user add`, `config`, `backup`/`restore`, `db-*`, `doctor`, `serve` | `librarry --help`, `docs/PHASE7.md` |
| **Agent skill** | `agents/skills/librarry/SKILL.md` | copy into `~/.hermes/skills/` for Hermes guidance | that file |

Environment used by MCP (and any HTTP helper):

| Variable | Default | Meaning |
|---|---|---|
| `LIBRARRY_URL` | `http://127.0.0.1:8787` | Base URL of the daemon (may include an API `base_path`) |
| `LIBRARRY_API_KEY` | — | API key sent as `x-api-key` |
| `LIBRARRY_API_KEY_FILE` | — | File containing the API key (used when `LIBRARRY_API_KEY` is unset) |

Create a key once with `librarry apikey create --name hermes` (the key is printed once;
store it in a 0600 file and point `LIBRARRY_API_KEY_FILE` at it, or export
`LIBRARRY_API_KEY` in the client's env block). Verify with `system_status` or
`GET /api/v1/system/status`.

## Repo map

| Path | What it is |
|---|---|
| `internal/api/` | `/api/v1` handlers; `server.go` wires every route (source of truth for paths/methods) |
| `internal/cli/` | cobra CLI: `serve`, `user`, `apikey`, `config`, `backup`/`restore`, `db-*`, `doctor`, `watch`, `mcp` |
| `internal/mcp/` | MCP stdio server: JSON-RPC transport + Librarry tool set |
| `internal/apiclient/` | Minimal HTTP client for `/api/v1` (x-api-key), shared by the MCP server |
| `internal/store/`, `internal/jobs/`, `internal/search/`, `internal/lending/` | storage, job engine, search, lending providers |
| `agents/skills/librarry/SKILL.md` | copy-paste Hermes skill for this service |
| `web/` | embedded Vite+TypeScript UI |

## Build & verify

```bash
go build -o librarry ./cmd/librarry
go vet ./...
go test ./...
# black-box CLI acceptance suite:
cd /home/manicca/book-acquire-tests && BOOK_ACQUIRE_DIR=/home/manicca/librarry \
  python3 acceptance.py /home/manicca/librarry/librarry   # FAIL=0 required
```

## Safe (read-only) vs state-changing

Read-only — call freely:

| MCP tool | Endpoint |
|---|---|
| `system_status`, `system_health` | `GET /system/status`, `GET /system/health` |
| `search` | `GET /search` |
| `series_list`, `series_get` | `GET /series`, `GET /series/{id}` |
| `wanted_missing`, `wanted_cutoff` | `GET /wanted/missing`, `GET /wanted/cutoff` |
| `queue_list`, `history_list`, `calendar` | `GET /queue`, `GET /history`, `GET /calendar` |
| `notifications_list` | `GET /notifications` |
| `indexer_list`, `credential_list`, `sources_list` | `GET /indexer`, `GET /credential`, `GET /sources` |
| `loans_list`, `holds_list` | `GET /loans`, `GET /holds` |

State-changing — confirm intent first (writes need an admin-role key):

| MCP tool | Effect |
|---|---|
| `search_grab` | queues a release and sends it to the download client (202) |
| `series_add`, `series_update` | creates/updates monitoring (409 conflict if the series exists) |
| `queue_delete` | **destructive**: cancels a queue row; `remove_from_client` also deletes the download in the client; `delete_files` (default true) removes the work-dir file; `blocklist` blocks the release |
| `queue_retry`, `queue_sync` | requeue a failed/paused item; reconcile queue with download clients |
| `command_run` | enqueues a job (`Backup`, `SearchMissing`, `SearchSeries`, `RSSSync`, `ImportScan`, `RefreshSeries`, `HealthCheck`, `QueueSync`, `NewReleases`, `LoanSync`, `ReturnDueLoans`, `HoldSync`); several require admin |
| `indexer_test` | makes an outbound request to an indexer; for a saved id it records `last_test_ok` |

REST-only writes (not exposed as MCP tools): book create/patch/delete, blocklist
create/delete, download client and credential CRUD, hold create/delete/borrow, loan
return/renew/download/delete, notification settings, system settings/config, backups,
user/API-key management. Prefer inspecting with read-only tools, stating what you will
change, and acting once.

Guidance:
- Never call `queue_delete` with `remove_from_client=true` or series deletion
  (`force=true`) without explicit confirmation — both destroy downloads/tracking data.
- `queue_delete` defaults `delete_files=true`. Pass `delete_files=false` when you only
  want to cancel the row and keep the file.
- Long searches/tests can take tens of seconds; the HTTP client timeout is 120 s.
- Credentials and indexers always come back **masked** (`••••` prefix). Masked values
  sent back on update are ignored, so round-tripping a GET response is safe.

## Rules for agents

- **No secrets in output.** Never print or log API keys, passwords, session cookies or
  the contents of `LIBRARRY_API_KEY_FILE`. Tool output already masks secrets — don't try
  to unmask them (don't read `secret.key`, the SQLite DB, or config files for credentials).
- **Prefer the API/MCP over touching the database.** Direct SQLite writes bypass
  validation, history, jobs and WAL durability. Reading the DB is never necessary for an
  agent task here.
- **MCP stdout is JSON-RPC only.** Never print banners/logs to stdout in `librarry mcp`;
  diagnostics go to stderr (`--verbose` enables per-request logs).
- **Errors:** REST failures use the envelope
  `{"error":{"code":"not_found","message":"series not found","status":404,"details":{...},"request_id":"..."}}`.
  MCP reports protocol errors (unknown method `-32601`, unknown tool/bad arguments
  `-32602`, parse error `-32700`, invalid request `-32600`) as JSON-RPC `error`, and
  execution failures (API 4xx/5xx, unreachable server) as a tool result with
  `isError: true` whose text is `{"ok":false,"error":{"status":...,"code":...,"message":...}}`.
- **Write scope when hacking on this repo:** don't modify `internal/lending/*`,
  `Dockerfile` or `README.md` unless that is your task; run the build/vet/test commands
  above before claiming success.

## Quick recipes (MCP tool args)

- "What's missing?" → `wanted_missing {series: "<name>", page_size: 50}` then
  `search {query: "<title>", author: "<author>"}` → `search_grab {indexer_id, guid}`.
- "Add a series" → `series_add {name, author, monitored: true, last_num: N}` then
  `command_run {name: "SearchMissing", args: {grab: false}}` or
  `command_run {name: "SearchSeries", seriesId: <id>}`.
- "Why is nothing downloading?" → `system_health`, `queue_list {status: "all"}`,
  `history_list {event_type: "download_failed"}`, `indexer_list`, then `queue_sync`.
- "Retry failures" → `queue_list {status: "failed"}` → `queue_retry {id}`.

## Read more

- [`docs/MCP.md`](MCP.md) — MCP transport, client setup (Hermes, Claude, Docker), full tool reference
- [`docs/openapi.yaml`](openapi.yaml) — OpenAPI 3.1 contract for `/api/v1`
- [`agents/skills/librarry/SKILL.md`](../agents/skills/librarry/SKILL.md) — Hermes skill
- `docs/PHASE*.md` — implementation specs and notes
