# librarry

Radarr-for-books service + CLI (Go). One static binary with an embedded web UI,
SQLite database, REST API, scheduler, Readarr-compatible API shim for Prowlarr
app sync, and a Torznab provider endpoint so other tools can use Librarry as a
book indexer.

Design notes and per-phase implementation specs live in `docs/` (`PHASE*.md`,
`agent-surfaces.md`, `MCP.md`, `openapi.yaml`). The CLI is a drop-in replacement
for the earlier Python `book-acquire` v0.1 tool (same subcommands, flags, config
keys/env overrides, JSON shapes and exit codes).

Status: v0.1 CLI ported to Go with behaviour parity, plus the service (phases
1–6: store/migrations, API/daemon, indexers/search/grab/download clients,
lending, Hardcover monitoring/notifications, embedded UI) and phase 7 packaging
/ arr fit. The CLI is a drop-in replacement for `book-acquire` (same
subcommands, flags, config keys/env overrides, JSON shapes and exit codes); the
service commands are additive: `serve`, `db-import`, `db-migrate`, `db-info`,
`user`, `apikey`, `config`, `backup`, `restore`, `browser-check`,
`browser-install`. The optional live phone/z-lib source stays off by default
(live adb/CDP downloads need a Go CDP plugin and report a clean failure). The
Libby card browser fallback uses Playwright headless Chromium (playwright-go);
see "Headless browser (Libby fallback)" below.

---

## Screenshots

![Dashboard](docs/screenshots/02-dashboard.png)

| Login | Series |
|---|---|
| ![Login](docs/screenshots/01-login.png) | ![Series](docs/screenshots/03-series.png) |
| **Series detail** | **Search** |
| ![Series detail](docs/screenshots/04-series-detail.png) | ![Search](docs/screenshots/05-search.png) |
| **Queue** | **History** |
| ![Queue](docs/screenshots/06-queue.png) | ![History](docs/screenshots/07-history.png) |
| **Wanted** | **Calendar** |
| ![Wanted](docs/screenshots/08-wanted.png) | ![Calendar](docs/screenshots/09-calendar.png) |
| **Loans** | **Holds** |
| ![Loans](docs/screenshots/10-loans.png) | ![Holds](docs/screenshots/11-holds.png) |
| **Notifications** | **Settings** |
| ![Notifications](docs/screenshots/12-notifications.png) | ![Settings](docs/screenshots/13-settings.png) |

Shots are from the staging instance on fTower (real library data). Regenerate
after UI changes with `web/scripts/screenshots.mjs` (see `web/README.md`).

---

## Install

### Binary

```bash
go build -o librarry ./cmd/librarry
go vet ./...
go test ./...
./librarry --help
```

The web UI production build is committed to `web/dist/` and embedded by
`web/embed.go`, so `go build` works without Node installed. To rebuild the UI:

```bash
cd web && npm run build && cd ..
go build -o librarry ./cmd/librarry
```

Run the daemon:

```bash
librarry --config /path/to/librarry.toml serve
# or rely on defaults/env:
BOOK_ACQUIRE_HOME=~/.local/share/book-acquire LIBRARRY_API_KEY=lr_... librarry serve
```

`serve` listens on `127.0.0.1:8787` by default; pass `--listen 0.0.0.0:8787`
or set `[api] listen`. The first run prints a generated admin password once
(or use `--admin-password-file`, `[auth] admin_password_file`, or
`LIBRARRY_ADMIN_PASSWORD`). Open `http://127.0.0.1:8787/` for the UI; the JSON
API is under `/api/v1`, the Torznab provider under `/torznab/api`, and the
Readarr shim under `/readarr/api/v1`.

### Docker

Prebuilt multi-arch images (linux/amd64, linux/arm64) are published to GitHub
Container Registry by the `docker` workflow on every `v*` tag
(`.github/workflows/docker.yml`):

```bash
docker pull ghcr.io/cameron356/librarry:v0.1.0    # tags: v0.1.0, 0.1.0, latest
```

`docker-compose.yml` in this repo uses that image. To build it yourself instead:

