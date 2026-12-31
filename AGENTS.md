# AGENTS.md — working with Librarry

Librarry is a **Radarr-for-books** service: a single Go 1.27 binary that tracks book
series and books, searches indexers (torznab/newznab, libgen, z-lib phone) and
lending sources (Libby, Internet Archive, Hoopla, z-lib), grabs into a download
client (SABnzbd / qBittorrent / builtin), verifies and imports files, and serves a
web UI, a REST API (`/api/v1`), a CLI (`librarry`) and an MCP stdio server
(`librarry mcp`).

Full agent reference (every surface, tool list, safe vs state-changing tables,
recipes): **`docs/agent-surfaces.md`**. MCP details: `docs/MCP.md`. API contract:
`docs/openapi.yaml`. Hermes skill: `agents/skills/librarry/SKILL.md`.

## Surfaces

| Surface | Entry point | Use for |
|---|---|---|
| MCP stdio | `librarry mcp` — env `LIBRARRY_URL` (default `http://127.0.0.1:8787`), `LIBRARRY_API_KEY` or `LIBRARRY_API_KEY_FILE` | 24 typed tools mapped to `/api/v1`: system_status/health, search, search_grab, series_list/get/add/update, wanted_missing/cutoff, queue_list/delete/retry/sync, history_list, calendar, notifications_list, command_run, indexer_list/test, credential_list (masked), loans_list, holds_list, sources_list |
| REST API | `http://<host>:8787/api/v1` + `x-api-key` header (or session cookie) | full CRUD surface (see OpenAPI) |
| CLI | `librarry <cmd>` | admin-only setup with no API equivalent: `apikey create`, `user add`, `config`, `backup`/`restore`, `db-*`, `doctor`, `serve` |

Create an API key once with `librarry apikey create --name hermes` (printed once;
store in a 0600 file → `LIBRARRY_API_KEY_FILE`, or export `LIBRARRY_API_KEY`).

Docker: `docker exec -i -e LIBRARRY_URL=http://127.0.0.1:8787 -e LIBRARRY_API_KEY=… \
  librarry librarry mcp` (MCP is stdio; stdout is JSON-RPC only, logs go to stderr).

## Build & verify (required before claiming success)

```bash
go build -o librarry ./cmd/librarry
go vet ./...
go test ./...
curl -s http://127.0.0.1:8787/api/v1/system/health
```

- The UI (`web/dist`) is committed and embedded via `web/embed.go` — `go build`
  needs no Node. Rebuild UI: `cd web && npm run build`.
- E2E (browser): `cd web && npm run e2e` (Playwright, boots a temp server).
- TypeScript check: `cd web && npm run typecheck`.
- CLI parity acceptance suite (frozen Python oracle `/home/manicca/book-acquire`):
  `cd /home/manicca/book-acquire-tests && BOOK_ACQUIRE_DIR=<repo> python3 acceptance.py <repo>/librarry`
  → must end `FAIL=0`.

## Safety rules for agents

- **Read-only by default**: inspect with `system_status`, `system_health`,
  `wanted_missing`, `search`, `queue_list`, `history_list`, `indexer_list`, ….
- **Confirm before state-changing calls** (writes need an admin-role key):
  `search_grab`, `series_add`/`series_update`, `queue_delete` (destructive with
  `remove_from_client`/`delete_files`), `queue_retry`, `queue_sync`,
  `command_run`, `indexer_test`.
- **Never print secrets**: API keys, passwords, session cookies, `secret.key`,
  `LIBRARRY_API_KEY_FILE` contents. Credentials/indexers are returned masked
  (`••••…`); masked values sent back on update are ignored.
- **Prefer the API/MCP over SQLite.** Direct DB writes bypass validation, history,
  jobs and WAL durability.
- Errors: REST uses the envelope `{"error":{"code","message","status","details","request_id"}}`;
  MCP returns JSON-RPC errors for protocol problems and `isError:true` tool results
  for execution failures.
- When editing this repo, don't touch `internal/lending/*`, `Dockerfile` or
  `README.md` unless that is your task; another agent may be working in the tree
  (check `git status`).

## Map

| Path | What |
|---|---|
| `internal/api/` | `/api/v1` handlers; `server.go` wires all routes |
| `internal/cli/` | cobra CLI (`serve`, `user`, `apikey`, `config`, `backup`/`restore`, `db-*`, `doctor`, `watch`, `mcp`, `browser-check`, …) |
| `internal/mcp/`, `internal/apiclient/` | MCP stdio server + HTTP client |
| `internal/store/`, `internal/jobs/`, `internal/search/`, `internal/indexers/`, `internal/downloadclients/`, `internal/grab/`, `internal/lending/`, `internal/hardcover/`, `internal/ingest/`, `internal/kavita/`, `internal/notify/` | core service packages |
| `internal/lending/browser/` | Playwright (playwright-go) headless fallback for Libby |
| `web/` | embedded Vite+TypeScript SPA (+ `web/e2e` Playwright tests, `web/scripts/screenshots.mjs`) |
| `docs/PHASE*.md`, `docs/PHASE7.md` | specs/notes per phase |
| `agents/skills/librarry/SKILL.md` | copy-paste Hermes skill |
