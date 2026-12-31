# Phase 7 — Packaging + *arr fit (Docker, Readarr shim, Torznab provider, backup/restore)

Status: implemented 2026-12-31. Build: `go build`, `go vet`, `go test ./...`,
acceptance suite green; `docker build` verified locally.

## What shipped

| Area | Files | Summary |
|---|---|---|
| Docker packaging | `Dockerfile`, `.dockerignore`, `docker-compose.yml`, `config.example.toml` | Multi-stage build (Go 1.27 builds static CGO-free binary with embedded `web/dist`; runtime `alpine:3.22` + ca-certificates + tzdata + busybox wget). Non-root uid/gid 10001, `ENTRYPOINT ["/usr/local/bin/librarry"]`, `CMD ["serve"]`, `VOLUME ["/config","/books","/downloads"]`, `EXPOSE 8787`, `HEALTHCHECK` on public `/api/v1/system/health`. Works with env only or a mounted `/config/librarry.toml`. |
| Readarr API shim | `internal/api/readarr.go`, routes in `internal/api/server.go` | Prowlarr `Add Application → Readarr` subset. Mounted unambiguously at `/readarr/api/v1/*` and dual-dispatched on `/api/v1/*` for Prowlarr/Readarr UA (or `?readarr=1`, `X-Librarry-Readarr: 1`) without changing native `/api/v1/indexer` shapes. Admin API key via `X-Api-Key`. |
| Torznab provider | `internal/api/torznab_provider.go`, route in `internal/api/server.go` | `GET /torznab/api` with `t=caps`, `t=search`, `t=booksearch`; RSS 2.0 + `torznab:attr`; query/header/cookie API key auth; `cat`/`limit`/`offset`. |
| Backup/restore | `internal/jobs/handlers.go` (`RunBackup`), `internal/cli/phase7.go`, `internal/cli/cli.go` | Existing `Backup` job/API/scheduler refactored into shared `jobs.RunBackup`; new `librarry backup` CLI; new `librarry restore` (`--from`, `--key`, `--no-key`, `--yes`, `--dry-run`, `--list`, `--json`) with serve-lock guard, `integrity_check`, schema check, pre-restore preservation, atomic 0600 writes. |
| Tests | `internal/api/phase7_test.go` | `httptest` coverage for Readarr shim (auth, status, profile lists, schema fields, test, create/list/get/update/delete, masked key preservation, synced indexer usable in search, dual dispatch) and Torznab provider (caps/search/booksearch, auth, errors, RSS attrs). |
| Docs | `README.md`, `docs/PHASE7.md` | Install (binary/Docker/compose), serve/UI, upgrade, backup/restore, Prowlarr setup, Torznab URL, config reference, phase summary. |

## Prowlarr Readarr app sync — what Prowlarr actually sends

Researched against Prowlarr `develop` source
(`src/NzbDrone.Core/Applications/Readarr/{Readarr,ReadarrV1Proxy,ReadarrIndexer,ReadarrField,ReadarrSettings}.cs`
and `ApplicationBase.cs` / `ApplicationService.cs`).

### Auth and base URL

- Header `X-Api-Key: <app API key>` (Go header lookup is case-insensitive; the
  shim also accepts `x-api-key` and `Authorization: Bearer`).
- Base URL is user-configured ("Readarr Server"). Recommend
  `http://librarry:8787/readarr` so requests hit `/readarr/api/v1/*`; Prowlarr
  appends `/api/v1/...`. (Its User-Agent is `Prowlarr/<version>`, which also
  triggers dual dispatch on `/api/v1/*` if the base URL has no `/readarr`.)
- Optional app basic-auth fields are not needed by the shim.

### Calls Prowlarr makes

