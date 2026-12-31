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

## What remains for embedding in the Go binary

1. **Embed `web/dist`.** From a Go package (e.g. `internal/api` or a new `internal/web`), use
   `//go:embed all:dist` with `embed.FS` and `fs.Sub(distFS, "dist")`. Build the Go binary after
   `npm run build` so `web/dist` exists; keep `web/dist` checked in or built in CI before `go build`.
2. **Serve the SPA from the root chi router** (`internal/api/server.go` currently returns a JSON
   banner on `GET /`):
   - `GET /assets/*` → embedded `assets/` files, `Cache-Control: public, max-age=31536000, immutable`.
   - `GET /` and any non-`/api/v1` GET that isn't an existing file → `index.html` with
     `Cache-Control: no-cache` (hash routes never reach the server, but a fallback keeps deep links /
     reloads working and returns 404 JSON for unknown `/api/v1` paths unchanged).
   - If `api.base_path` is set (e.g. `/librarry`), also redirect `GET <base>` → `<base>/` (301).
     The SPA resolves both assets (`./assets/...`) and the API (`api/v1`) relative to the page URL,
     so it must be loaded at `<base>/` with the trailing slash.
3. **Do not** serve the SPA for `/api/*`; keep the API error envelope for unknown API routes.
4. Optional: cache-busting is already handled by Vite content hashes; the HTML must not be cached hard.
5. No server-side routing or headers are otherwise required (no CSP needs beyond the inline SVG
   favicon data URI in `index.html`).

## API gaps / notes observed while building this UI

- **Loans/holds (phase 3b):** `internal/api/loans.go` + `lending_credentials.go` were being added
  concurrently while this prototype was built (`GET /loans`, `GET /loans/quota`, `GET/POST/DELETE
  /loans/{id}…`, `GET/POST/DELETE /holds…` have since appeared in `server.go`). This prototype does
  not include a Lending page yet — it is a small follow-up view over those endpoints. `GET /sources`
  still reports `libby_card`, `hoopla_card`, `ia_account`, `zlib_account` as `implemented:false`
  ("adapter available from phase 3b"); the credential form is schema-driven and will pick up the
  phase-3b field changes (e.g. secret `username`) without code changes.
- **Interactive search response** (`POST /search/interactive`) returns only
  `{query, results, book_id?}` — the `errors[]`, `elapsed_ms` and `lending` fields from the phase 3–4
  spec are absent. The UI tolerates their absence; per-indexer errors are not shown today.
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