```bash
docker build -t librarry:latest .
docker run -d --name librarry -p 8787:8787 \
  -e LIBRARRY_API_KEY="$(openssl rand -hex 32)" \
  -v librarry-config:/config \
  -v "$PWD/books:/books" \
  -v "$PWD/downloads:/downloads" \
  librarry:latest
curl http://127.0.0.1:8787/api/v1/system/health
```

The image is multi-stage: Go 1.27 builds a static binary (CGO off, pure-Go
SQLite) with the embedded UI; a separate `debian:bookworm-slim` stage runs
`librarry browser-install` to bake the Playwright driver (bundled node +
playwright-core) and chromium into `/ms-playwright`; the runtime is
`debian:bookworm-slim` (Playwright needs glibc) with `ca-certificates`,
`tzdata`, `openssh-client`, `wget` (healthcheck) and the chromium runtime
libraries. It runs as non-root uid/gid `10001:10001` (`librarry`), exposes
`8787`, with volumes `/config` (DB, `secret.key`, `backups/`, optional config),
`/books` (local library), `/downloads`, and the read-only browser tree at
`/ms-playwright`. `ENTRYPOINT ["/usr/local/bin/librarry"]`, `CMD ["serve"]`;
`HEALTHCHECK` calls the public `GET /api/v1/system/health`. The Playwright
chromium raises the image from ~90 MB (alpine) to roughly **1.0 GB**
uncompressed; smoke-test the browser with:

```bash
docker run --rm --entrypoint /usr/local/bin/librarry librarry:latest browser-check
# OK chromium 156.0.8078.4
```

The image works with no config file at all using these default env vars:

| Env | Default in image | Purpose |
|---|---|---|
| `BOOK_ACQUIRE_HOME` | `/config` | state/DB/backups directory |
| `BOOK_ACQUIRE_API_LISTEN` | `0.0.0.0:8787` | listen address |
| `BOOK_ACQUIRE_BACKEND` | `local` | `local` or `ssh` |
| `BOOK_ACQUIRE_LIBRARY_DIR` | `/books` | local library directory |
| `LIBRARRY_API_KEY` | unset | bootstrap admin API key (recommended) |
| `BOOK_ACQUIRE_CONFIG` | unset | optional config path, e.g. `/config/librarry.toml` |
| `PLAYWRIGHT_DRIVER_PATH` | `/ms-playwright/driver` | Playwright driver (node + CLI) baked into the image |
| `PLAYWRIGHT_BROWSERS_PATH` | `/ms-playwright/browsers` | Playwright chromium browser baked into the image |

Host bind mounts must be writable by uid `10001`
(`mkdir -p books downloads && sudo chown -R 10001:10001 books downloads`), or
run the container with `user: "<your-uid>:<your-gid>"` after chowning to match.
`docker-compose.yml` is a ready example with a named `/config` volume, bind
`./books` / `./downloads`, env vars and the healthcheck:

```bash
mkdir -p books downloads && sudo chown -R 10001:10001 books downloads
docker compose up -d --build
docker compose logs -f librarry   # first run prints the generated admin password once
```

`config.example.toml` is a TOML config using container paths; mount it as
`/config/librarry.toml` and set `BOOK_ACQUIRE_CONFIG=/config/librarry.toml` if
you prefer a file over env vars. `librarry init --path librarry.toml` writes the
starter config for bare-metal installs.

### Upgrade

- **Binary:** build the new binary (or unpack the new tarball), stop `serve`,
  replace `librarry`, start `serve`. Database migrations run automatically at
  startup (`PRAGMA user_version`); a `<db>.pre-<N>` copy is written before each
  migration. Downgrades are not supported: `librarry db-migrate --to N` with
  `N < user_version` exits 2 with `downgrade not supported; restore a backup`.
- **Docker:** `docker compose pull` (or rebuild with `docker compose build
  --no-cache`), then `docker compose up -d`. Keep the `/config` volume; the DB
  and `secret.key` live there.
- Before upgrading, take a backup (`librarry backup` or
  `POST /api/v1/system/backup`) so you can roll back.

---

## Backup and restore

Backups are a consistent SQLite snapshot (`VACUUM INTO`, fallback checkpoint +
copy) plus a copy of `secret.key`. **Keep both files together**: credentials,
download-client passwords and notification secrets are encrypted with
`secret.key`.

