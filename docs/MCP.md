# Librarry MCP server (`librarry mcp`)

Librarry ships a **Model Context Protocol** server so AI agents (Hermes, Claude, …) can
drive the service with typed tools instead of shelling out to `curl`.

- **Transport:** stdio — JSON-RPC 2.0, one message per line on stdin/stdout (the MCP
  stdio transport). `stdout` carries JSON-RPC only; diagnostics go to stderr.
- **Protocol:** MCP `2025-06-18` (also negotiates `2025-03-26` and `2024-11-05`).
  Capabilities: `tools` only (no resources/prompts).
- **Implementation:** `internal/mcp` (hand-rolled JSON-RPC, no SDK dependency) +
  `internal/apiclient` (HTTP client for `/api/v1` using `x-api-key`).
- **Server identity:** `serverInfo.name = "librarry"`, `serverInfo.version` = the
  Librarry build version.

Everything the MCP tools do goes through the public `/api/v1` API, so the same auth
rules apply (writes need an admin-role API key; secrets are masked by the server).

## Configuration

The MCP process talks to a **running** Librarry daemon (`librarry serve`).

| Setting | Flag | Environment | Default |
|---|---|---|---|
| Base URL | `--url` | `LIBRARRY_URL` | `http://127.0.0.1:8787` |
| API key | `--api-key` | `LIBRARRY_API_KEY` | — |
| API key file | — | `LIBRARRY_API_KEY_FILE` | — |
| Per-request stderr logs | `--verbose` | — | off (warnings only) |

Precedence: flag > `LIBRARRY_API_KEY` > `LIBRARRY_API_KEY_FILE`; URL falls back to
`http://127.0.0.1:8787`. A URL without a scheme gets `http://`; a trailing `/` is
stripped; a path prefix (e.g. `http://host/librarry` for `api.base_path`) is preserved.
The key file is read and whitespace-trimmed (a trailing newline is fine).

Create an API key (printed once — store it in a 0600 file):

```bash
librarry apikey create --name hermes
# or: POST /api/v1/apikey {"name":"hermes","role":"admin"} with an admin key/session
printf '%s\n' 'lr_…' > ~/.librarry-api-key && chmod 600 ~/.librarry-api-key
```

If no key is configured the server still starts, logs a warning to stderr, and only
public tools (effectively `system_health`) succeed; other calls return a tool error
with `status: 401`.

## Client setup

### Hermes Agent

Add to `~/.hermes/config.yaml`:

```yaml
mcp_servers:
  librarry:
    command: "librarry"          # or /home/manicca/librarry/librarry
    args: ["mcp"]
    env:
      LIBRARRY_URL: "http://127.0.0.1:8787"
      LIBRARRY_API_KEY_FILE: "/home/manicca/.librarry-api-key"
    timeout: 120
    connect_timeout: 30
```

Restart Hermes; the tools are registered as `mcp_librarry_<tool>`. Check with
`hermes mcp test librarry` (or `hermes mcp list`). Use `LIBRARRY_API_KEY_FILE` rather
than an inline key so the secret does not live in `config.yaml`.

### Claude Desktop / Claude Code

`.mcp.json` (project) or `claude_desktop_config.json` (Desktop):

```json
{
  "mcpServers": {
    "librarry": {
      "command": "librarry",
      "args": ["mcp"],
      "env": {
        "LIBRARRY_URL": "http://127.0.0.1:8787",
        "LIBRARRY_API_KEY_FILE": "/home/manicca/.librarry-api-key"
      }
    }
  }
}
```

### Docker

When Librarry runs in a container (e.g. `librarry` or `librarry-staging`), run the MCP
server inside the same container so it shares the network namespace and reaches the
daemon on `http://127.0.0.1:8787`:

```json
{
  "mcpServers": {
    "librarry": {
      "command": "docker",
      "args": [
        "exec", "-i",
        "-e", "LIBRARRY_URL=http://127.0.0.1:8787",
        "-e", "LIBRARRY_API_KEY_FILE=/config/api-key",
        "librarry", "librarry", "mcp"
      ]
    }
  }
}
```

- `-i` is required (keep stdin open); do **not** pass `-t` — a TTY corrupts the
  newline-delimited JSON stream.
