# Librarry Web UI (Phase 6 prototype)

Vanilla TypeScript + Vite single-page app for the Librarry `/api/v1` API.
No UI framework, no runtime dependencies — only `vite` and `typescript` as devDependencies.

- Dark, arr-like theme, responsive down to phone width.
- Hash-based router (`#/series/1`, `#/search?book_id=3`, `#/settings/credentials`, …).
- Small fetch wrapper (`src/api.ts`) that handles the error envelope
  (`{"error":{"code","message","status","details","request_id"}}`), 401 → login, and 204 responses.
- API base is resolved **relative to the page** (`new URL('api/v1', document.baseURI)`), so the same
  `dist/` works at `/` and under an `api.base_path` prefix such as `/librarry/`.

## Quick start

Requirements: Node 20.19+ (tested on v26) and npm.

```bash
cd web
npm install
npm run build      # tsc --noEmit && vite build  →  web/dist/
```

Build output:

```
web/dist/index.html
web/dist/assets/index-<hash>.js
web/dist/assets/index-<hash>.css
```

Assets are referenced with relative paths (`./assets/...`, Vite `base: './'`).

### Development against a live server

Start Librarry on `127.0.0.1:8080` (e.g. `librarry serve --listen 127.0.0.1:8080`), then:

```bash
npm run dev        # http://127.0.0.1:5173, proxies /api → http://127.0.0.1:8080
```

`vite.config.ts` proxies `/api` (which covers `/api/v1/*`) to `http://127.0.0.1:8080` for both
`npm run dev` and `npm run preview`. To test the production build with the same proxy:

```bash
npm run preview    # http://127.0.0.1:4173 → serves web/dist, proxies /api to 8080
```

Other scripts: `npm run typecheck` (`tsc --noEmit`).

## End-to-end tests (Playwright)

`web/e2e/` is a headless-Chromium Playwright suite that drives the real SPA served
by the Go binary (embedded `web/dist`) against a throwaway temp home — no network
access, no real indexers or libgen calls.

```bash
cd web
npm install
npx playwright install chromium   # once; needs system Chrome deps (see below)
npm run e2e                       # headless, list reporter
npm run e2e:headed                # watch it in a visible browser
```

Prerequisites:

- The Go binary at `../librarry` (or set `LIBRARRY_BIN=/path/to/librarry`). If
  you changed `web/src`, rebuild both: `npm run build` then
  `go build -o librarry ./cmd/librarry` from the repo root — the binary embeds
  `web/dist`, so tests exercise the built UI, not `npm run dev`.
- Playwright's Chromium browser (`npm run e2e:install`). If it fails to launch
  because system libraries are missing, run
  `npx playwright install --with-deps chromium` (needs root) or install the
  reported `.so` packages.
- Tests use ports from the ephemeral range; override with `LIBRARRY_E2E_PORT=...`
  if you need a fixed one.

How it works:

- `playwright.config.ts` picks a free port, sets `baseURL`
  (`http://127.0.0.1:<port>`), and wires `webServer` to `node e2e/server.mjs`.
  Because Playwright re-evaluates the config in each test worker, the helper
  publishes the chosen port in `e2e/.runtime.json` (gitignored) so the runner
  and workers agree on it.
- `e2e/server.mjs` creates a temp dir (`os.tmpdir()/librarry-e2e-*`), writes a
  throwaway admin password file, starts
  `librarry --home <tmp>/home serve --listen 127.0.0.1:<port> --admin-password-file <file> --no-scheduler`
  with `LIBRARRY_API_KEY` set to a test bootstrap key, polls
  `GET /api/v1/system/health` until healthy, and on `SIGTERM` stops the child
  and deletes the temp dir. `LIBRARRY_*`/`BOOK_ACQUIRE_*` env vars from your
  shell are scrubbed so the instance is self-contained.
- `e2e/credentials.json` holds the test-only login (`admin`), password and
  bootstrap API key shared by the helper and the tests. They are throwaway
  values for the temp instance — never real secrets.

Coverage:

| File | What it proves |
|---|---|
| `e2e/auth.spec.ts` | Login page renders + health line; bad password shows the API error; good password signs in and lands on the dashboard; API-key tab rejects a bad key and accepts the bootstrap key (`apikey:bootstrap`, admin, `API key auth`); sign out returns to login. |
| `e2e/dashboard.spec.ts` | Dashboard cards (Health, Server, Database, Auth, Health checks, Commands), the 9 count tiles with numeric values, health status badge, and Refresh. |
| `e2e/navigation.spec.ts` | Series list empty state and Search page render with no console errors or page errors; Queue/History/Wanted/Calendar/Loans/Holds/Notifications pages all mount. |
| `e2e/settings.spec.ts` | Settings → Indexers creates a torznab indexer through the modal (`name`, `kind`, `url`, `api_key`, `categories`, `priority`), sees it in the table with the API key masked, verifies it via `GET /api/v1/indexer`, and confirms it survives a reload. |