| Prowlarr method | Route | When | Request/response notes |
|---|---|---|---|
| `TestConnection` | `POST /indexer/test` | App **Test** / save | Body is a `ReadarrIndexer` for a synthetic "Test" indexer (implementation `Newznab`, all Newznab categories). Fields carry `baseUrl` = `<ProwlarrUrl>/0/`, `apiPath` = `/api`, `apiKey` = Prowlarr's API key, `categories`. Shim performs GET `<baseUrl><apiPath>?t=caps&apikey=...`; 2xx + `<caps` (or JSON categories) → 200, otherwise 400 with Readarr-style validation error array. |
| `GetIndexerSchema` | `GET /indexer/schema` | First add/update, cached 7 days | Must return an array containing `Implementation: "Newznab"` and `"Torznab"` entries. Each entry's `fields` must include the names Prowlarr copies: `baseUrl`, `apiPath`, `apiKey`, `categories`, `minimumSeeders`, `seedCriteria.seedRatio`, `seedCriteria.seedTime`, `seedCriteria.discographySeedTime`, `rejectBlocklistedTorrentHashesWhileGrabbing` (the code dereferences `baseUrl`/`apiPath`/`apiKey`/`categories`/`minimumSeeders`/`seedCriteria.seedRatio`/`seedCriteria.seedTime`; missing → NRE). |
| `GetIndexers` | `GET /indexer` | Every sync | JSON **array** (not `{items}`). Prowlarr filters `implementation` in `Newznab|Torznab`, reads `fields.name=="baseUrl"` / `apiKey`, and matches `AppIndexerRegex = /(\d{1,3})(?:/(?:api)?/?)?$` on `baseUrl` to recover its own indexer ID. Shim therefore preserves the original `baseUrl` (e.g. `http://prowlarr:9696/1/`), `apiPath`, and `categories` verbatim per row; `apiKey` is masked `********` like real Readarr (the baseUrl regex is the primary mapping key). |
| `AddIndexer` | `POST /indexer` (retries `?forceSave=true` on 400/validation) | New indexer | Body: `{id:0, name:"<name> (Prowlarr)", implementation:"Torznab"|"Newznab", configContract:"...Settings", enableRss, enableAutomaticSearch, enableInteractiveSearch, priority, tags:[], fields:[{name,value,type,advanced,section,hidden}...]}` with `baseUrl = <ProwlarrUrl>/<indexerId>/`, `apiPath="/api"`, `apiKey=<prowlarr key>`, `categories=[...supported sync categories]`. Response must be the indexer JSON incl. `id` (2xx). |
| `GetIndexer` | `GET /indexer/{id}` | Update check | 404 when gone (`GetIndexer` catches NotFound → null). |
| `UpdateIndexer` | `PUT /indexer/{id}` (retries `?forceSave=true` on 400) | Full Sync changes | Same `ReadarrIndexer` body; shim preserves stored API key if the incoming `apiKey` is `********`/empty, updates name/priority/categories/baseUrl/extra fields. |
| `RemoveIndexer` | `DELETE /indexer/{id}` | Indexer removed / no longer matches sync categories | 2xx expected (204). |

Prowlarr's Readarr app does **not** currently call rootfolder/qualityprofile/
languageprofile/metadataprofile; the shim still serves them as JSON arrays with
default entries because they are part of the Readarr v1 app-sync surface used
by other clients / older versions (`GET /rootfolder`, `/qualityprofile`,
`/languageprofile`, `/metadataprofile`). `GET /system/status` returns the normal
Librarry status object (includes `version`; `ReadarrStatus` only reads
`Version`).

### Mapping synced indexers into Librarry

`POST/PUT /indexer` stores a real `indexers` row:

- `kind`: `torznab` or `newznab` (from `implementation`).
- `url`: `baseUrl` + `apiPath` (e.g. `http://prowlarr:9696/1/api`), which the
  existing `internal/indexers/torznab` client uses directly.
- `api_key`: Prowlarr's push key; `categories`: JSON int array from
  `fields.categories`; `priority`: Readarr priority; `enabled=true`,
  `enable_automatic_search`/`enable_interactive_search` from the body (default
  true if all three search flags were false).
- `extra` JSON: `readarr: true`, `readarr_base_url`, `readarr_api_path`,
  `readarr_implementation`, `readarr_protocol`, `readarr_fields` (non-secret
  sync fields echoed back on GET), `prowlarr_indexer_id` (parsed from baseUrl),
  `protocol`.

No DB migration is needed (uses the existing `indexers.extra` JSON column).
Synced rows are immediately picked up by `/api/v1/search`, interactive search,
RSS/NewRelease/SearchMissing jobs and the Torznab provider.

Shim implementation detail: native `/api/v1/indexer` GET/POST/PUT and
`/indexer/test` detect Readarr shape via Prowlarr/Readarr User-Agent,
`?readarr=1`, `X-Librarry-Readarr: 1`, or body featuring
`implementation`+`fields`; otherwise the existing handlers run unchanged.

## Torznab provider shapes

`GET /torznab/api?apikey=<key>`:

- `t=caps`:
  `<caps><server title="Librarry" version="..."/><limits max="100" default="50"/><searching><search available="yes" supported="yes" supportedParams="q,author"/><booksearch available="yes" supported="yes" supportedParams="q,title,author"/>...<categories><category id="3000"...><category id="7000" name="Books">...` (7000 + 7010 Mags, 7020 EBook, 7030 Comics, 7040 Technical, 7050 Other, 7060 Unknown; 3030 Audiobook).
- `t=search&q=...`, `t=booksearch&title=...&author=...`: runs
  `search.Engine` in interactive mode over all enabled indexers (libgen, synced
  torznab/newznab, etc.). Supports `cat`, `limit` (1..100 default 50), `offset`.
- Response: RSS 2.0 channel + items with `title`, `guid`, `link`, `comments`
  (info URL), `pubDate`, `size`, `category`, `enclosure`, and `torznab:attr`s:
  `category`, `size`, `author`, `booktitle`, `year`, `language`, `format`,
  `indexer`, `infohash`, `magneturl` (when a magnet), `seeders`, `peers`,
  `grabs`, `downloadvolumefactor=0`, `uploadvolumefactor=1`.