- Put the key in a file inside the mounted `/config` volume (0600) and pass
  `LIBRARRY_API_KEY_FILE=/config/api-key`, or pass `-e LIBRARRY_API_KEY=lr_…`.
- `docker exec -i librarry librarry mcp --url http://127.0.0.1:8787` also works when the
  key is baked into the container env.

## Transport details

### Framing

- Requests are newline-delimited JSON-RPC 2.0 messages: exactly one compact JSON object
  per line, no embedded newlines. Blank lines are ignored.
- Responses are written as one line each, immediately (streaming; no buffering until EOF).
- For robustness the server also **accepts** LSP-style `Content-Length: N\r\n\r\n{...}`
  framing on input, but always answers newline-delimited. MCP stdio itself uses
  newline-delimited JSON; send that.
- On stdin EOF the server exits 0. `SIGINT`/`SIGTERM` cancel in-flight work and exit.
- A message that is invalid JSON gets a `-32700` parse error; JSON-RPC batches (arrays)
  are rejected with `-32600` (MCP does not use batching).

### Methods

| Method | Reply | Notes |
|---|---|---|
| `initialize` | result | Returns `protocolVersion` (echoes the client's if one of ours, else `2025-06-18`), `capabilities: {tools: {listChanged: false}}`, `serverInfo`, `instructions` |
| `notifications/initialized` | **none** | Notification; must not be answered |
| `ping` | `{}` | Liveness |
| `tools/list` | `{tools: [{name, description, inputSchema, annotations}]}` | Full tool catalogue; no cursor/pagination |
| `tools/call` | `{content: [{type: "text", text}], isError?}` | `params: {name, arguments}` |
| anything else | error `-32601` | Resources/prompts are not advertised and not implemented |
| any `notifications/*` without `id` | **none** | Ignored (logged at debug) |

### Error model

JSON-RPC error codes used:

| Code | Meaning |
|---|---|
| `-32700` | Parse error (invalid JSON; `id: null`) |
| `-32600` | Invalid request (missing `method`, `jsonrpc != "2.0"`, batch array) |
| `-32601` | Method not found |
| `-32602` | Invalid params — unknown tool, missing/invalid/out-of-range argument, unknown command name |
| `-32603` | Internal error |

Following the MCP tools specification, **protocol errors** (unknown tool, malformed or
invalid arguments) are JSON-RPC `error` responses and never reach the API. **Tool
execution errors** (Librarry API 4xx/5xx, unreachable daemon, transport failure) are
reported as a normal result with `"isError": true`:

```json
{
  "jsonrpc": "2.0", "id": 7,
  "result": {
    "content": [{"type": "text", "text": "{\"ok\":false,\"error\":{\"status\":404,\"code\":\"not_found\",\"message\":\"series not found\",\"request_id\":\"…\"}}"}],
    "isError": true
  }
}
```

Success results carry the Librarry API JSON compacted into the single text block:

```json
{
  "jsonrpc": "2.0", "id": 8,
  "result": {"content": [{"type": "text", "text": "{\"id\":7,\"name\":\"Mistborn\",\"books\":[]}"}]}
}
```

Each tool also publishes MCP `annotations`: `readOnlyHint`, `destructiveHint` and
`idempotentHint`. `queue_delete` is the only tool with `destructiveHint: true`.

## Tool reference

24 tools. All take a JSON object `arguments`; unknown or wrongly-typed arguments are
rejected (`-32602`) rather than forwarded.

| Tool | Access | Maps to |
|---|---|---|
| `system_status` | read | `GET /api/v1/system/status` |
| `system_health` | read | `GET /api/v1/system/health` |
| `search` | read | `GET /api/v1/search` |
| `search_grab` | write | `POST /api/v1/search/grab` |
| `series_list` | read | `GET /api/v1/series` |
| `series_get` | read | `GET /api/v1/series/{id}` |
| `series_add` | write | `POST /api/v1/series` |
| `series_update` | write | `PATCH /api/v1/series/{id}` |
| `wanted_missing` | read | `GET /api/v1/wanted/missing` |
| `wanted_cutoff` | read | `GET /api/v1/wanted/cutoff` |
| `queue_list` | read | `GET /api/v1/queue` |
| `queue_delete` | write (destructive) | `DELETE /api/v1/queue/{id}` |
| `queue_retry` | write | `POST /api/v1/queue/{id}/retry` |
| `queue_sync` | write | `POST /api/v1/queue/sync` |
| `history_list` | read | `GET /api/v1/history` |
| `calendar` | read | `GET /api/v1/calendar` |
| `notifications_list` | read | `GET /api/v1/notifications` |
| `command_run` | write | `POST /api/v1/command` |
| `indexer_list` | read | `GET /api/v1/indexer` |
| `indexer_test` | mixed | `POST /api/v1/indexer/{id}/test` or `POST /api/v1/indexer/test` |
| `credential_list` | read | `GET /api/v1/credential` |
| `loans_list` | read | `GET /api/v1/loans` |
| `holds_list` | read | `GET /api/v1/holds` |
| `sources_list` | read | `GET /api/v1/sources` |

### `system_status`

No arguments. Version/build, uptime, database path/schema/size, counts (`series`,
`books`, `files`, `queue`, `history`, `blocklist`, jobs), scheduler, auth mode, health
summary. Call this first to confirm connectivity.

### `system_health`

No arguments. Runs health checks (database, secret key, directories, backend). With a
valid key the response carries `checks[]`. An unhealthy server still returns the report
with `status: "error"` and an added `"http_status": 503` (not a tool error).

### `search`

Search configured indexers; read-only (nothing is queued).

| Argument | Type | Notes |
|---|---|---|
| `query` | string | Free text (mapped to API `q`). Required unless `series_id` or `book_id` is given |
| `author` | string | Optional author filter |
| `series_id` | integer | Search the books of a series |
| `book_id` | integer | Search for one book |
| `limit` | integer 1–250 | Default 25 |
| `mode` | `interactive` \| `automatic` | Default `interactive` (all candidates); `automatic` applies grab rules |
| `indexers` | integer[] | Restrict to these indexer ids (sent as comma-separated `indexers`) |

Returns `query`, `results[]` (each with `indexer_id`, `guid`, `title`, `author`,
`format`, `size`, `score`, `canGrab`, `reject_reasons`, …), `sources_used`, `errors`,
`elapsed_ms`. Pass a result's `indexer_id` + `guid` to `search_grab`.

### `search_grab`

Grab a release and enqueue it (state-changing; admin key). Body fields:

| Argument | Type | Required |
|---|---|---|
| `indexer_id` | integer | yes |
| `guid` | string | yes |
| `title`, `author`, `format`, `protocol`, `info_hash`, `magnet_url`, `series`, `num`, `query` | string | no |
| `size_bytes`, `series_id`, `book_id` | integer | no |
| `force` | boolean | no — grab even if blocklisted/owned |

`protocol` is `http` \| `nzb` \| `torrent` and must match the indexer kind. Returns the
queue item (HTTP 202, or 200 with `deduplicated: true`); 409 conflict if blocklisted
(`code: blocklisted`) or already owned (`code: owned`).

### `series_list`

| Argument | Type | Notes |
|---|---|---|
| `q` | string | Name substring |
| `monitored` | boolean | |
| `author_id` | integer | |
| `status` | `continuing` \| `ended` \| `unknown` | |
| `sort` | `name` \| `added_at` \| `last_num` | default `name` |
| `order` | `asc` \| `desc` | |
| `page` | integer ≥1 | |
| `page_size` | integer 1–250 | default 50 |

Paginated `{page, page_size, total, items[]}`.

### `series_get`

`id` (integer, required). Returns the series plus `books[]`.

### `series_add`

| Argument | Type | Notes |
|---|---|---|
| `name` | string | required |
| `author` | string | |
| `monitored` | boolean | default false |
| `last_num` | integer | highest volume already known/owned |
| `match` | string[] | title tokens identifying a book in the series |
| `query` | string | override search query |
| `status` | `continuing` \| `ended` \| `unknown` | default `continuing` |
| `library_relpath` | string | relative path inside the library |

409 conflict (`code: series_exists`) when the normalized name already exists.

### `series_update`

`id` (integer, required) plus any subset of the `series_add` fields. PATCH semantics:
only supplied fields change; an empty update is rejected (`-32602`).

### `wanted_missing`

`series` (name or numeric id), `monitored` (boolean, default true — only books of
monitored series), `page`, `page_size`. Lists monitored books with no verified file.

### `wanted_cutoff`

`series`, `page`, `page_size`. Lists owned books below the import quality cutoff
(`reason`: `non-epub`, `low_pages`, `media_errors`).

### `queue_list`

| Argument | Type | Notes |
|---|---|---|
| `status` | `active` (default), `all`, or one of `pending`, `queued`, `searching`, `downloading`, `importing`, `completed`, `failed`, `missing`, `nopick`, `cancelled`, `paused` | |
| `series_id` | integer | |
| `page`, `page_size` | integer | `page_size` 1–250 |

### `queue_delete`

Cancels a queue item — **destructive**, admin key required.

| Argument | Type | Default | Effect |
|---|---|---|---|
| `id` | integer | required | queue row |
| `remove_from_client` | boolean | false | remove the download from its client first; if that fails the call errors (500) and the queue row is left unchanged |
| `delete_files` | boolean | **true** | delete the work-dir file (only when under the work dir) |
| `blocklist` | boolean | false | add the release to the blocklist |

Returns `{"ok":true}` (HTTP 204 on the API).

### `queue_retry`

`id` (integer, required). Only `failed` or `paused` items can be retried; otherwise the
API answers 409 (`code: not_failed`) which surfaces as a tool error.

### `queue_sync`

No arguments. Enqueues the `QueueSync` job; safe to repeat (deduplicates onto the queued
job, 200 with `deduplicated: true`).

### `history_list`

`event_type` (one of `grabbed`, `download_failed`, `imported`, `import_failed`,
`verify_failed`, `deleted`, `renamed`, `blocked`, `search`), `book_id`, `series_id`,
`since` (RFC3339), `page`, `page_size`.

### `calendar`

`series` (name or numeric id), `series_id`, `page`, `page_size`. New/missing volumes of
monitored series.

### `notifications_list`

`event` (string filter), `page`, `page_size`. Recorded notification events.

### `command_run`

Enqueues a job. The tool validates `name` locally against the API's allowed list before
calling the API.

| Argument | Type | Notes |
|---|---|---|
| `name` | enum | required — see below |
| `seriesId` | integer | series-scoped jobs; **required** for `SearchSeries` |
| `bookId` | integer | book-scoped jobs |
| `args` | object | job-specific arguments (whitelisted per job) |

Allowed `name` values (camelCase `seriesId`/`bookId`, matching the API body):

`RefreshSeries`, `SearchMissing`, `SearchSeries`, `RSSSync`, `ImportScan`, `Backup`,
`HealthCheck`, `QueueSync`, `NewReleases`, `LoanSync`, `ReturnDueLoans`, `HoldSync`.

Admin role is required for `RefreshSeries`, `Backup`, `HealthCheck`, `NewReleases`,
`LoanSync`, `ReturnDueLoans`, `HoldSync`. `SearchSeries` is stored as `SearchMissing`
and requires `seriesId`. Allowed `args` per job (anything else → API 422, surfaced as a
tool error):

| Job(s) | Allowed `args` |
|---|---|
| `SearchMissing`, `SearchSeries`, `RSSSync`, `NewReleases` | `grab` (bool), `limit` (int), `query` (string) |
| `RefreshSeries` | `force` (bool) |
| `ImportScan` | `path` (string) |
| `LoanSync`, `HoldSync` | `credentialId` (int), `dryRun` (bool) |
| `ReturnDueLoans` | `loanId` (int), `dryRun` (bool) |

Returns the job (HTTP 202, or 200 when deduplicated).

### `indexer_list`

No arguments. Returns `{items: [...]}` with `api_key` masked.

### `indexer_test`

Test connectivity/reachability.

- **Saved indexer:** pass `id` only → `POST /indexer/{id}/test` (records `last_test_ok`).
- **Unsaved config:** pass `kind` (`torznab` \| `newznab` \| `libgen` \| `zlib_phone`)
  and optional `name`, `url`, `api_key`, `api_path`, `categories` (int[]), `priority`,
  `enabled`, `enable_automatic_search`, `enable_interactive_search`, `extra` (object) →
  `POST /indexer/test`.
- Passing both `id` and `kind`, or neither, is rejected (`-32602`).

Returns `{ok, message, elapsed_ms, details}`. May take several seconds (outbound HTTP).

### `credential_list`

`kind` (string filter, e.g. `libby`, `ia`, `hoopla`, `zlib`). Returns credentials with
**secrets masked**: `secret_mask`, `secret_set`, `secret_fields`, `settings`, `status`,
`quota`, `priority`, `enabled`. Secret values are never returned.

### `loans_list`

`state` (`active` \| `returned` \| `expired` \| `failed`), `source`, `credential_id`,
`book_id`, `page`, `page_size`.

### `holds_list`

`state`, `source`, `credential_id`.

### `sources_list`

No arguments. Supported lending source kinds with schema fields, capabilities, status and
quota per configured credential (no secrets).

## Example session

```text
→ {"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-06-18","capabilities":{},"clientInfo":{"name":"demo","version":"1"}}}
← {"jsonrpc":"2.0","id":1,"result":{"capabilities":{"tools":{"listChanged":false}},"instructions":"…","protocolVersion":"2025-06-18","serverInfo":{"name":"librarry","version":"0.2.0"}}}
→ {"jsonrpc":"2.0","method":"notifications/initialized"}
→ {"jsonrpc":"2.0","id":2,"method":"tools/list","params":{}}
← {"jsonrpc":"2.0","id":2,"result":{"tools":[{"name":"system_status","description":"…","inputSchema":{"type":"object","properties":{},"additionalProperties":false},"annotations":{"readOnlyHint":true,"destructiveHint":false,"idempotentHint":true,"openWorldHint":false}}, …]}}
→ {"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"search","arguments":{"query":"mistborn","author":"Sanderson","limit":5}}}
← {"jsonrpc":"2.0","id":3,"result":{"content":[{"type":"text","text":"{\"query\":\"mistborn\",\"results\":[…],\"sources_used\":[\"nzbgeek\"],\"errors\":[],\"elapsed_ms\":812}"}]}}
→ {"jsonrpc":"2.0","id":4,"method":"tools/call","params":{"name":"search_grab","arguments":{"indexer_id":1,"guid":"https://…"}}}
← {"jsonrpc":"2.0","id":4,"result":{"content":[{"type":"text","text":"{\"id\":42,\"book_id\":12,\"series\":\"Mistborn\",\"status\":\"queued\",…}"}]}}
→ {"jsonrpc":"2.0","id":5,"method":"tools/call","params":{"name":"series_get","arguments":{"id":999}}}
← {"jsonrpc":"2.0","id":5,"result":{"content":[{"type":"text","text":"{\"ok\":false,\"error\":{\"status\":404,\"code\":\"not_found\",\"message\":\"series not found\",\"request_id\":\"…\"}}"}],"isError":true}}
→ {"jsonrpc":"2.0","id":6,"method":"tools/call","params":{"name":"nope","arguments":{}}}
← {"jsonrpc":"2.0","id":6,"error":{"code":-32602,"message":"unknown tool: nope"}}
```

Try it from a shell:

```bash
printf '%s\n%s\n' \
  '{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-06-18"}}' \
  '{"jsonrpc":"2.0","id":2,"method":"tools/list"}' | librarry mcp | head -2
```

## Security notes

- Never put raw keys in MCP client configuration files that are shared or committed;
  prefer `LIBRARRY_API_KEY_FILE` pointing at a 0600 file.
- The server never sends the API key anywhere except the configured Librarry URL
  (`x-api-key` header), never logs it, and never includes it in tool output.
- Tools that read credentials/indexers return only masked metadata.
- `queue_delete` and `search_grab` mutate state; confirm with the user before calling
  them destructively.
- Requests to the API time out after 120 seconds; the MCP server does not implement
  progress notifications or cancellation propagation beyond HTTP request cancellation on
  shutdown.

## Limitations

- Tools only (no `resources/*`, `prompts/*`, `sampling`, `roots`, or `listChanged`).
- No cursor pagination for `tools/list` (the list is static and small).
- No MCP HTTP/SSE transport — stdio only.
- Admin-only operations without an MCP tool (user management, config/settings writes,
  credential/secret writes, backup/restore) are available through the REST API and CLI.