Search is asserted offline: the tests only check the page renders its empty
prompt/state and do not trigger a real indexer query. Failures write traces and
screenshots to `web/test-results/` (gitignored).

## Signing in

`#/login` is shown when `GET /api/v1/auth/me` fails:

1. **Username / password** → `POST /api/v1/auth/login`, session cookie (`credentials: 'same-origin'`).
2. **API key** → stored in `localStorage` (`librarry.api_key`) and sent as `x-api-key`. Use it for
   personal machines; on shared machines prefer the cookie. "Sign out" clears the key and calls
   `POST /api/v1/auth/logout`.

The UI respects the API's role model: `user` accounts can browse/search and run
`SearchMissing/RSSSync/ImportScan/QueueSync`, but admin-only actions (settings, grab, delete, retry,
monitored toggles, admin-only commands) are hidden or disabled. Settings nav is hidden for non-admins.

## Pages

| Route | What it does |
|---|---|
| `#/` | Dashboard: health, server/DB/auth cards, counts, health checks, scheduler table + "Run now", command buttons, recent jobs with detail/log modal + cancel |
| `#/series` | Series list: filter (q / monitored), sort, pagination, monitored toggle (admin), add series (admin) |
| `#/series/:id` | Series detail: overview, edit modal, monitored toggle, SearchMissing / RefreshSeries, interactive-search link, Hardcover releases, add book, delete (with force prompt), books table with per-book monitored toggle / search / auto-search |
| `#/book/:id` | Book detail: metadata, edit modal, monitored toggle, Search now, interactive search link, delete (force prompt), files, queue state, editions, history |
| `#/search` | Interactive search (`POST /search/interactive`) or quick search (`GET /search`), optional `book_id` / `series_id` scope, "Force grab", per-result flags/reject reasons, grab (`POST /search/grab`) with confirm |
| `#/queue` | Queue (`active`/`all`/status filter), progress, details modal (pick/candidates/queries/enrichment), retry, delete modal (remove_from_client / delete_files / blocklist), "Sync now" |
| `#/history` | History with event-type filter, detail modal, delete (admin) |
| `#/wanted` | Missing + Cutoff unmet tabs, series filter, monitored-series filter, links to book/search |
| `#/calendar` | Wanted/missing volumes of monitored series (API currently reports these by `added_at`; no release date yet) |
| `#/loans` | Lending loans: quota today (`GET /loans/quota`), state/source filters, pagination, detail modal, Return (with force fallback) / Renew / Delete (admin) |
| `#/holds` | Lending holds: state/source filters, detail modal, Place hold modal (`POST /holds`), Borrow (`POST /holds/{id}/borrow`) and Cancel (`DELETE /holds/{id}`) (admin) |
| `#/notifications` | Notification webhook settings (masked URL, event toggles) + notification event log |
| `#/settings/:tab` | `indexers` (CRUD, test unsaved/saved, caps, Prowlarr import), `downloadclients` (CRUD, test), `credentials` (schema-driven from `GET /sources`, masked secret fields, test, edit/clear secret), `notifications` (webhook form), `general` (account, read-only `/config`, editable `/system/settings`) |

## Endpoints used (all relative to `/api/v1`)

- Auth: `POST /auth/login`, `POST /auth/logout`, `GET /auth/me`
- System: `GET /system/health` (public + authenticated), `GET /system/status`,
  `GET /system/settings`, `PUT /system/settings`, `GET /config`
- Series/books: `GET /series`, `POST /series`, `GET /series/{id}`, `PATCH /series/{id}`,
  `DELETE /series/{id}?force=`, `GET /series/{id}/releases`, `POST /book`, `GET /book/{id}`,
  `PATCH /book/{id}`, `DELETE /book/{id}?force=`
- Search: `GET /search`, `POST /search/interactive`, `POST /search/grab`
- Queue: `GET /queue`, `GET /queue/{id}`, `POST /queue/{id}/retry`,
  `DELETE /queue/{id}?remove_from_client=&delete_files=&blocklist=`, `POST /queue/sync`
- History/wanted/calendar: `GET /history`, `GET /history/{id}`, `DELETE /history/{id}`,
  `GET /wanted/missing`, `GET /wanted/cutoff`, `GET /calendar`
- Notifications: `GET /notifications`, `GET /notifications/settings`, `PUT /notifications/settings`
- Jobs: `GET /command`, `POST /command`, `GET /command/{id}`, `DELETE /command/{id}`
- Indexers: `GET /indexer`, `POST /indexer`, `PUT /indexer/{id}`, `PATCH /indexer/{id}`,
  `DELETE /indexer/{id}`, `POST /indexer/test`, `POST /indexer/{id}/test`, `GET /indexer/{id}/caps`,
  `POST /indexer/import/prowlarr`