Where backups live: `<home>/backups/librarry-YYYYMMDD-HHMMSS.db` and
`librarry-YYYYMMDD-HHMMSS-secret.key` (0600), pruned to `backup.keep` newest
pairs (default 7, `PUT /api/v1/system/settings {"backup.keep": N}`).

Ways to create one:

- **Scheduler:** the `Backup` job runs daily (`scheduler.Backup.interval_seconds`,
  default 86400).
- **API:** `POST /api/v1/system/backup` (admin) enqueues the `Backup` job;
  `GET /api/v1/system/backup` lists the files in `<home>/backups`.
- **CLI (server not required):** `librarry [--config FILE] backup [--json]`.

Restore procedure:

1. Stop Librarry (`docker compose stop librarry`, or stop the `serve` process).
   `restore` refuses while the `serve.lock` flock is held.
2. Validate first (optional): `librarry restore --from <backup.db> --dry-run`.
3. Restore:

   ```bash
   librarry --config /path/to/librarry.toml restore \
     --from /config/backups/librarry-YYYYMMDD-HHMMSS.db --yes
   ```

   `--key FILE` overrides the sibling `<backup>-secret.key`; `--no-key`
   restores only the database. The command runs `PRAGMA integrity_check` and
   requires a migrated Librarry schema, preserves the current DB and key as
   `<file>.pre-restore-<timestamp>`, removes stale `-wal`/`-shm`, and writes the
   restored files atomically with mode 0600.
4. Start Librarry again; pending migrations apply automatically.

`librarry restore --list` lists available backups. In Docker, run the command
inside the image against the mounted `/config` volume:

```bash
docker compose stop librarry
docker compose run --rm --entrypoint /usr/local/bin/librarry librarry \
  restore --from /config/backups/librarry-YYYYMMDD-HHMMSS.db --yes
docker compose start librarry
```

---

## Prowlarr "Add Application → Readarr"

Librarry implements the subset of the Readarr v1 API Prowlarr's Readarr
application uses (see `docs/PHASE7.md` for the exact routes and JSON shapes).
Prowlarr pushes each of its indexers as a Torznab/Newznab entry pointing back at
Prowlarr's per-indexer proxy URL (`/<prowlarr-indexer-id>/`), and Librarry
stores it as a real `torznab`/`newznab` indexer row, so synced indexers are
immediately usable by Librarry searches and jobs.

In Prowlarr: **Settings → Apps → Add Application → Readarr**:

| Field | Value |
|---|---|
| Name | anything, e.g. `Librarry` |
| Sync Level | `Full Sync` (or `Add and Remove Only`) |
| Prowlarr Server | URL Prowlarr is reachable at **from Librarry**, e.g. `http://prowlarr:9696` |
| Readarr Server | Librarry base URL **including `/readarr`**: e.g. `http://librarry:8787/readarr` |
| API Key | a Librarry **admin** API key (bootstrap `LIBRARRY_API_KEY` or `librarry apikey create --name prowlarr --role admin`) |
| Sync Categories | default (`3030,7000,7010,7020,7030,7040,7050,7060`) is fine |

Click **Test**, then **Save**; use **Sync App Indexers** to push existing
indexers. Prowlarr sends `X-Api-Key: <key>` on every call and uses these routes
under `<Readarr Server>/api/v1`:

- `GET /system/status` (returns `{"version": ...}` plus the normal status fields)
- `GET /indexer/schema` (Newznab + Torznab templates carrying the sync fields)
- `GET /indexer`, `GET /indexer/{id}`, `POST /indexer`, `PUT /indexer/{id}`,
  `DELETE /indexer/{id}` (JSON array of Readarr indexers; `apiKey` is masked as
  `********` like real Readarr, original `baseUrl`/`apiPath`/`categories` are
  preserved so Prowlarr can re-map remote IDs)
- `POST /indexer/test` (the shim probes `<baseUrl><apiPath>?t=caps&apikey=...`)
- `GET /rootfolder`, `/qualityprofile`, `/languageprofile`, `/metadataprofile`
  (app-sync field lists; Prowlarr's current Readarr implementation does not
  require these, older/other clients may)

