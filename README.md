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