- Download clients: `GET /downloadclient`, `POST /downloadclient`, `PUT /downloadclient/{id}`,
  `PATCH /downloadclient/{id}`, `DELETE /downloadclient/{id}`, `POST /downloadclient/test`,
  `POST /downloadclient/{id}/test`
- Credentials/sources: `GET /credential`, `POST /credential`, `PUT /credential/{id}`,
  `DELETE /credential/{id}`, `POST /credential/{id}/test`, `GET /sources`
- Loans/holds: `GET /loans`, `GET /loans/{id}`, `GET /loans/quota`,
  `POST /loans/{id}/return`, `POST /loans/{id}/renew`, `DELETE /loans/{id}`,
  `GET /holds`, `POST /holds`, `DELETE /holds/{id}`, `POST /holds/{id}/borrow`

## Embedding (implemented)

`web/dist` is embedded into the Go binary by `web/embed.go` (`package webui`,
`//go:embed all:dist`) and served by `internal/api` (`internal/api/webui.go`):

- `GET /` → `index.html`, `Cache-Control: no-cache`.
- `GET /assets/*` → embedded hashed files, `Cache-Control: public, max-age=31536000, immutable`.
- Any other non-`/api/v1` GET → `index.html` fallback (no-cache); missing
  `/assets/*` → 404 JSON; non-GET → JSON 405.
- `/api/v1/*` stays mounted first and is never shadowed; unknown API routes
  keep the JSON error envelope.
- `api.base_path` (e.g. `/librarry`) 301-redirects `GET /librarry` (and `/`)
  to `/librarry/`; the SPA resolves assets and `api/v1` relative to the page,
  so it works under the prefix.
- If the embedded `web/dist` is absent or has no `index.html`, the server logs
  a warning and degrades to API-only: `/` returns the JSON `{service, version}`
  banner and other non-API paths return 404 JSON. (The `//go:embed` directive
  still requires at least one file in `web/dist` at compile time.)

Build order: `cd web && npm run build` (outputs `web/dist`) then
`go build -o librarry ./cmd/librarry`. `web/dist` is committed so the binary is
self-contained; tests in `internal/api/webui_test.go` cover serving, caching,
SPA fallback, API non-shadowing, base_path redirects and graceful degradation.

## API gaps / notes observed while building this UI

- **Loans/holds (phase 3b):** the Lending UI now covers `GET /loans`,
  `GET /loans/quota`, `GET /loans/{id}`, `POST /loans/{id}/return|renew`,
  `DELETE /loans/{id}`, `GET/POST /holds`, `DELETE /holds/{id}` and
  `POST /holds/{id}/borrow`. Mutating actions are admin-only (read views are
  available to the `user` role). `POST /loans/{id}/download` and
  `GET /lending/libraries` are not surfaced yet. There is no `GET /holds/{id}`,
  so the hold detail modal reads the list and finds the row.
- **Interactive search response** (`POST /search/interactive`) now includes
  `errors[]` and `elapsed_ms` (additive) alongside `book_id?`, `results` and
  `lending`; the UI shows per-indexer errors and elapsed time. `GET /search`
  is unchanged.
- **Calendar** (`GET /calendar`) has no release/expected dates — items are wanted/missing books with
  `added_at` and `kind:"new"`. A real calendar needs release-date fields; the UI currently presents
  them as a dated list.
- **Settings schema**: `/system/settings` exposes raw keys/values only (no type/default/help). The
  General tab therefore edits JSON values directly; a schema endpoint would allow proper controls.
- **Notifications**: there is no `POST /notifications/test` (send a test webhook) and no per-event
  enable/disable beyond the five global flags; the UI cannot offer a "Test webhook" button.
- **Clearing nullable fields**: `PATCH /series/{id}` cannot clear `last_num` (`null` is treated as
  omitted) and `PATCH /book/{id}` cannot clear `year`/`series_index` (same pointer semantics); edit
  forms omit empty values instead of clearing them.
- **Credential kind change** is allowed by the API but the UI disables the kind selector on edit
  (the field schema depends on kind).
- **Users / API keys** (`/user`, `/apikey`) and password change (`POST /auth/password`) exist in the
  API but are not surfaced in this prototype (outside the Phase 6 scope); they would be a Settings tab.
- Grab requires admin (`adminWrapped` on `POST /search/grab`); the UI disables the Grab button for
  `user` role with an explanatory tooltip. Queue retry/delete, series/book delete and settings are
  admin-only as well.
- `DELETE /queue/{id}?remove_from_client=true` can return `500 internal` when the client call fails
  (by design, row unchanged); the UI shows the error message and keeps the modal open.

## Screenshots

The README shots in `docs/screenshots/` are captured from a running instance
(login, dashboard, series, search, queue, …):

```bash
LIBRARRY_URL=http://127.0.0.1:8787 LIBRARRY_PASSWORD=... node web/scripts/screenshots.mjs
```

Writes `01-login.png` … `13-settings.png` into `docs/screenshots/` (override with
`LIBRARRY_SHOTS_DIR`).