The same shim is also reachable at `/api/v1/...` when the caller's User-Agent
contains `Prowlarr`/`Readarr` or the request has `?readarr=1` (or
`X-Librarry-Readarr: 1`); native Librarry `/api/v1/indexer` shapes are unchanged
for everyone else. Mounting at `/readarr` is the recommended, unambiguous setup.

Security: the shim requires an admin API key (`X-Api-Key`, `x-api-key` or
`Authorization: Bearer`). Treat the Librarry API key like a password; Prowlarr
indexer API keys themselves are stored in the indexers table (plaintext in
SQLite, masked in API responses).

---

## Torznab provider

Librarry can be used as a Torznab source by Prowlarr, Readarr, or any other
arr/tool:

```
http://librarry:8787/torznab/api?apikey=<LIBRARRY_API_KEY>
```

- `t=caps`: capabilities (search + booksearch, categories 7000 Books / 7020
  EBook / 3030 Audiobook, limits 100/50).
- `t=search&q=...`: runs Librarry's own multi-indexer search (all enabled
  indexers: libgen, Prowlarr-synced torznab/newznab, z-lib phone when enabled).
- `t=booksearch&title=...&author=...` (or `q=...`): same engine with title/author.
- Optional `cat=7000,7020`, `limit` (1..100, default 50), `offset`.
- Auth: `?apikey=<key>` (Torznab convention), `X-Api-Key`, `Authorization:
  Bearer`, or a session cookie; any valid Librarry API key (admin or user).

Example in Prowlarr: **Add Indexer → Generic Torznab**:

| Field | Value |
|---|---|
| URL | `http://librarry:8787` |
| API Path | `/torznab/api` |
| API Key | a Librarry API key |
| Categories | `7000,7020` |

The response is RSS 2.0 with `torznab:attr` entries (`category`, `size`,
`author`, `booktitle`, `year`, `language`, `format`, `indexer`, `infohash`,
`magneturl` when present, `seeders`/`peers`/`grabs`, `downloadvolumefactor=0`,
`uploadvolumefactor=1`).

---

## Headless browser (Libby fallback)

The Libby provider normally uses the HTTP chip API. When card sign-in is
refused/challenged (captcha, External SSO form) or ACSM fulfilment answers
`403 missing_chip`, `internal/lending/browser` drives libbyapp.com with
Playwright headless Chromium (`github.com/mxschmitt/playwright-go v0.6401.0`,
the current release of the playwright-community project; its module path is
`mxschmitt`, v1.64.1 Playwright driver).

- Flow: persistent profile `<lending.browser_profile_dir>/libby-<credID>` (0700,
  default `<home>/browser/libby-<credID>`) → `https://libbyapp.com/library/{key}`
  → "Sign In With My Card" → card number + PIN → Next → Sign In → Skip Kindle;
  or shelf → loan tile → "Read With…" → "Other Options…" → "EPUB". An injected
  XHR hook records requests in `window.__dl`; the driver extracts
  `fulfill.href`, closes the browser, and fetches the signed single-use `.acsm`
  URL with plain HTTP.
- Aborts with a clean `login_failed` error (and `user_action_required`) on
  captcha/challenge markers (hCaptcha, reCAPTCHA, Cloudflare) or an off-host
  redirect. Card numbers/PINs are scrubbed from every error; failure screenshots
  are saved to `<profile base>/diagnostics/libby-<credID>-<timestamp>.png`
  (0600, no DOM dumps).