- Errors: `<error code="100" description="Invalid API key"/>` HTTP 401; missing/
  unsupported `t` or missing query → HTTP 400 `<error code="201" .../>`.
- Auth: `?apikey=`, `X-Api-Key`, `Authorization: Bearer`, or session cookie;
  any valid Librarry API key.
- Mounted at `/torznab/api` and (when `api.base_path` is set)
  `<base_path>/torznab/api`.

## Docker verification (local)

`docker build -t librarry:phase7 .` succeeded from `golang:1.27-alpine` +
`alpine:3.22` (image ~38.5 MiB compressed / 41.9 MB listed). Runtime smoke with
`-e LIBRARRY_API_KEY=smoke-key -v lr-smoke-config:/config -p 18787:8787`:

- `docker exec ... /usr/local/bin/librarry --version` → `0.2.0`; process uid
  `10001(librarry) gid 10001(librarry)`.
- `GET /api/v1/system/health` → `{"status":"ok","version":"0.2.0"}`.
- `GET /api/v1/system/status` → schema_version 4, DB at `/config/librarry.db`.
- `GET /readarr/api/v1/rootfolder` and `/readarr/api/v1/indexer/schema` →
  expected arrays; `GET /torznab/api?t=caps&apikey=smoke-key` → caps XML.
- `CMD ["serve"]` started cleanly with no mounted config (env defaults
  `BOOK_ACQUIRE_HOME=/config`, `BOOK_ACQUIRE_LIBRARY_DIR=/books`,
  `BOOK_ACQUIRE_API_LISTEN=0.0.0.0:8787`).

Compose/run commands are in `README.md`; `.dockerignore` excludes `.git`, the
local binary, DB files, `web/node_modules` and host `config/books/downloads`.

## Backup/restore verification

- Existing `Backup` job handler now calls exported
  `jobs.RunBackup(ctx, db, cfg, now, logf)`; job/API/scheduler behaviour and
  pruning (`backup.keep`, `librarry-YYYYMMDD-HHMMSS.db` +
  `-secret.key`) unchanged; `internal/jobs` tests pass.
- New `librarry backup [--json]` writes the pair without a running server.
- New `librarry restore` verified: `--list`, `--dry-run`, `--yes` restore with
  key, preservation of previous `librarry.db`/`secret.key` as
  `*.pre-restore-<timestamp>`, and rejection of a non-SQLite file (exit 1).
  `--no-key` skips key restore. The command refuses while `serve.lock` is held
  by a running `serve` (flock check).

## Tests added (`internal/api/phase7_test.go`)

- `TestReadarrShimProwlarrSync`: auth required; status version; `/readarr` and
  `/api/v1` profile list arrays; schema has Newznab+Torznab and all sync fields;
  `POST /indexer/test` probes caps (200 ok, 400 bad URL); `POST /indexer`
  creates row (kind torznab, url baseUrl+apiPath, key, flags, readarr extra,
  prowlarr_indexer_id=1) and returns masked apiKey + original baseUrl; synced
  indexer used by `GET /api/v1/search?indexers=...` returns the stub hit;
  `GET /indexer` array shape; Prowlarr UA on `/api/v1/indexer` returns array
  while native shape stays `{items}`; GET/PUT (masked key preserved, priority/
  categories updated)/DELETE and 404 after delete; Prowlarr-UA POST dual
  dispatch.
- `TestTorznabProviderCapsAndSearch`: caps requires key (401), caps XML fields
  (server, limits, search+booksearch, books category), header auth, `t=search`
  returns RSS item with title/guid/link/format/author/category attrs,
  `t=booksearch` with title+author returns items, missing/unsupported `t` → 400.
- Full suite `go test ./...`, `go vet ./...`, build and black-box acceptance
  suite remain green.

## Known gaps / notes

- Readarr shim implements the indexer-sync subset plus profile/rootfolder
  lists; it is not a general Readarr replacement (no authors/books/queue/
  history/command endpoints for Readarr clients).
- Prowlarr's Readarr app auth is API-key only here; app-level basic auth
  username/password (advanced Readarr settings) is not enforced.
- `GET /indexer/schema` returns the Torznab/Newznab templates and sync fields
  only; other Readarr fields are omitted (Prowlarr copies only syncFields).
- Torznab `t=get` download endpoint is not implemented (caps/search/booksearch
  only, per phase scope); items link to the underlying indexer/info URL.
- Torznab search uses interactive scoring (blocklisted/owned flags do not hide
  results) and does not filter results by `cat` beyond passing categories to
  indexers; all enabled indexers are queried.
- Docker image build requires network for `go mod download`; `web/dist` is
  committed so Node is not required. Runtime image is Alpine (not distroless)
  to keep busybox `wget` for the healthcheck.
- `secret.key` is required alongside the backup DB to decrypt stored
  credentials/download-client secrets; `restore` enforces this unless
  `--no-key` is passed.
