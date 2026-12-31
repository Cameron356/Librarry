# librarry

Go rewrite of book-acquire: Radarr-for-books service + CLI.

Plan: /home/manicca/book-acquire-maturing-plan.md (also in Joplin: notebook "Librarry").
Python reference (frozen v0.1): /home/manicca/book-acquire.

Status: v0.1 CLI ported to Go with behaviour parity — config/queue, epub
verify/normalise, metadata+cover enrichment, libgen source, ingest (ssh/scp +
remote watcher/sweep + series-map), Kavita verification, watch, Hermes watch
job, doctor, report and runner.

```bash
go build -o librarry ./cmd/librarry
go test ./...
./librarry --help
```

The CLI is a drop-in replacement for `book-acquire` (same subcommands, flags,
config keys/env overrides, JSON shapes and exit codes). The optional live
phone/z-lib source is present as a pluggable off-by-default stub: config,
`--use-zlib` gating and card picking are ported, but live adb/CDP downloads
need a Go CDP plugin and currently report a clean failure instead.

## Web UI and embedding

The Vite + TypeScript SPA lives in `web/` and its production build is committed
to `web/dist/`. It is embedded into the Go binary by `web/embed.go`
(`package webui`, `//go:embed all:dist`) and imported by `internal/api`.

`librarry serve` routes web requests from the root chi router:

- `GET /` serves the embedded `index.html` with `Cache-Control: no-cache`.
- `GET /assets/*` serves hashed assets with
  `Cache-Control: public, max-age=31536000, immutable`.
- Any other non-`/api/v1` GET falls back to `index.html` (SPA reload/deep-link
  support); missing `/assets/*` files return 404 JSON rather than HTML.
- `/api/v1/*` is mounted before the SPA and is never shadowed; unknown API
  routes keep the JSON error envelope. Non-GET requests to SPA paths return
  JSON 405.
- With `api.base_path` set (e.g. `/librarry`), `GET /librarry` (and `/`) 301
  redirect to `/librarry/`; assets and the API resolve under that prefix.
- If the embedded `web/dist` has no `index.html` (empty build), the server logs
  a warning and degrades gracefully to API-only mode: `/` returns the JSON
  service banner and other non-API paths return 404 JSON.

Rebuild the UI and binary:

```bash
cd web && npm run build && cd ..
go build -o librarry ./cmd/librarry
```

`web/dist` is committed, so `go build` works without Node installed. The
embed directive requires the `web/dist` directory to contain at least one file
at compile time; run `npm run build` if you remove it.