- Settings (DB runtime settings, defaults): `lending.browser_enabled=true`,
  `lending.browser_binary=""` (explicit chromium executable; empty uses
  Playwright's bundled chromium), `lending.browser_profile_dir=""`,
  `lending.browser_headless=true`, `lending.browser_timeout_seconds=90`. If the
  driver/browser is missing or disabled the fallback returns a clean
  `login_failed` error — it never crashes.
- Commands: `librarry browser-install` downloads the Playwright driver + chromium
  into `PLAYWRIGHT_DRIVER_PATH` / `PLAYWRIGHT_BROWSERS_PATH` (defaults
  `~/.cache/ms-playwright-go/<ver>` and `~/.cache/ms-playwright`);
  `librarry browser-check` launches headless chromium, opens a `data:` URL and
  prints `OK chromium <version>` (nonzero exit on failure). `librarry doctor`
  reports driver/browser presence as a `browser` check. In the Docker image both
  are preinstalled under `/ms-playwright`; see `docs/PHASE3B-BROWSER.md`.

---

## Request portal

Non-admin family accounts (role `user`) get a Jellyseerr-style request page: the
**Requests** page is their default landing page after login (admins keep the
Dashboard default). They search by title or author (`GET /api/v1/book/lookup`),
tap **Request**, and watch the status chip move Pending → Approved → Searching →
Available (or Denied). Requests are visible only to their owner; admins see all.

API surface (all authenticated; see `docs/openapi.yaml`):

- `POST /api/v1/request` — request a book (`title` required; `author`, `isbn`,
  `year`, `note` optional). Any role.
- `GET /api/v1/request` — own requests for role `user`, all for admins
  (`status`, `page`, `page_size` filters).
- `GET /api/v1/request/{id}` — owner or admin.
- `DELETE /api/v1/request/{id}` — owner may cancel only while `pending`/`approved`
  (not once searching/available); admins may delete any.
- `POST /api/v1/request/{id}/approve` and `/deny` — admin only (also
  `PATCH /api/v1/request/{id}` with `{"status": ...}`).

The setting `requests.auto_approve` defaults to `true`: a new request is approved
immediately, Librarry links an existing book by normalised title (in any series)
or creates a standalone monitored `wanted` book (sources `["request"]`), and
enqueues a book-scoped `SearchMissing` job with `{"grab": true}`. The normal
grab/verify/import pipeline then runs; the request flips to `available` once a
verified file exists (status is also derived lazily on read). Standalone books
have no series: `SearchMissing` scans monitored standalone wanted books as well
as monitored series. If no release is found the request stays approved/searching
and the response's `book_status` shows the book's current state.

To require admin approval, set `requests.auto_approve` to `false` in
Settings → General (or `PUT /api/v1/system/settings` with
`{"requests.auto_approve": false}`). New requests then stay `pending` until an
admin taps Approve or Deny on the Requests page.

Create a family login with `librarry user add --username sister` (use
`--password-file` to choose a password; otherwise one is generated and printed).

---

## Configuration reference

Resolution: `--config FILE` → `$BOOK_ACQUIRE_CONFIG` → `./book-acquire.toml` →
defaults. Env overrides win over TOML. A starter file can be written with
`librarry init --path librarry.toml`; `config.example.toml` is a Docker-ready
example. `GET /api/v1/config` returns the effective redacted config.

### TOML blocks / env overrides

| TOML | Env override | Default | Notes |
|---|---|---|---|
| `[general] home` | `BOOK_ACQUIRE_HOME` | `~/.local/share/book-acquire` (`/config` in image) | state, DB, backups, work/, logs/ |
| `[general] backend` | `BOOK_ACQUIRE_BACKEND` | `local` | `local` or `ssh` |
| `[general] library_dir` | `BOOK_ACQUIRE_LIBRARY_DIR` | `<home>/library` (`/books` in image) | local library |
| `[database] path` | `BOOK_ACQUIRE_DB` | `<home>/librarry.db` | SQLite path (WAL, 0600) |
| `[libgen] base_url` / `fallback_url` | `BOOK_ACQUIRE_LIBGEN_BASE` / `_FALLBACK` | `https://libgen.gl` / `https://libgen.bz` | built-in libgen indexer |
| `[api] listen` | `BOOK_ACQUIRE_API_LISTEN` | `127.0.0.1:8787` (`0.0.0.0:8787` in image) | API + UI + Torznab + Readarr shim |
| `[api] public_url` | | `""` | used in links/notifications/Torznab |
| `[api] base_path` | | `""` | optional prefix, e.g. `/librarry` |
| `[api] api_key` | `LIBRARRY_API_KEY` | `""` | bootstrap admin key, not stored in DB |
| `[api] read_timeout` / `write_timeout` / `shutdown_grace` | | `30s` / `120s` / `20s` | HTTP server |
| `[api] request_log` | | `true` | JSON request log lines |
| `[auth] mode` | `LIBRARRY_AUTH_MODE` | `local` | local accounts (OIDC reserved) |
| `[auth] cookie_name` / `cookie_secure` / `session_ttl` | | `librarry_session` / `false` / `720h` | browser sessions |
| `[auth] admin_username` | | `admin` | first-run admin |
| `[auth] admin_password_file` | `LIBRARRY_ADMIN_PASSWORD` | `""` | else generated once and printed |
| `[scheduler] enabled` / `tick` | | `true` / `15s` | job scheduler |
| `[ssh] host/inbox/ingest/library/series_map/downloads/watcher_cmd/sweep_cmd/kavita_db/kavita_url/kavita_api_key/library_id` | `BOOK_ACQUIRE_SSH_HOST`, `_INBOX`, `_INGEST`, `_LIBRARY`, `_SERIES_MAP`, `_SSH_DOWNLOADS`, `_WATCHER_CMD`, `_SWEEP_CMD`, `_KAVITA_DB`, `_KAVITA_URL`, `_KAVITA_API_KEY`, `_KAVITA_LIBRARY_ID` | | only for `backend = "ssh"` (fTower watcher/sweep/Kavita contract) |
| `[hardcover] api_url` / `token_path` / `token` | `HARDCOVER_API_URL` / `HARDCOVER_TOKEN_PATH` / `HARDCOVER_TOKEN` | `https://api.hardcover.app/v1/graphql` / `~/.config/librarry/hardcover.token` / `""` | optional metadata |
| `[zlib_phone] enabled` / `adb_path` / `serial` | `BOOK_ACQUIRE_ZLIB_ENABLED` / `_ADB` / `_PHONE_SERIAL` | `false` / `adb` / `""` | opt-in z-lib phone source |
| `[auth.oidc] ...` | | disabled | parsed/reserved; stub routes return 501 |

Relative paths are resolved against the config file's directory or `<home>`.

### Runtime settings (DB `settings` table)

Read/write via `GET/PUT /api/v1/system/settings` (admin) or the settings UI:
scheduler intervals (`scheduler.<Job>.interval_seconds`), `search.grab_after_search`,
`search.recall_gate`, `search.min_score`, `search.allowed_formats`,
`import.preferred_format`, `import.min_pages`, `backup.keep`,
`health.probe_cache_seconds`, `indexer.request_timeout_seconds`,
`indexer.caps_cache_seconds`, `queue.max_retries`, notification toggles and
lending/quota settings (`lending.browser_enabled`, `lending.browser_binary`,
`lending.browser_profile_dir`, `lending.browser_headless`,
`lending.browser_timeout_seconds`, `libby.*`, `loans.*`) and the request portal's
`requests.auto_approve` (default `true`; set `false` to require admin approval).

---

## Web UI and embedding

The Vite + TypeScript SPA lives in `web/` and its production build is committed
to `web/dist/`. It is embedded into the Go binary by `web/embed.go`
(`package webui`, `//go:embed all:dist`) and imported by `internal/api`.

`librarry serve` routes web requests from the root chi router:

- `GET /` serves the embedded `index.html` with `Cache-Control: no-cache`.
- `GET /assets/*` serves hashed assets with
  `Cache-Control: public, max-age=31536000, immutable`.
- Any other non-`/api/v1`, non-`/torznab`, non-`/readarr` GET falls back to
  `index.html` (SPA reload/deep-link support); missing `/assets/*` files return
  404 JSON rather than HTML.
- `/api/v1/*`, `/torznab/api` and `/readarr/api/v1/*` are mounted before the SPA
  and are never shadowed; unknown API routes keep the JSON error envelope.
  Non-GET requests to SPA paths return JSON 405.
- With `api.base_path` set (e.g. `/librarry`), `GET /librarry` (and `/`) 301
  redirect to `/librarry/`; assets, API, Torznab and Readarr shim resolve under
  that prefix.
- If the embedded `web/dist` has no `index.html` (empty build), the server logs
  a warning and degrades gracefully to API-only mode.

---

## Tests / verification

```bash
go build -o librarry ./cmd/librarry
go vet ./...
go test ./...
cd /home/manicca/book-acquire-tests && \
  BOOK_ACQUIRE_DIR=/home/manicca/librarry python3 acceptance.py /home/manicca/librarry/librarry
# FAIL=0 expected
```

Phase 7 details (Readarr shim routes/shapes, Torznab provider, Docker, backup /
restore, tests and known gaps) are in `docs/PHASE7.md`.
