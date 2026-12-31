# Go port brief — librarry CLI parity (v0.1)

You are porting the frozen Python tool `/home/manicca/book-acquire` to Go in the
existing repo `/home/manicca/librarry` (module `github.com/Cameron356/librarry`,
Go 1.27 at ~/.local/bin/go; GOCACHE/GOPATH already configured via `go env -w`).

## Definition of done (all three)

1. `cd /home/manicca/librarry && go build -o librarry ./cmd/librarry` works.
2. `go test ./...` passes — port the intents of the Python unit tests
   (`/home/manicca/book-acquire/tests/*.py`: test_config, test_core, test_metadata,
   test_watch, test_hermes).
3. The black-box acceptance suite passes:
   ```
   cd /home/manicca/book-acquire-tests && \
   BOOK_ACQUIRE_DIR=/home/manicca/librarry python3 acceptance.py /home/manicca/librarry/librarry
   ```
   → `FAIL=0` (it is read-only/dry-run only; ssh to `ftower` for listings is allowed).

## Source of truth

- Read the Python code — it is the spec:
  `book_acquire/cli.py` (subcommands/flags/exit codes!), `config.py`, `queue.py`,
  `verify.py`, `metadata.py`, `doctor.py`, `report.py`, `runner.py`, `ingest.py`,
  `remote.py`, `kavita.py`, `series_map.py`, `watch.py`, `hermes_init.py`,
  `sources/libgen.py`, `sources/zlib_phone.py`; launcher `book-acquire`;
  `README.md`, `book-acquire.toml.example`.
- Do NOT modify `/home/manicca/book-acquire` or `/home/manicca/book-acquire-tests`.
- `go get` works from here (network ok).

## Must match (acceptance + existing callers depend on it)

- Subcommands: `init`, `doctor`, `add`, `import`, `run`, `status`, `report`,
  `verify`, `watch` (`list|add|remove|scan`), `initiate`; global `--version`,
  `--config`, `--home`. Same flags as Python (`run --dry-run --no-zlib --use-zlib
  --limit --workers --fail-on-missing --max-candidates --scan-wait --refresh-wait`;
  `report --missing --format`; `verify --series --expect-count --format`;
  `watch add --series --author --match --last-num --query`; `watch scan --grab --json`;
  `initiate --hermes --provider --model --schedule --deliver --force --network`).
- `--help` must mention `dry-run` and the subcommands add/run/status/report/verify
  (acceptance checks the text).
- Config: same TOML keys/casing and `BOOK_ACQUIRE_*` env overrides, resolution order
  `--config` → `$BOOK_ACQUIRE_CONFIG` → `./book-acquire.toml` → defaults; default
  home `~/.local/share/book-acquire`; `init` writes starter config 0600.
- Same JSON shapes for `queue.json`, `state.json` (state.json values carry status,
  stage, source, size, md5, title fields…), `watchlist.json`, series-map entries
  (`title`, `author_last`, `title_tokens`, `dst`, `filename`).
- Port the behaviours the Python has after fixes — do not re-introduce the bugs:
  * author normalisation (`Dixon, Chuck` → `Chuck Dixon`), token sets with STOP words;
  * epub verify: zip readable, english language, title recall ≥0.75, author surname
    gate via filename; OPF parsing incl. `opf:` prefix;
  * metadata enrich: Open Library → Google Books lookup, author normalisation,
    description/year, cover embedding (EPUB2 `<meta name="cover">` + EPUB3
    `properties="cover-image"`), never replace a good existing cover, quote-escape
    XML attributes, tolerate `opf:`-prefixed OPF, lookup failure never blocks ingest;
  * libgen: HTML search parse (`index.php?req=`), scoring (recall≥0.75, author
    surname gate unless generic placeholder, prefer exact/prefix title, BAD regex
    bundle filter), fallback exts, `ads.php?md5=` → `get.php?md5=…&key=…` download
    with Referer, verify magic (`PK`/`%PDF`), retry across up-to-N candidates;
  * ingest (ssh backend): upload skip if the file is already in inbox/ or .waiting/
    (**not** .done), scp to inbox, run watcher_cmd via ssh, wait for new file in
    ingest (`require_new` true; on timeout fall back to pre-existing match),
    patch title/creator/series in the epub, `series_map.ensure_entry` (timestamped
    backup, keep other entries untouched, shadow check), sweep_cmd, wait for
    library file, Kavita scan+refresh-metadata via API, verify row in
    kavita.db (read-only URI, MediaError count compared against a baseline);
  * kavita: API key from sqlite `AppUserAuthKey Name='opds'`, endpoints
    `/api/Library/scan?libraryId=1&force=true` and `/api/Library/refresh-metadata?libraryId=1`
    with `x-api-key`;
  * watch: `scan` merges libgen rows for each watched series, JUNK filter, token
    match against `match`/series tokens, author surname gate, owned-set subtraction
    (queue + state + remote series-map via ssh), cluster distinct volumes, optionally
    `--grab`: download-&-read dc:title, add at last_num+1, bump last_num, run runner;
  * hermes_init: parse `hermes cron list`, create/remove via
    `hermes cron create … --name "Book-acquire series watch" --provider … --model … --pin`,
    read default provider/model from `~/.hermes/config.yaml` (regex fallback ok),
    build the watch prompt, DeepSeek off-peak `peak_note` (peak = 01:00–04:00 and
    06:00–10:00 UTC Mon–Fri);
  * `run`: flock lock file, run log in `<home>/logs/run-<ts>.log`, atomic state
    writes, dry-run writes no state, exit codes (`--fail-on-missing` → 1).
- Keep report/verify JSON payload field names from Python (acceptance parses them).

## Suggested Go layout (from the plan §4.1)

```
cmd/librarry/main.go
internal/config   internal/queue   internal/epub   internal/verify
internal/enrich   internal/sources (libgen, zlibphone)   internal/ingest
internal/kavita   internal/seriesmap   internal/watch   internal/hermes
internal/doctor   internal/report   internal/runner   internal/cli
```

Deps: `github.com/spf13/cobra` (or stdlib subcommand parsing if you prefer — but
help text must match), TOML via `github.com/BurntSushi/toml`, sqlite via
`modernc.org/sqlite` (pure Go). Go tests with stdlib `testing` (+ `httptest` for
any HTTP bits). Keep it stdlib-lean.

## Work method

- Work in `/home/manicca/librarry` only; commit frequently; never `git push`.
- Port bottom-up (config/queue → epub/verify → enrich → libgen → ingest/kavita/
  series_map → runner → watch → hermes → cli), running `go test ./...` after each
  step and the acceptance suite when the CLI is wired.
- Iterate until the three done-criteria pass; if something in the acceptance suite
  checks a text detail (e.g. a keyword in help), match it.
- Report: what is implemented, test output summary, remaining gaps (if any), commit list.
