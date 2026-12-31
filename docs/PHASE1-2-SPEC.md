# Librarry — Phase 1–2 Implementation Spec (Store + Daemon/API)

Status: 2026-12-31 · source of truth: `book-acquire-maturing-plan.md` §3, §3.1, §4, §4.1, §7, §8
Audience: coding agent implementing phases 1–2 of `librarry` in Go. Everything not stated
here is a decision; do not re-open it. The Python repo `/home/manicca/book-acquire` is the
reference for behaviour it already implements (state shapes, token rules, reporter rows).

## 0. Conventions

- Module `github.com/Cameron356/librarry`. New packages: `internal/store`, `internal/crypto`,
  `internal/auth`, `internal/jobs`, `internal/api`; extend `internal/config` and `cmd/librarry`.
- DB library: `modernc.org/sqlite` (pure Go). Router: `github.com/go-chi/chi/v5`. Config: `github.com/BurntSushi/toml`.
  Password KDF: `golang.org/x/crypto/scrypt`. Secrets: stdlib `crypto/aes` + `crypto/cipher` (GCM).
- All timestamps are TEXT, RFC3339 UTC with milliseconds: `2026-12-31T20:04:05.123Z`.
  SQL default: `DEFAULT (strftime('%Y-%m-%dT%H:%M:%fZ','now'))`. Go writes them explicitly as `time.Now().UTC().Format("2006-01-02T15:04:05.000Z")`.
- Booleans are INTEGER `0|1` with `CHECK (col IN (0,1))`. IDs are `INTEGER PRIMARY KEY` (rowid).
- JSON columns are TEXT holding a JSON array/object; Go marshals/unmarshals. Empty means `'[]'` or `'{}'` as declared.
- Natural-key normalisers (one Go implementation each, in `internal/store/norm.go`):
  - `NormName(s string) string` — trim, collapse internal whitespace, `strings.ToLower`. Used for series and author identity.
  - `TitleNorm(s string) string` — lowercase, drop a trailing `\s*\([^)]*\)\s*$`, collapse whitespace, trim ` .-_`. Mirrors `watch._clean_title`. Used for book identity **within a series only** (title collisions across series are legal — plan §6).
  - `NormalizeAuthor(s string) string` — the existing ported `config.NormalizeAuthor` (`Dixon, Chuck` → `Chuck Dixon`, empty → `Unknown Author`).
  - `SweepTokens(s string) []string` / `Tokens(s string) []string` — existing ported helpers; not stored in the DB.
- Secrets never appear in logs, errors, HTTP responses, or job `log`/`result` columns. Mask format is `••••` + last 4 chars (`••••1234`).
- Error style in Go: return wrapped `error`; handlers map to the API error envelope (§3.3).

## 1. PHASE 1 — Store ("book of record")

### 1.1 Database file, pragmas, connection

- Default path: `<general.home>/librarry.db` (override: `[database] path` in config, env `BOOK_ACQUIRE_DB`).
  `home` is `/config` in Docker, `~/.local/share/book-acquire` host-side (Python parity).
- DSN: `file:<abs>?_pragma=journal_mode(WAL)&_pragma=busy_timeout(5000)&_pragma=foreign_keys(1)&_pragma=synchronous(NORMAL)&_pragma=temp_store(memory)`.
- `db.SetMaxOpenConns(1)` for phases 1–2 (single process, low write rate; removes SQLITE_BUSY entirely).
- On `Open`: `os.MkdirAll(filepath.Dir(path), 0o700)`; if the file must be created, chmod `0600`.
- Any read-only consumer of Kavita's DB (or a foreign sqlite) is opened separately through a helper
  `store.OpenReadOnly(path)` → DSN with `mode=ro&immutable=0&_pragma=query_only(1)`; never migrates, never writes.
- `Close()` runs `PRAGMA wal_checkpoint(TRUNCATE)` best-effort, then closes.

### 1.2 Migrations

- Files live in `internal/store/migrations/` as `NNNN_<name>.sql`, embedded:
  `//go:embed migrations/*.sql`. Phase 1–2 ships exactly one file: `0001_init.sql` (the full DDL in §1.3), version 1.
- `PRAGMA user_version` is the authoritative current version. `schema_migrations` is the audit table.
- `store.Migrate(ctx, db)`:
  1. `SELECT version, name, checksum FROM schema_migrations ORDER BY version`. For every applied row, recompute sha256 of the embedded file with that version; mismatch → return error `migration checksum mismatch for v<N>` (refuse to start).
  2. `cur := PRAGMA user_version`. For each embedded file with `version > cur`, ascending: if `cur > 0` copy `<db>` → `<db>.pre-<version>` (0600, sqlite backup API); then in ONE transaction (`BEGIN IMMEDIATE`): exec the file, `INSERT INTO schema_migrations(version,name,checksum)`, `PRAGMA user_version = <version>`, `COMMIT`. Roll back on error.
  3. Downgrades are unsupported: `librarry db-migrate --to N` with `N < user_version` exits 2 with `downgrade not supported; restore a backup`.
- CLI: `librarry db-migrate [--to N]` (all migrations by default), `librarry db-info` (prints path, user_version, table row counts as JSON with `--json`). `serve` and any DB-touching subcommand run `Migrate` at startup.
- The SQL is the spec: statements are plain `CREATE TABLE/INDEX` (no `IF NOT EXISTS` needed; versioning guarantees once-only).

### 1.3 Schema DDL (`0001_init.sql`)

```sql
-- 0001_init.sql — Librarry schema, phases 1–2. Timestamps: RFC3339 UTC ms (see spec §0).
CREATE TABLE schema_migrations (
  version    INTEGER PRIMARY KEY,
  name       TEXT NOT NULL,
  checksum   TEXT NOT NULL,                     -- sha256 hex of the .sql file
  applied_at TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%fZ','now'))
);
CREATE TABLE authors (
  id             INTEGER PRIMARY KEY,
  name           TEXT NOT NULL,                 -- NormalizeAuthor(): "First Last"
  name_norm      TEXT NOT NULL UNIQUE,          -- NormName(name)
  ol_key         TEXT NOT NULL DEFAULT '',      -- "OL23919A"
  hardcover_id   INTEGER,
  created_at     TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%fZ','now')),
  updated_at     TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%fZ','now'))
);
CREATE TABLE series (
  id               INTEGER PRIMARY KEY,
  name             TEXT NOT NULL,
  name_norm        TEXT NOT NULL UNIQUE,        -- NormName(name)
  author_id        INTEGER REFERENCES authors(id) ON DELETE SET NULL,
  author           TEXT NOT NULL DEFAULT '',    -- NormalizeAuthor() denormalised copy
  monitored        INTEGER NOT NULL DEFAULT 0 CHECK (monitored IN (0,1)),  -- 1 only from watchlist or API
  last_num         INTEGER,                     -- watchlist last_num (highest known volume)
  match_tokens     TEXT NOT NULL DEFAULT '[]',  -- JSON string[] (watchlist `match`)
  query            TEXT NOT NULL DEFAULT '',    -- watchlist `query` override
  status           TEXT NOT NULL DEFAULT 'continuing' CHECK (status IN ('continuing','ended','unknown')),
  meta_ref         TEXT NOT NULL DEFAULT '',    -- "ol:works/OL…W" | "hc:<id>" | "map:<dst>"
  library_relpath  TEXT NOT NULL DEFAULT '',    -- series-map `dst`: "<Author>/<Series>"
  kavita_series_id INTEGER,
  kavita_library_id INTEGER,
  kavita_volume_count INTEGER NOT NULL DEFAULT 0,
  sources          TEXT NOT NULL DEFAULT '[]',  -- JSON provenance flags ["watchlist","series-map","kavita","api"]
  last_refreshed_at TEXT,
  added_at         TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%fZ','now')),
  updated_at       TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%fZ','now'))
);
CREATE INDEX idx_series_monitored ON series(monitored);
CREATE INDEX idx_series_author    ON series(author_id);
CREATE INDEX idx_series_kavita    ON series(kavita_series_id);
CREATE TABLE books (
  id               INTEGER PRIMARY KEY,
  series_id        INTEGER REFERENCES series(id) ON DELETE CASCADE,   -- NULL = standalone
  series_index     REAL,                        -- numeric `num` ("75" → 75, "2.5" → 2.5)
  series_index_raw TEXT NOT NULL DEFAULT '',    -- original `num` string
  title            TEXT NOT NULL,
  title_norm       TEXT NOT NULL,               -- TitleNorm(title)
  author_id        INTEGER REFERENCES authors(id) ON DELETE SET NULL,
  author           TEXT NOT NULL DEFAULT '',
  year             INTEGER,
  isbn             TEXT NOT NULL DEFAULT '',
  language         TEXT NOT NULL DEFAULT 'en',
  monitored        INTEGER NOT NULL DEFAULT 1 CHECK (monitored IN (0,1)),
  status           TEXT NOT NULL DEFAULT 'wanted'
                     CHECK (status IN ('wanted','searching','grabbed','imported','missing','failed','unmonitored')),
  meta_ref         TEXT NOT NULL DEFAULT '',
  cover_url        TEXT NOT NULL DEFAULT '',
  description      TEXT NOT NULL DEFAULT '',
  sources          TEXT NOT NULL DEFAULT '[]',
  added_at         TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%fZ','now')),
  updated_at       TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%fZ','now'))
);
-- NULL series_id is distinct in a plain UNIQUE, so make the key explicit:
CREATE UNIQUE INDEX uq_books_series_title ON books(COALESCE(series_id,0), title_norm);
CREATE INDEX idx_books_series  ON books(series_id, series_index);
CREATE INDEX idx_books_status  ON books(status);
CREATE INDEX idx_books_monitored ON books(monitored);
CREATE TABLE files (
  id                  INTEGER PRIMARY KEY,
  book_id             INTEGER NOT NULL REFERENCES books(id) ON DELETE CASCADE,
  path                TEXT NOT NULL,            -- absolute path on the library host
  relpath             TEXT NOT NULL DEFAULT '', -- relative to library root (series-map dst+filename)
  format              TEXT NOT NULL DEFAULT 'epub'
                        CHECK (format IN ('epub','pdf','mobi','azw3','azw','cbz','cbr','other')),
  size                INTEGER,
  page_count          INTEGER,
  sha256              TEXT NOT NULL DEFAULT '',
  md5                 TEXT NOT NULL DEFAULT '',
  source              TEXT NOT NULL DEFAULT '', -- queue | libgen | ingest | kavita | seriesmap | local
  exists_flag         INTEGER NOT NULL DEFAULT 1 CHECK (exists_flag IN (0,1)),  -- 0 = unverified from a list
  verified            INTEGER NOT NULL DEFAULT 0 CHECK (verified IN (0,1)),
  kavita_mediafile_id INTEGER,
  kavita_pages        INTEGER,
  added_at            TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%fZ','now')),
  updated_at          TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%fZ','now'))
);
CREATE UNIQUE INDEX uq_files_path ON files(path);
CREATE INDEX idx_files_book     ON files(book_id, verified);
CREATE TABLE editions (
  id            INTEGER PRIMARY KEY,
  book_id       INTEGER NOT NULL REFERENCES books(id) ON DELETE CASCADE,
  format        TEXT NOT NULL DEFAULT 'epub',
  title         TEXT NOT NULL DEFAULT '',       -- edition title when it differs
  isbn13        TEXT NOT NULL DEFAULT '',
  isbn10        TEXT NOT NULL DEFAULT '',
  asin          TEXT NOT NULL DEFAULT '',
  publisher     TEXT NOT NULL DEFAULT '',
  published_year INTEGER,
  pages         INTEGER,
  language      TEXT NOT NULL DEFAULT 'en',
  source        TEXT NOT NULL DEFAULT '' CHECK (source IN ('','openlibrary','googlebooks','hardcover','manual')),
  source_id     TEXT NOT NULL DEFAULT '',
  cover_url     TEXT NOT NULL DEFAULT '',
  raw           TEXT NOT NULL DEFAULT '',       -- provider payload, truncated to 8 KiB
  created_at    TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%fZ','now'))
);
CREATE UNIQUE INDEX uq_editions_src ON editions(book_id, source, source_id);
CREATE INDEX idx_editions_book ON editions(book_id);
CREATE TABLE indexers (
  id                          INTEGER PRIMARY KEY,
  name                        TEXT NOT NULL UNIQUE,
  kind                        TEXT NOT NULL CHECK (kind IN ('torznab','newznab','libgen','zlib_phone')),
  url                         TEXT NOT NULL DEFAULT '',      -- torznab base, e.g. "http://prowlarr:9696/1/api"
  api_key                     TEXT NOT NULL DEFAULT '',      -- plaintext (indexer key, not a user secret); never returned unmasked
  api_path                    TEXT NOT NULL DEFAULT '/api',
  categories                  TEXT NOT NULL DEFAULT '[7000]',-- JSON int[]
  priority                    INTEGER NOT NULL DEFAULT 25,   -- lower = tried earlier
  enabled                     INTEGER NOT NULL DEFAULT 1 CHECK (enabled IN (0,1)),
  enable_automatic_search     INTEGER NOT NULL DEFAULT 1 CHECK (enable_automatic_search IN (0,1)),
  enable_interactive_search   INTEGER NOT NULL DEFAULT 1 CHECK (enable_interactive_search IN (0,1)),
  extra                       TEXT NOT NULL DEFAULT '{}',    -- kind-specific JSON (e.g. {"base_url":"https://libgen.gl","fallback_url":"https://libgen.bz"})
  last_test_at                TEXT,
  last_test_ok                INTEGER,
  last_test_message           TEXT NOT NULL DEFAULT '',
  created_at                  TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%fZ','now')),
  updated_at                  TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%fZ','now'))
);
CREATE TABLE download_clients (
  id               INTEGER PRIMARY KEY,
  name             TEXT NOT NULL UNIQUE,
  kind             TEXT NOT NULL CHECK (kind IN ('builtin','sabnzbd','qbittorrent')),
  protocol         TEXT NOT NULL DEFAULT 'http' CHECK (protocol IN ('http','nzb','torrent')),
  host             TEXT NOT NULL DEFAULT '',
  port             INTEGER,
  use_ssl          INTEGER NOT NULL DEFAULT 0 CHECK (use_ssl IN (0,1)),
  url_base         TEXT NOT NULL DEFAULT '',
  username         TEXT NOT NULL DEFAULT '',
  password_enc     BLOB,                        -- AES-256-GCM (see §2.6 crypto)
  api_key_enc      BLOB,
  category         TEXT NOT NULL DEFAULT 'books',
  priority         INTEGER NOT NULL DEFAULT 1,  -- lower = tried first
  enabled          INTEGER NOT NULL DEFAULT 1 CHECK (enabled IN (0,1)),
  extra            TEXT NOT NULL DEFAULT '{}',
  last_test_at     TEXT,
  last_test_ok     INTEGER,
  last_test_message TEXT NOT NULL DEFAULT '',
  created_at       TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%fZ','now')),
  updated_at       TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%fZ','now'))
);
CREATE TABLE queue (
  id                 INTEGER PRIMARY KEY,
  book_id            INTEGER REFERENCES books(id) ON DELETE SET NULL,
  series_id          INTEGER REFERENCES series(id) ON DELETE SET NULL,
  series             TEXT NOT NULL DEFAULT '',
  num                TEXT NOT NULL DEFAULT '',
  title              TEXT NOT NULL,
  author             TEXT NOT NULL DEFAULT '',
  query              TEXT NOT NULL DEFAULT '',  -- per-item custom search query
  item_key           TEXT NOT NULL UNIQUE,      -- Python key: series || '|' || title (raw strings)
  status             TEXT NOT NULL DEFAULT 'pending'
                       CHECK (status IN ('pending','queued','searching','downloading','importing','completed','failed','missing','nopick','cancelled','paused')),
  stage              TEXT NOT NULL DEFAULT '',  -- '' | 'downloaded' | 'ingested' | 'verified' (Python `stage`)
  failed_stage       TEXT NOT NULL DEFAULT '',  -- '' | 'fetch' | 'ingest' | 'verify'
  verified           INTEGER NOT NULL DEFAULT 0 CHECK (verified IN (0,1)),
  reason             TEXT NOT NULL DEFAULT '',
  source             TEXT NOT NULL DEFAULT '',  -- 'libgen-direct' | 'zlib-phone' | '<indexer name>'
  download_client_id INTEGER REFERENCES download_clients(id) ON DELETE SET NULL,
  download_id        TEXT NOT NULL DEFAULT '',  -- client-side id (NZO id, infohash, libgen md5)
  candidate_md5      TEXT NOT NULL DEFAULT '',
  file               TEXT NOT NULL DEFAULT '',  -- work-dir path (Python state.file)
  ext                TEXT NOT NULL DEFAULT '',
  size               INTEGER,
  pages              INTEGER,
  mediaerrors        INTEGER,
  local_path         TEXT NOT NULL DEFAULT '',
  library_path       TEXT NOT NULL DEFAULT '',
  kavita_series_id   INTEGER,
  kavita_volume_id   INTEGER,
  pick               TEXT NOT NULL DEFAULT '',      -- JSON of the chosen candidate (state.pick)
  queries            TEXT NOT NULL DEFAULT '[]',    -- JSON string[]
  candidates         TEXT NOT NULL DEFAULT '[]',    -- JSON array, capped at 50 entries
  metadata_enrichment TEXT NOT NULL DEFAULT '',     -- JSON object (state.metadata_enrichment)
  progress           REAL,                          -- 0..100, NULL unknown
  size_left          INTEGER,
  attempts           INTEGER NOT NULL DEFAULT 0,
  retry_after        TEXT,
  added_at           TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%fZ','now')),
  updated_at         TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%fZ','now'))
);
CREATE INDEX idx_queue_status ON queue(status);
CREATE INDEX idx_queue_book   ON queue(book_id);
CREATE TABLE history (
  id                 INTEGER PRIMARY KEY,
  book_id            INTEGER REFERENCES books(id) ON DELETE SET NULL,
  series_id          INTEGER REFERENCES series(id) ON DELETE SET NULL,
  series             TEXT NOT NULL DEFAULT '',
  title              TEXT NOT NULL DEFAULT '',
  num                TEXT NOT NULL DEFAULT '',
  event_type         TEXT NOT NULL CHECK (event_type IN ('grabbed','download_failed','imported','import_failed','verify_failed','deleted','renamed','blocked','search')),
  source             TEXT NOT NULL DEFAULT '',
  indexer_id         INTEGER,
  download_client_id INTEGER,
  download_id        TEXT NOT NULL DEFAULT '',
  data               TEXT NOT NULL DEFAULT '{}', -- JSON: {md5,ext,path,kavita_volume_id,pages,reason,count,...}
  occurred_at        TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%fZ','now')),
  created_at         TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%fZ','now'))
);
CREATE INDEX idx_history_book ON history(book_id, occurred_at);
CREATE INDEX idx_history_type ON history(event_type, occurred_at);
CREATE TABLE blocklist (
  id         INTEGER PRIMARY KEY,
  book_id    INTEGER REFERENCES books(id) ON DELETE CASCADE,
  series_id  INTEGER REFERENCES series(id) ON DELETE CASCADE,
  title      TEXT NOT NULL DEFAULT '',
  title_norm TEXT NOT NULL DEFAULT '',
  hash       TEXT NOT NULL DEFAULT '',          -- md5 / infohash of the blocked release
  source     TEXT NOT NULL DEFAULT '',
  indexer_id INTEGER,
  reason     TEXT NOT NULL DEFAULT '',
  message    TEXT NOT NULL DEFAULT '',
  created_at TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%fZ','now'))
);
CREATE UNIQUE INDEX uq_blocklist_hash ON blocklist(hash) WHERE hash <> '';
CREATE INDEX idx_blocklist_title ON blocklist(title_norm);
CREATE TABLE jobs (
  id            INTEGER PRIMARY KEY,
  name          TEXT NOT NULL CHECK (name IN ('RefreshSeries','SearchMissing','SearchSeries','RSSSync','ImportScan','Backup','HealthCheck')),
  series_id     INTEGER REFERENCES series(id) ON DELETE CASCADE,
  book_id       INTEGER REFERENCES books(id) ON DELETE CASCADE,
  args          TEXT NOT NULL DEFAULT '{}',     -- JSON {grab?:bool,limit?:int,query?:string}
  status        TEXT NOT NULL DEFAULT 'queued' CHECK (status IN ('queued','running','succeeded','failed','cancelled')),
  priority      INTEGER NOT NULL DEFAULT 0,     -- higher runs first
  attempts      INTEGER NOT NULL DEFAULT 0,
  max_attempts  INTEGER NOT NULL DEFAULT 3,
  scheduled_for TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%fZ','now')),
  started_at    TEXT,
  finished_at   TEXT,
  duration_ms   INTEGER,
  trigger_src   TEXT NOT NULL DEFAULT 'manual' CHECK (trigger_src IN ('manual','api','scheduler','retry','cli')),
  message       TEXT NOT NULL DEFAULT '',       -- last error or one-line summary
  result        TEXT NOT NULL DEFAULT '{}',     -- JSON result summary
  log           TEXT NOT NULL DEFAULT '',       -- captured log, truncated to 64 KiB
  created_at    TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%fZ','now')),
  updated_at    TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%fZ','now'))
);
-- one active job per type (queued or running):
CREATE UNIQUE INDEX uq_jobs_active ON jobs(name) WHERE status IN ('queued','running');
CREATE INDEX idx_jobs_status ON jobs(status, scheduled_for);
CREATE INDEX idx_jobs_name   ON jobs(name, started_at);
CREATE TABLE notifications (
  id           INTEGER PRIMARY KEY,
  kind         TEXT NOT NULL CHECK (kind IN ('webhook','discord','telegram','email')),
  name         TEXT NOT NULL DEFAULT '',
  settings     TEXT NOT NULL DEFAULT '{}',      -- JSON non-secret: {url,method,headers,channel,chat_id,host,port,from,to}
  secret_enc   BLOB,                            -- bot token / password / signing secret
  on_grab      INTEGER NOT NULL DEFAULT 1 CHECK (on_grab IN (0,1)),
  on_import    INTEGER NOT NULL DEFAULT 1 CHECK (on_import IN (0,1)),
  on_failure   INTEGER NOT NULL DEFAULT 1 CHECK (on_failure IN (0,1)),
  on_health    INTEGER NOT NULL DEFAULT 0 CHECK (on_health IN (0,1)),
  enabled      INTEGER NOT NULL DEFAULT 1 CHECK (enabled IN (0,1)),
  last_sent_at TEXT,
  last_status  TEXT NOT NULL DEFAULT '',
  last_message TEXT NOT NULL DEFAULT '',
  created_at   TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%fZ','now')),
  updated_at   TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%fZ','now'))
);
CREATE TABLE settings (
  key        TEXT PRIMARY KEY,
  value      TEXT NOT NULL,                     -- JSON scalar/object
  updated_at TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%fZ','now'))
);
CREATE TABLE credentials (
  id             INTEGER PRIMARY KEY,
  kind           TEXT NOT NULL CHECK (kind IN ('libby_card','hoopla_card','ia_account','zlib_account','zlib_phone','libgen','hardcover_token','kavita_api','owned')),
  label          TEXT NOT NULL,                 -- e.g. "DoD MWR Library — Cameron"
  settings       TEXT NOT NULL DEFAULT '{}',    -- JSON non-secret: {library_key,username,card_name,enabled,priority}
  secret_enc     BLOB,                          -- JSON object of secret fields, AES-256-GCM
  secret_fields  TEXT NOT NULL DEFAULT '[]',    -- JSON string[] of encrypted field names, e.g. ["password","pin"]
  secret_mask    TEXT NOT NULL DEFAULT '',      -- "••••1234" derived at write time
  status         TEXT NOT NULL DEFAULT 'unknown' CHECK (status IN ('unknown','ok','login_failed','quota_exhausted','unsupported','disabled')),
  status_message TEXT NOT NULL DEFAULT '',
  priority       INTEGER NOT NULL DEFAULT 100,  -- lower = tried earlier in the chain
  enabled        INTEGER NOT NULL DEFAULT 1 CHECK (enabled IN (0,1)),
  last_test_at   TEXT,
  last_test_ok   INTEGER,
  created_at     TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%fZ','now')),
  updated_at     TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%fZ','now')),
  UNIQUE (kind, label)
);
CREATE TABLE loans (
  id            INTEGER PRIMARY KEY,
  credential_id INTEGER REFERENCES credentials(id) ON DELETE SET NULL,
  book_id       INTEGER REFERENCES books(id) ON DELETE SET NULL,
  source        TEXT NOT NULL,                  -- libby | hoopla | ia | zlib | owned
  external_id   TEXT NOT NULL DEFAULT '',       -- loan id / title id
  title         TEXT NOT NULL DEFAULT '',
  format        TEXT NOT NULL DEFAULT 'epub',
  state         TEXT NOT NULL DEFAULT 'active' CHECK (state IN ('active','returned','expired','failed')),
  borrowed_at   TEXT NOT NULL,
  expires_at    TEXT,
  returned_at   TEXT,
  data          TEXT NOT NULL DEFAULT '{}',
  created_at    TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%fZ','now')),
  updated_at    TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%fZ','now'))
);
CREATE INDEX idx_loans_active ON loans(state, expires_at);
CREATE INDEX idx_loans_cred   ON loans(credential_id);
CREATE TABLE quota_usage (
  id             INTEGER PRIMARY KEY,
  credential_id  INTEGER REFERENCES credentials(id) ON DELETE CASCADE,
  source         TEXT NOT NULL,
  day            TEXT NOT NULL,                 -- YYYY-MM-DD UTC
  used           INTEGER NOT NULL DEFAULT 0,
  limit_value    INTEGER,
  last_used_at   TEXT,
  UNIQUE (credential_id, source, day)
);
CREATE TABLE users (
  id              INTEGER PRIMARY KEY,
  username        TEXT NOT NULL,
  username_norm   TEXT NOT NULL UNIQUE,         -- NormName(username)
  email           TEXT NOT NULL DEFAULT '',
  password_hash   TEXT NOT NULL DEFAULT '',     -- "scrypt$32768$8$1$<salt-b64>$<hash-b64>" (empty for oidc-only)
  role            TEXT NOT NULL DEFAULT 'user' CHECK (role IN ('admin','user')),
  auth_source     TEXT NOT NULL DEFAULT 'local' CHECK (auth_source IN ('local','oidc')),
  oidc_subject    TEXT,
  oidc_issuer     TEXT,
  disabled        INTEGER NOT NULL DEFAULT 0 CHECK (disabled IN (0,1)),
  failed_logins   INTEGER NOT NULL DEFAULT 0,
  locked_until    TEXT,
  last_login_at   TEXT,
  created_at      TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%fZ','now')),
  updated_at      TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%fZ','now'))
);
CREATE UNIQUE INDEX uq_users_oidc ON users(oidc_issuer, oidc_subject) WHERE oidc_subject IS NOT NULL;
CREATE TABLE sessions (
  id          TEXT PRIMARY KEY,                 -- 16-byte hex id (informational)
  user_id     INTEGER NOT NULL REFERENCES users(id) ON DELETE CASCADE,
  token_hash  TEXT NOT NULL UNIQUE,             -- sha256 hex of the cookie token
  csrf_token  TEXT NOT NULL DEFAULT '',
  user_agent  TEXT NOT NULL DEFAULT '',
  ip          TEXT NOT NULL DEFAULT '',
  created_at  TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%fZ','now')),
  last_seen_at TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%fZ','now')),
  expires_at  TEXT NOT NULL,
  revoked_at  TEXT
);
CREATE INDEX idx_sessions_user ON sessions(user_id);
CREATE TABLE api_keys (
  id           INTEGER PRIMARY KEY,
  name         TEXT NOT NULL,
  key_hash     TEXT NOT NULL UNIQUE,            -- sha256 hex of the presented key
  prefix       TEXT NOT NULL,                   -- first 8 chars for display, e.g. "lr_AbC12"
  role         TEXT NOT NULL DEFAULT 'admin' CHECK (role IN ('admin','user')),
  enabled      INTEGER NOT NULL DEFAULT 1 CHECK (enabled IN (0,1)),
  last_used_at TEXT,
  expires_at   TEXT,
  created_at   TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%fZ','now'))
);
```

**Seeded rows** (inserted once by `seed()` when absent, never overwritten): `settings` keys —
`scheduler.enabled=true`, `scheduler.tick_seconds=15`, `scheduler.RefreshSeries.interval_seconds=86400`,
`scheduler.SearchMissing.interval_seconds=604800`, `scheduler.RSSSync.interval_seconds=1209600`,
`scheduler.ImportScan.interval_seconds=120`, `scheduler.Backup.interval_seconds=86400`,
`scheduler.HealthCheck.interval_seconds=3600`, `search.grab_after_search=true`,
`import.preferred_format="epub"`, `import.min_pages=1`, `backup.keep=7`,
`health.probe_cache_seconds=300`, `ui.title="Librarry"`.
Also seed one `indexers` row when the table is empty: `name="libgen", kind="libgen", enabled=1,
priority=10, extra={"base_url":<cfg libgen.base_url>,"fallback_url":<cfg libgen.fallback_url>}` — the
built-in source stays first-class (plan §3).

### 1.4 `internal/store` API surface (names are the contract)

`store.Open(ctx, path) (*DB, error)` → opens, chmod, `Migrate`, `Seed`. `DB` wraps `*sql.DB` +
helpers: `Now()`, `Tx(ctx, func(*sql.Tx) error) error`, `GetSetting/SetSetting`, plus per-table files
(`series.go`, `books.go`, `files.go`, `queue.go`, `history.go`, `blocklist.go`, `indexers.go`,
`download_clients.go`, `jobs.go`, `credentials.go`, `users.go`, `sessions.go`, `apikeys.go`,
`loans.go`, `quota.go`, `notifications.go`). Each exposes `Get/List/Create/Update/Delete` with
explicit filter structs (`SeriesFilter{Monitored *bool, Query string, Limit, Offset}`).
`internal/store/dbimport` holds the importer (§1.5). `internal/crypto` holds the secret box (§2.6).

### 1.5 `librarry db-import`

**Command**

```
librarry db-import [--config FILE] [--home DIR]
   [--queue PATH] [--state PATH] [--watchlist PATH] [--series-map PATH]
   [--from-ssh HOST] [--kavita-db PATH] [--kavita-ssh HOST:PATH]
   [--library-root PATH] [--skip-kavita] [--dry-run] [--json]
```

**Source resolution** (first match wins, per file):
1. explicit flag path (local file; must exist → else exit 2 `file not found`).
2. `queue.json`: `<home>/queue.json`; `state.json`: `<home>/state.json`; `watchlist.json`: `<home>/watchlist.json`.
3. `series-map.json`: if `[general] backend = "ssh"` and `[ssh] series_map` is set → read via
   `ssh -o BatchMode=yes -o ConnectTimeout=10 <host> cat <series_map>` (run with `--from-ssh HOST`
   overriding `ssh.host`); else local `[ssh] series_map` path if it exists; else skip with a note.
   An explicit `--series-map` may be `ssh:<host>:<path>` to force remote.
4. `--kavita-db PATH`: local file, opened read-only (§1.1). `--kavita-ssh HOST:PATH`: run
   `ssh -o BatchMode=yes HOST "sqlite3 -readonly -json PATH \"<query>\""`; if `sqlite3` is missing
   or the SSH call fails, print `note: kavita import skipped (<reason>)` and continue (never fatal).
5. Missing optional files are notes, not errors. Missing `queue.json` + `state.json` is fine (empty).

**Execution**: one `BEGIN IMMEDIATE` transaction around all writes; all-or-nothing. `--dry-run`
does the full import in a transaction and ROLLS BACK, printing the same report. Rows carry provenance
in `sources` (JSON array; union, never lost). Kafka-style no deletes: `db-import` never deletes rows.

**Per-source rules**

| Step | Source | Writes |
|---|---|---|
| a | watchlist.json | `series` (create/update, `monitored=1`), `authors` |
| b | series-map.json | `series` (+`library_relpath`=`dst`, author from filename/dst), `books`, `files` (source `seriesmap`), `authors` |
| c | queue.json | `series` if missing (monitored **unchanged**), `books`, `queue`, `authors` |
| d | state.json | `books.status`, `queue.*` (state merge), `files` (when verified), `history` (1 `imported` seed per book+path), `kavita_series_id` |
| e | Kavita (optional) | `series.kavita_series_id/library_id/volume_count`, `files` (match by path/relpath), `files.kavita_mediafile_id/kavita_pages`, link `books.kavita_*` |

All series/author/book strings go through the normalisers in §0. Series is matched by
`name_norm`; when creating from a series-map `dst` the series name is the last path segment and
the author is the first segment (e.g. `Chuck Dixon/Levon Cade` → author `Chuck Dixon`, series
`Levon Cade`). Series-map `filename` is parsed with
`^(?P<series>.+?) (?P<num>\d{2,3}) - (?P<title>.+?) - (?P<author>.+)$`; on no-match fall back to
`entry.title` + series/dst author, `series_index = NULL`. Num formatting is 2-digit zero-padded
but 3-digit numbers must be accepted (plan §6). Synthetic `files.path` =
`<library-root>/<dst>/<filename>.epub`, `exists_flag=0`, `verified=0`, `source=seriesmap`.
`--library-root` default: `[ssh] library` when backend=ssh else `[general] library_dir`.
`files.format` is taken from the filename's extension when present.

**Python key → DB row mapping**

`queue.json` item: `{series, num, title, author, query}`

| Python key | DB destination |
|---|---|
| `series` | `series.name` (create if absent, `monitored` untouched, sources += "queue"); `queue.series`; `books.series_id` |
| `num` | `books.series_index_raw = num`; `books.series_index = parseFloat(num)` (NULL if non-numeric); `queue.num` |
| `title` | `books.title` (+`title_norm`); `queue.title` |
| `author` | `NormalizeAuthor()` → `authors.name/name_norm`; `books.author`/`author_id`; `queue.author` |
| `query` | `queue.query` |
| (derived) | `queue.item_key = series + "|" + title` (raw, exact Python `item_key()`); `books.status` per state (below). `queue.status='pending'`, `stage=''`, `verified=0` |

`state.json` entry, key `"<series>|<title>"` (joined to `queue.item_key` **verbatim**; if no queue
row exists for that key, the item is imported as a queue row with `status` from state, and
`series`/`title` split on the first `|`):

| State key | DB destination |
|---|---|
| `status` | `queue.status` (map below) and `books.status` (map below) |
| `stage` | `queue.stage`; `verified = 1` when `status="downloaded" && stage="verified"` |
| `failed_stage` | `queue.failed_stage` |
| `source` | `queue.source` |
| `file` | `queue.file`; if `library_path`/`local_path` absent, `files.path = file` (format=`ext`) |
| `ext` | `queue.ext`; `files.format` |
| `size`, `pages`, `mediaerrors` | `queue.size/pages/mediaerrors`; `files.size/page_count` (`mediaerrors` → `files.kavita_pages` unchanged, keep at 0) |
| `local_path`, `library_path` | `queue.local_path`, `queue.library_path` (no columns → store as-is; `library_path` preferred for `files.path`) |
| `reason` | `queue.reason` |
| `pick` | `queue.pick` (JSON object) |
| `queries` | `queue.queries` (JSON array) |
| `candidates` | `queue.candidates` (JSON array, cap 50) |
| `metadata_enrichment` | `queue.metadata_enrichment` (JSON) |
| `kavita_series_id`, `kavita_volume_id` | `queue.kavita_series_id`, `queue.kavita_volume_id` |
| `updated` (`"YYYY-MM-DD HH:MM:SS"` local) | `queue.updated_at` (parsed as local time → RFC3339 UTC; unparseable → import time); `history.occurred_at` |
| (verified only) | `files` row: `path = library_path or local_path or file`, `format = ext`, `verified=1`, `exists_flag=1`, `source='queue'`; `history` row `event_type='imported'`, `data={"seed":"import","path":…,"md5":pick.md5 if any}` — inserted only when no `history` row exists for `(book_id, event_type='imported', data->>'$.path' = path)`. |

Status map (state `status` → `queue.status`, `books.status`):

| state.status | queue.status | queue stage kept | books.status |
|---|---|---|---|
| `downloaded` + `stage=verified` | `completed` | `verified` | `imported` |
| `downloaded` + `stage` in `downloaded`,`ingested` | `importing` | kept | `grabbed` |
| `failed` | `failed` | — | `failed` |
| `nopick` / `missing` | `nopick` / `missing` | — | `missing` |
| `pending` / absent | `pending` | — | `wanted` |

`watchlist.json` entry: `{series, author, match, last_num, query}`

| Python key | DB destination |
|---|---|
| `series` | `series.name` / `name_norm`; sources += "watchlist"; **`monitored = 1`** |
| `author` | `authors` row; `series.author_id`, `series.author` |
| `match` | `series.match_tokens` (JSON array, sorted, as stored) |
| `last_num` | `series.last_num` — rule: `MAX(existing, file value)`; single source of truth for "new volume" detection |
| `query` | `series.query` |
| (derived) | if table empty or entry monitored previously 0 → `series.monitored=1`; never set 0 from a file |

`series-map.json` entry: `{title, author_last, title_tokens, dst, filename}`
→ `series` (`name` from `dst` last segment, `library_relpath = dst`, `author` from `dst` first
segment or parsed filename author, sources += "series-map") ; `books` (`title = entry.title`,
`series_id`, `series_index` from filename, sources += "series-map") ; `files` (synthetic path,
`relpath = dst + "/" + filename + ".epub"`, `source='seriesmap'`, `exists_flag=0`).
`title_tokens`/`author_last` are not stored (derived on demand); they are verified at import time
for consistency (log a note on mismatch, do not fail).

**Kavita sqlite (read-only)** — queries, in order:
`SELECT Id, Name, FolderPath, LibraryId, Pages, CoverImageFileId FROM Series WHERE LibraryId = ?`
(with `library_id` from config, default 1);
`SELECT Id, SeriesId, Name, Number, Pages FROM Volume`;
`SELECT MF.Id, MF.FilePath, MF.Format, MF.Pages, C.VolumeId FROM MangaFile MF JOIN Chapter C ON C.Id = MF.ChapterId`.
Mapping: series matched by `NormName(Name)`; if found → set `kavita_series_id`, `kavita_library_id`,
`kavita_volume_count = COUNT(Volume)`, sources += "kavita"; if not found → create a series with
`sources=["kavita"]`, `monitored=0`, `last_num = highest numeric Volume.Number/Name`. Volumes link
to `files` by `relpath` (`FolderPath` basename + filename) or by `MangaFile.FilePath` substring
match against `files.path` → set `kavita_mediafile_id`, `kavita_pages`, and `exists_flag=1` if the
path is in the library root (Kavita obviously has it). A volume with no matching book/file is
**not** turned into a book; keep a count (`report.kavita_unmatched_volumes`). Kavita import is
optional and absent → note.

**Idempotency rules**
- Every row is upserted by its natural key: `authors.name_norm`, `series.name_norm`,
  `books(COALESCE(series_id,0), title_norm)`, `files.path`, `queue.item_key`, `history`
  (dedupe on `(book_id,event_type, data->'$.path'/md5)` for seeded 'imported' rows only),
  `credentials(kind,label)`, `settings.key`.
- Repeated `db-import` with unchanged files changes nothing: report shows `0 created, 0 updated`.
- `monitored`: watchlist presence sets 1; never set to 0 by import. Public API is the only way to 0.
- `last_num`: `MAX(existing, imported)`.
- `queue`: state fields overwrite when the state entry's `updated` is **newer** than the row's
  `updated_at`; otherwise keep (a re-import of an older state.json cannot regress a newer row).
  `queue.status`/`stage`/`reason`/`file`/`ext` etc. follow the winning entry as a set.
- `books.status`: recomputed from the queue row after merge (map above); `imported` is sticky —
  never downgrade a book that already has a verified `files` row.
- `sources` arrays are unioned (stable sorted, deduped).
- `history`: seeded rows only; never delete or duplicate. History rows created by jobs are tagged
  `data.origin="job"`; imported seeds `data.origin="db-import"` — dedupe only within
  `data.origin="db-import"`.
- Report output (stdout text; `--json` → the same as JSON):
  ```
  db-import: <db path> (schema v1)
  watchlist   read  25  series created 21 updated 4
  series-map  read 925  series created 890 updated 35   books created 925  files created 925
  queue       read   1  books created 1  queue created 1
  state       read   1  queue updated 1  files created 1  history seeded 1
  kavita      read 2000 series linked 1990 created 10  files matched 1900  unmatched volumes 12
  totals: series 2002  authors 512  books 1926  files 1926  queue 1  history 1
  dry-run: rolled back
  ```
- Exit codes: 0 ok (notes allowed), 1 unexpected (DB error), 2 bad usage/source not found.
- After import, `librarry report --missing` and `librarry status` read the **DB** when it exists
  (`--source db|json`, default `auto` = db if `<home>/librarry.db` else json). `report --missing`
  = `SELECT` books where `status NOT IN ('imported','unmonitored')` or no verified file, same
  columns/JSON field names as Python `report.report_missing` rows (`series, num, title, author,
  status, reason, key`).

### 1.6 Phase 1 acceptance tests

- `internal/store`: migration from scratch → `user_version=1`, 20 tables present; second `Migrate` = no-op; checksum tamper → error; `pre-1` backup created only on upgrade.
- `dbimport` golden fixture (copy of `~/.local/share/book-acquire/{queue,state,watchlist}.json` + a small series-map + a test Kavita sqlite fixture under `testdata/`): asserts counts from the report, status maps, `monitored`/`last_num` rules, provenance arrays.
- Idempotency: run twice → second run reports 0 created / 0 updated, row counts identical.
- Re-import with older `state.json` does not regress a newer queue row; state with missing queue row creates one.
- CLI: `db-import --dry-run` leaves the DB byte-identical; `db-info --json` counts match.
- Keep `go test ./...` green, acceptance suite untouched.

---

## 2. PHASE 2 — Daemon/API

### 2.1 Config additions (`internal/config`)

Existing keys/`BOOK_ACQUIRE_*` env overrides unchanged. New TOML blocks (all optional, defaults shown):

```toml
[database]
path = ""                          # default <home>/librarry.db

[api]
listen = "127.0.0.1:8787"          # env BOOK_ACQUIRE_API_LISTEN
public_url = ""                    # used in links/notifications
base_path = ""                     # optional path prefix, e.g. "/librarry"
api_key = ""                       # bootstrap admin key (shown once, env LIBRARRY_API_KEY preferred)
read_timeout = "30s"
write_timeout = "120s"             # long searches
shutdown_grace = "20s"
request_log = true

[auth]
mode = "local"                     # local | oidc | both   (phase 2 implements local only)
cookie_name = "librarry_session"
cookie_secure = false              # true behind HTTPS proxy
session_ttl = "720h"
admin_username = "admin"           # first-run admin if users table is empty
admin_password_file = ""           # optional file; else env LIBRARRY_ADMIN_PASSWORD; else generated & printed once

[auth.oidc]                        # parsed and exposed in GET /api/v1/config; not active until phase 7
enabled = false
issuer_url = ""
client_id = ""
client_secret = ""
scopes = ["openid", "profile", "email"]
allowed_emails = []
allowed_groups = []
admin_groups = []
username_claim = "preferred_username"

[scheduler]
enabled = true
tick = "15s"
# intervals (Go duration or integer seconds); per-job overrides live in the settings table
```

`scheduler.*.interval_seconds` are read from `settings` (seeded §1.3); `[scheduler] tick` and
`enabled` from TOML. Config resolution order unchanged (`--config` → `$BOOK_ACQUIRE_CONFIG` →
`./book-acquire.toml` → defaults). `initiate`/`init` templates gain the blocks above (commented
out is fine except `[api]`).

### 2.2 Process model — `librarry serve`

- One static binary; `librarry serve [--config] [--home] [--listen ADDR] [--no-scheduler] [--admin-password-file FILE]`. Flags override config.
- Startup sequence: load config → `Settings.Ensure()` (home/ work/ logs/ 0700) → acquire single-instance `flock` on `<home>/serve.lock` (fail exit 1 `librarry is already running (pid …)`) → `store.Open` (migrate + seed) → `crypto.LoadOrCreateKey(<home>/secret.key, 0600)` → ensure admin user if `users` empty (password: `--admin-password-file` > file in config > env `LIBRARRY_ADMIN_PASSWORD` > 24-char random printed once to stdout as `admin password: <pw> (shown once)`) → build `jobs.Manager` → start worker goroutine → start scheduler goroutine (unless `--no-scheduler`) → `api.NewServer` on `net/http.Server` with `ReadHeaderTimeout` → wait for SIGINT/SIGTERM → graceful shutdown: stop accepting, cancel job ctx, wait `shutdown_grace`, `store.Close()`.
- Goroutines: HTTP server, jobs worker (1), scheduler ticker (1). Logging: `slog` JSON to stdout; one middleware log line per request `{ts, level, msg:"http", method, path, status, dur_ms, request_id, user, ip}`; secrets/headers omitted.
- Startup log line includes version, listen address, DB path+version, schema version, scheduler state, admin bootstrap action. Exit codes: 0 clean signal, 1 fatal, 2 usage.

### 2.3 HTTP conventions

- Base `/api/v1` (plus optional `base_path`). JSON UTF-8; request bodies `application/json`; unknown fields rejected (`DisallowUnknownFields`) → 400 `validation_failed`.
- Authenticated identity is attached to context: `{Kind: "session"|"apikey", UserID, Username, Role}`.
- Error envelope (all non-2xx, including 401/403/404):
  ```json
  {"error": {"code": "not_found", "message": "series 42 not found", "status": 404,
             "details": {"field": "..."}, "request_id": "3f9a…"}}
  ```
  Codes: `bad_request`(400), `unauthorized`(401), `forbidden`(403), `not_found`(404), `method_not_allowed`(405), `conflict`(409), `validation_failed`(422), `rate_limited`(429), `unsupported`(501), `internal`(500). `details` is optional object. Message never contains secrets.
- Collections: `{"page":1,"page_size":50,"total":123,"items":[…]}`. Defaults `page=1`, `page_size=50`, max 250; invalid → 400. Single resources: bare object. Create → 201 + `Location`; update → 200 with the resource; delete → 204 with empty body (or 200 `{"deleted":true}` — pick **204**).
- Filters in query strings; booleans are `true|false`. `X-Request-Id` echoed (generated if absent).
- Timestamps RFC3339 UTC. IDs numeric. Unknown path → 404 envelope.

### 2.4 Auth

**Transport**
- Machine: header `x-api-key: <key>` (also accepted: `Authorization: Bearer <key>`).
- Browser/session: `POST /api/v1/auth/login` sets `librarry_session=<token>`; `Cookie` identifes the session. Cookie: `HttpOnly; SameSite=Lax; Path=/` (+`Secure` when `auth.cookie_secure`), `Max-Age = session_ttl`.
- Precedence: `x-api-key`/Bearer → API key auth; else session cookie; else 401 `unauthorized`.
- Public endpoints: **only** `GET /api/v1/system/health` (no auth, minimal body). Every other `/api/v1/*` route requires auth. `/api/v1/system/status` requires auth (key or session).

**API keys**
- Format: `lr_` + base64url(24 random bytes) = 35 chars. Stored `api_keys.key_hash = sha256(token) hex`, `prefix = key[:8]`. Key is shown exactly once on create (`POST /api/v1/apikey` → 201 `{"id":1,"name":"prowlarr","key":"lr_…","role":"admin","created_at":…}`); list responses include `prefix`, never the key.
- Bootstrap: `[api] api_key` (or env `LIBRARRY_API_KEY`) is accepted as a full admin key if non-empty; compared in constant time; not stored in DB. `librarry apikey create|list|revoke` CLI exists for headless setup and does not need the server running (writes DB directly).
- Constant-time compare via sha256 hash lookup; a disabled/expired key → 401 `unauthorized`; an authenticated key whose role is `user` hits an admin route → 403 `forbidden`. Update `last_used_at` at most once per minute.

**Local accounts**
- Password hash: `scrypt(password, salt(16 random bytes), N=32768, r=8, p=1, keyLen=32)`; stored `scrypt$32768$8$1$<salt-b64>$<hash-b64>`; verify with `subtle.ConstantTimeCompare`. Min password length 10 on create/change (422 otherwise).
- `POST /api/v1/auth/login {username,password}` → 200 `{"user":{id,username,email,role,auth_source}}` + `Set-Cookie`; wrong user or password → 401 `unauthorized` (same message, no user enumeration) and counts against the rate limit. 5 attempts / 5 min per username **and** per source IP → 429 `rate_limited` with `Retry-After: <seconds>`. DB counters: `users.failed_logins++`, `locked_until = now+15m` after 10 consecutive failures (login with locked account → 429). Successful login resets them and sets `last_login_at`.
- Sessions: token = base64url(32 random bytes); row `sessions` with `token_hash = sha256(token)`, `expires_at = now + auth.session_ttl`, `last_seen_at`. Each authenticated request slides `last_seen_at`; expired/revoked → 401 and row deleted (cron/job sweep on `HealthCheck`). Max 10 active sessions per user (oldest revoked). `POST /api/v1/auth/logout` sets `revoked_at` and clears the cookie. `POST /api/v1/auth/password {current,new}` requires `current`; revokes other sessions of the user.
- Roles: `admin` = everything. `user` = read-only catalog/queue/history/wanted/sources + `POST /search`, `POST /search/interactive`, `POST /command` for `SearchMissing|SearchSeries|RSSSync|ImportScan` + own password/me. `admin` adds: config PUT, `/config/settings`, `/indexer*`, `/downloadclient*`, `/credential*`, `/user*`, `/apikey*`, `POST /command` for `RefreshSeries|Backup|HealthCheck`, `DELETE /series|book|queue|history`.
- OIDC (phase 7, not implemented): routes reserved and return 501 `unsupported` with `details: {code: "oidc_not_configured"}`: `GET /api/v1/auth/oidc/start`, `GET /api/v1/auth/oidc/callback`. `GET /api/v1/auth/me` includes `"oidc": {"enabled": bool, "issuer_url": "…"}`.

**Secrets at rest** (`internal/crypto`)
- `secret.key`: 32 random bytes, file mode `0600`, dir `0700`, generated at first `serve`/`db-import`/`apikey`. Never logged; never served. `Backup` copies it next to the DB.
- AES-256-GCM: `nonce(12) || ciphertext || tag(16)`; AAD = `"librarry-v1"`. `EncryptJSON(v any)` / `DecryptJSON(b, &dst)`. Used for `credentials.secret_enc`, `download_clients.password_enc|api_key_enc`, `notifications.secret_enc`. Indexer `api_key` is plaintext in DB (masked in every response).

### 2.5 Endpoints (all under `/api/v1`; "any" = any authenticated role, "admin" = admin only; "public" = no auth)

**JSON object shapes** (referenced below; `null` fields are omitted with `omitempty` unless noted)

```json
// Series
{"id":1,"name":"Levon Cade","author":"Chuck Dixon","author_id":9,"monitored":true,"last_num":12,
 "match":["cade","levon"],"query":"","status":"continuing","library_relpath":"Chuck Dixon/Levon Cade",
 "kavita_series_id":812,"kavita_library_id":1,"kavita_volume_count":12,"meta_ref":"",
 "book_count":12,"owned_count":12,"missing_count":0,"sources":["watchlist","series-map","kavita"],
 "last_refreshed_at":null,"added_at":"2026-12-31T20:00:00.000Z","updated_at":"2026-12-31T20:00:00.000Z"}

// Book (summary / detail adds files[], editions[], queue, history[])
{"id":55,"series_id":1,"series":"Levon Cade","series_index":3,"series_index_raw":"3",
 "title":"Run","title_norm":"run","author":"Chuck Dixon","author_id":9,"year":null,"isbn":"",
 "language":"en","monitored":true,"status":"imported","meta_ref":"",
 "files":[{"id":61,"path":"/srv/books/library/Chuck Dixon/Levon Cade/Levon Cade 03 - Run - Chuck Dixon.epub",
           "relpath":"Chuck Dixon/Levon Cade/Levon Cade 03 - Run - Chuck Dixon.epub","format":"epub",
           "size":512344,"page_count":240,"verified":true,"exists":true,"kavita_mediafile_id":9912,
           "kavita_pages":240}],
 "queue":{"id":7,"status":"completed","stage":"verified","verified":true,"reason":""},
 "added_at":"…","updated_at":"…"}

// Queue item
{"id":7,"book_id":55,"book":{"id":55,"series":"Levon Cade","series_index":3,"title":"Run","author":"Chuck Dixon"},
 "series":"Levon Cade","num":"3","title":"Run","author":"Chuck Dixon","status":"completed","stage":"verified",
 "verified":true,"progress":100,"size":512344,"size_left":0,"source":"libgen-direct",
 "download_client":"builtin","download_id":"2ca43bc…","candidate_md5":"2ca43bc…","attempts":1,
 "reason":"","retry_after":null,"added_at":"…","updated_at":"…"}

// History item
{"id":31,"book_id":55,"series_id":1,"series":"Levon Cade","title":"Run","num":"3",
 "event_type":"imported","source":"libgen-direct","download_id":"2ca43bc…",
 "data":{"path":"/srv/books/library/…/Levon Cade 03 - Run - Chuck Dixon.epub","pages":240,"md5":"2ca43bc…"},
 "occurred_at":"2026-12-31T20:04:05.123Z"}

// Job / command
{"id":12,"name":"SearchMissing","status":"running","series_id":1,"book_id":null,
 "args":{"grab":true,"limit":0},"priority":0,"attempts":1,"max_attempts":3,
 "scheduled_for":"…","started_at":"…","finished_at":null,"duration_ms":null,"trigger":"api",
 "message":"","result":{},"log":"…","created_at":"…","updated_at":"…"}

// Indexer
{"id":1,"name":"libgen","kind":"libgen","url":"","api_key":"","api_path":"/api","categories":[7000],
 "priority":10,"enabled":true,"enable_automatic_search":true,"enable_interactive_search":true,
 "extra":{"base_url":"https://libgen.gl","fallback_url":"https://libgen.bz"},
 "last_test_at":null,"last_test_ok":null,"last_test_message":""}

// DownloadClient
{"id":1,"name":"builtin","kind":"builtin","protocol":"http","host":"","port":null,"use_ssl":false,
 "url_base":"","username":"","password":"","api_key":"","category":"books","priority":1,"enabled":true,
 "extra":{},"last_test_at":null,"last_test_ok":null,"last_test_message":""}

// Credential (secrets never returned)
{"id":3,"kind":"libby_card","label":"DoD MWR Library — Cameron",
 "settings":{"library_key":"dod","username":"cam@example.com","enabled":true},
 "secret_fields":["pin"],"secret_mask":"••••1234","secret_set":true,"status":"ok","status_message":"",
 "quota":{"limit":5,"used":1,"day":"2026-12-31"},"priority":10,"enabled":true,
 "last_test_at":"…","last_test_ok":true}

// Source (registry entry)
{"kind":"libby_card","label":"Libby / OverDrive library card","description":"Read public-library ebooks",
 "fields":[{"name":"library_key","type":"text","required":true,"secret":false,"help":"e.g. dod"},
           {"name":"username","type":"text","required":true,"secret":false},
           {"name":"pin","type":"password","required":true,"secret":true}],
 "capabilities":["search","borrow","download"],"implemented":false,"usable":false,"credential_id":null,
 "reason":"adapter available from phase 3b"}
```

**Endpoints**

| Method & path | Role | Request | Response |
|---|---|---|---|
| `GET /system/health` | public | — | 200 `{"status":"ok"\|"warning"\|"error","version":"0.2.0"}`; 503 if DB unreachable. With auth also returns full `checks[]` (see §2.7). |
| `GET /system/status` | any | — | 200 `{"version","commit","build_date","started_at","uptime_ms","os","arch","database":{"path","schema_version","ok","size_bytes","wal"},"counts":{"series","monitored_series","books","files","queue","history","jobs_queued","jobs_running"},"config_file","backend","scheduler":{"enabled","jobs":[{"name","interval_seconds","last_run_at","next_run_at"}]},"auth":{"mode","users":2,"api_keys":3},"health":{"status","errors","warnings"}}` |
| `GET /system/settings` | any | — | 200 `{"items":[{"key","value"}]}` (the `settings` table) |
| `PUT /system/settings` | admin | `{items:[{key,value}]}` or `{key:value,…}` | 200 same shape; unknown key → 422 `validation_failed` |
| `GET /config` | any | — | 200 redacted effective config: `{"config_file","general":{"home","backend","library_dir"},"libgen":{"base_url","fallback_url"},"ssh":{"host","inbox","ingest","library","series_map","watcher_cmd","sweep_cmd","kavita_db","kavita_url","library_id","kavita_api_key":"••••1234"},"zlib_phone":{"enabled","serial"},"database":{"path"},"api":{"listen","base_path","public_url","api_key":"••••"},"auth":{"mode","session_ttl","cookie_secure","oidc":{"enabled","issuer_url","client_id","client_secret":"••••","allowed_emails","allowed_groups","admin_groups"}},"scheduler":{"enabled","tick"}}` |
| `PUT /config` | admin | subset of the same shape (write-only secrets accepted plaintext; "" = clear) | 200 `{"updated":true,"requires_restart":false,"restart_fields":[]}`; writes TOML atomically (tmp + rename, 0600) to the config path; `api.listen`/`api.base_path`/`database.path`/`auth.mode` set `requires_restart` |
| `POST /system/backup` | admin | — | 202 job (`Backup`), see command |
| `GET /system/backup` | admin | — | 200 `{"items":[{"name":"librarry-20261231-033000.db","path","size_bytes","created_at"}]}` (files in `<home>/backups`) |

**Series / books**

| Method & path | Role | Request | Response |
|---|---|---|---|
| `GET /series` | any | `?monitored=&q=&author_id=&status=&sort=name\|added_at\|last_num&order=asc\|desc&page=&page_size=` | 200 collection of Series; `q` matches name/author substring (case-insensitive) |
| `GET /series/{id}` | any | — | 200 Series + `"books":[Book summary,…]` (ordered `series_index IS NULL, series_index`) |
| `POST /series` | admin | `{name, author?, monitored?, last_num?, match?[], query?, status?, library_relpath?}` | 201 Series; 409 `conflict` `{code:"series_exists", existing_id}` on `name_norm` clash; 422 validation |
| `PATCH /series/{id}` | admin | any subset of `{name, author, monitored, last_num, match, query, status, library_relpath}` | 200 Series; 404 if missing; 409 on rename clash |
| `PUT /series/{id}` | admin | full editable object (same fields, missing → zero) | 200 Series |
| `DELETE /series/{id}` | admin | `?force=false` | 204; 409 `conflict` `{code:"series_has_tracked_items", queue: n, history: n}` unless `force=true` (then cascade books/files/queue/history rows) |
| `GET /book` | any | `?series_id=&monitored=&status=&q=&has_file=&page=&page_size=` | 200 collection of Book summaries |
| `GET /book/{id}` | any | — | 200 Book detail (with `files[]`, `editions[]`, `queue`, `history[]` last 50) |
| `GET /book/lookup` | any | `?q=&isbn=&title=&author=` | 200 `{"query","results":[{"title","author","year","isbn","language","publisher","pages","cover_url","source":"openlibrary"\|"googlebooks","source_id","edition_count"}]}` — external metadata lookup, **no DB writes**; empty query → 422; provider failure → 200 with `results: []` and `"note"` |
| `PATCH /book/{id}` | admin | subset `{title, series_index, series_index_raw, year, isbn, monitored, status}` | 200 Book; monitored=false forces `status="unmonitored"` |
| `POST /book` | admin | `{series_id?, series_index?, title, author?, year?, isbn?, monitored?}` | 201 Book; 409 on duplicate `(series,title_norm)` |
| `DELETE /book/{id}` | admin | `?force=false` | 204; 409 if tracked queue/history rows unless `force=true` |

**Queue / history / wanted**

| Method & path | Role | Request | Response |
|---|---|---|---|
| `GET /queue` | any | `?status=active\|all\|<status>` (default `active` = pending,queued,searching,downloading,importing) `&series_id=&page=` | 200 collection of Queue item |
| `GET /queue/{id}` | any | — | 200 Queue item + `candidates` + `pick` + `metadata_enrichment` + `library_path` |
| `DELETE /queue/{id}` | admin | `?remove_from_client=false&blocklist=false` | 204; sets `status='cancelled'` (row kept for history); `blocklist=true` inserts `blocklist` row with `hash=candidate_md5, reason="manual"` |
| `GET /history` | any | `?event_type=&book_id=&series_id=&since=RFC3339&page=&page_size=` | 200 collection of History item (newest `occurred_at` first) |
| `GET /history/{id}` | any | — | 200 History item |
| `DELETE /history/{id}` | admin | — | 204 |
| `GET /wanted/missing` | any | `?series=<name or id>&monitored=true&page=&page_size=` | 200 collection of `{"book_id","series_id","series","series_index","title","author","status","reason","added_at"}`; `total` = count. A book is missing when it has no `files` row with `verified=1` and `books.status <> 'unmonitored'` and `books.monitored=1` and its series is monitored (or standalone). All counts returned even when `page_size` truncates. |
| `GET /wanted/cutoff` | any | `?series=&page=` | 200 collection of `{"book_id","series","series_index","title","current":{"format","pages","mediaerrors"},"reason":"non-epub"\|"low_pages"\|"media_errors"}`; rule: has a verified file AND (`format <> settings import.preferred_format` OR `pages < settings import.min_pages` OR `mediaerrors > 0`) |

**Search**

| Method & path | Role | Request | Response |
|---|---|---|---|
| `GET /search` | any | `?q=&author=&series_id=&limit=25` | 200 `{"query","results":[{"id":"libgen:2ca43bc…","title","author","year","ext","lang","size","size_bytes","source","indexer_id","md5","score","recall","precision","blocklisted":false,"owned":false}],"sources_used":["libgen"],"errors":[]}`. Uses `internal/sources` (libgen) in phase 2; indexer providers join in phase 3. Empty `q` → 422. |
| `POST /search/interactive` | any | `{query, author?, series_id?, book_id?, indexer_ids?[], limit?}` | 200 `{"query","book_id"?, "results":{"<source>":[{"id","title","author","year","ext","lang","size_bytes","score","recall","precision","blocklisted","owned","canGrab","download_id","info_url","reject_reasons":[]}]}}`; `canGrab=false` when blocklisted/owned/JUNK-filtered (ported `watch` filters); never mutates the DB |

**Indexers / download clients**

| Method & path | Role | Request | Response |
|---|---|---|---|
| `GET /indexer` | admin | — | 200 `{"items":[Indexer]}` (api_key masked `••••1234`) |
| `GET /indexer/{id}` | admin | — | 200 Indexer |
| `POST /indexer` | admin | `{name, kind, url?, api_key?, api_path?, categories?[], priority?, enabled?, enable_automatic_search?, enable_interactive_search?, extra?}` | 201 Indexer; 409 on name clash; 422 on unknown kind |
| `PUT /indexer/{id}` / `PATCH /indexer/{id}` | admin | same | 200 Indexer; `api_key:"••••1234"` or omitted in a PATCH keeps the stored value |
| `DELETE /indexer/{id}` | admin | — | 204 |
| `POST /indexer/test` | admin | unsaved indexer body (same as POST) | 200 `{"ok":bool,"message","elapsed_ms","details":{…}}` — **always 200**, failure is in `ok`/`message`. Tests: `torznab`/`newznab` → `GET <url>?t=caps&apikey=<key>` (accepts `<caps>` XML or JSON with `categories`); `libgen` → HTTP GET `extra.base_url`; `zlib_phone` → `adb get-state` succeeds for `extra.serial` (if `adb` missing → ok=false, message). |
| `POST /indexer/{id}/test` | admin | — | 200 same; updates `last_test_at/ok/message` on the row |
| `GET/POST/PUT/PATCH/DELETE /downloadclient[/{id}]` + `POST /downloadclient/test`, `POST /downloadclient/{id}/test` | admin | DownloadClient body (`password`, `api_key` write-only; GET masks) | as indexers. Tests: `builtin` → library dir writable (`ok=true`), `sabnzbd` → `GET http://host:port/api?mode=version&output=json&apikey=<key>`, `qbittorrent` → `POST /api/v2/auth/login` (form `username,password`) then `GET /api/v2/app/version` |
| `GET /credential` | admin | `?kind=` | 200 `{"items":[Credential]}` (no secret) |
| `GET /credential/{id}` | admin | — | 200 Credential |
| `POST /credential` | admin | `{kind, label, settings{}, secret{}, priority?, enabled?}` — `secret` is an object child of `secret_fields` (e.g. `{"pin":"1234"}`) | 201 Credential (secret encrypted, `secret_mask` = `••••`+last4 of first secret value); 409 on `(kind,label)` clash |
| `PUT/PATCH /credential/{id}` | admin | same; omit/empty `secret` keeps stored secret; `secret:null` clears it | 200 Credential |
| `DELETE /credential/{id}` | admin | — | 204 |
| `POST /credential/{id}/test` | admin | — | 200 `{"ok":bool,"status":"ok"\|"login_failed"\|"quota_exhausted"\|"unsupported"\|"error","message","quota":{"limit","used","day"}\|null,"elapsed_ms"}` — **always 200**; stores `status`, `status_message`, `last_test_at/ok`; unimplemented kinds return `{ok:false,status:"unsupported",message:"adapter available from phase 3b"}`; implemented in phase 2: `libgen` (HTTP probe), `hardcover_token` (`POST https://api.hardcover.app/v1/graphql` `{query:"{ me { id username } }"}` Bearer), `kavita_api` (`GET <kavita_url>/api/System/Info`), `owned` (always ok). Never retries silently. |
| `GET /sources` | any | — | 200 `{"items":[Source]}` — full registry for every kind in plan §3.1 (`libby_card, hoopla_card, ia_account, zlib_account, zlib_phone, libgen, hardcover_token, kavita_api, owned`), `implemented` = true only where a Go adapter exists now (`libgen`, `hardcover_token`, `kavita_api`, `owned`), `usable` = implemented && enabled credential exists (libgen/owned are always usable), `credential_id` = first enabled credential for that kind |

**Commands (jobs)**

| Method & path | Role | Request | Response |
|---|---|---|---|
| `POST /command` | any (admin for RefreshSeries/Backup/HealthCheck) | `{"name":"RefreshSeries"\|"SearchMissing"\|"SearchSeries"\|"RSSSync"\|"ImportScan"\|"Backup"\|"HealthCheck","seriesId":1,"bookId":null,"args":{…}}` | 202 job object (see Job shape, `trigger:"api"`); if a `queued`/`running` job with that name exists → 200 with that job and `"deduplicated":true`; unknown name → 422 with `details.allowed`; `SearchSeries` is accepted as an alias of `SearchMissing` and requires `seriesId`; `seriesId` referencing a missing series → 404; `args` whitelist per job: `SearchMissing/RSSSync`: `{"grab":bool,"limit":int,"query":string}`; `RefreshSeries`: `{"force":bool}`; `ImportScan`: `{"path":string}`; others: none (unknown keys → 422) |
| `GET /command` | any | `?name=&status=&page=` | 200 collection of job summaries (`log` omitted) newest first |
| `GET /command/{id}` | any | — | 200 job object incl. `log` |
| `DELETE /command/{id}` | admin | — | 200 job with `status:"cancelled"` if `queued` (removed from queue) or a cancel request if `running` (handler ctx cancelled; status `cancelled`), 409 if already terminal |

**Auth / users / apikeys**

| Method & path | Role | Request | Response |
|---|---|---|---|
| `POST /auth/login` | public | `{username,password}` | 200 `{"user":{…}}` + `Set-Cookie`; 401; 429 + `Retry-After` |
| `POST /auth/logout` | any | — | 204, cookie cleared, session revoked |
| `GET /auth/me` | any | — | 200 `{"auth_kind":"session"\|"apikey","user":{"id","username","email","role","auth_source"},"oidc":{"enabled":false,"issuer_url":""}}` (API keys: synthetic user `{username:"apikey:<name>", role}`) |
| `POST /auth/password` | any | `{current,new}` | 200 `{"updated":true}`; 401 wrong current; 422 short password; other sessions revoked |
| `GET /user` | admin | — | 200 `{"items":[{id,username,email,role,auth_source,disabled,last_login_at,created_at}]}` |
| `POST /user` | admin | `{username,password?,email?,role,disabled?}` | 201 (no hash in response) |
| `PATCH /user/{id}` / `DELETE /user/{id}` | admin | `{password?,email?,role?,disabled?}` | 200 / 204; cannot delete/demote the last enabled admin (409 `last_admin`) |
| `GET /apikey` | admin | — | 200 `{"items":[{id,name,prefix,role,enabled,last_used_at,expires_at,created_at}]}` |
| `POST /apikey` | admin | `{name, role?, expires_at?}` | 201 `{…,"key":"lr_…"}` — key shown once |
| `DELETE /apikey/{id}` | admin | — | 204 (revoked) |

### 2.6 Jobs table + worker + scheduler

- **Enqueue** (`jobs.Enqueue(ctx, Job{Name, SeriesID, BookID, Args, Trigger, Priority, MaxAttempts, ScheduledFor})`): insert with `status='queued'`; if a unique-active conflict occurs, return the existing active job with `deduplicated=true`. `max_attempts` defaults: RefreshSeries 2, SearchMissing/RSSSync/ImportScan 3, Backup 1, HealthCheck 1. Wake the worker via a buffered channel.
- **Worker** (one goroutine, global concurrency 1 — guarantees "one job at a time per type" and never two heavy jobs at once): loop { wait for signal or 2 s poll; claim with
  `UPDATE jobs SET status='running', started_at=now, attempts=attempts+1, updated_at=now WHERE id = (SELECT id FROM jobs WHERE status='queued' AND scheduled_for <= now ORDER BY priority DESC, scheduled_for ASC, id ASC LIMIT 1) RETURNING *`; run handler with a ctx cancelled on shutdown/cancel; on success → `status='succeeded', finished_at, duration_ms, result=<json>, message=<summary>`; on error → if `attempts < max_attempts`: `status='queued', scheduled_for = now + min(30s * 2^(attempts-1), 15m), message=<err>`; else `status='failed', finished_at, message=<err>`. }
- Handler signature `func(ctx context.Context, j *store.Job, d *Deps) (result any, err error)`; `Deps` holds `*store.DB`, `*config.Settings`, `*crypto.Box`, sources, logger. Every handler writes log lines through a `jobs.Logger` that appends to `jobs.log` (cap 64 KiB, keep the tail) and to slog. Panic in a handler is recovered → job fails with `panic: …` message.
- **Crash recovery**: on worker start, any `jobs` rows with `status='running'` → `status='queued', message='requeued after restart'` (their `attempts` was already incremented).
- **Cancel**: `DELETE /command/{id}` on a running job cancels the worker ctx (handler must return ctx.Err()); the row becomes `cancelled`.
- **Phase 2 handlers** (behaviour must match; heavier phases extend them):
  - `RefreshSeries`: scope = one series or all; recompute `book_count` (books rows), refresh metadata only when a metadata provider (Hardcover/OL token or config) is configured — otherwise set `last_refreshed_at=now`; result `{"series_refreshed":N,"books_added":N,"provider":"none|hardcover|openlibrary"}`.
  - `SearchMissing`: scope = all monitored series (or `seriesId`/`bookId`). Builds owned token sets from DB (queue titles + verified files titles), runs the ported watch scan against configured sources (`indexers` kind=libgen via `extra.base_url`; `SearchSeries` alias forces `seriesId`). Per new distinct volume (capped 3/series): insert/update `queue` row `status='pending'` with `pick`/`candidates`/`queries`, `history` row `event_type='search'` summarizing; when `args.grab` (default = `settings search.grab_after_search`) is true, run the existing fetch→verify→enrich→ingest runner for those rows (local/ssh backend as configured): success → `queue.status='completed', stage='verified', verified=1`, `history` `grabbed` + `imported`, `files` row; failure → `status='failed', reason`. Result `{"series_scanned":N,"candidates":N,"queued":N,"imported":N,"errors":N}`.
  - `RSSSync`: same core scan but new-volume-only (candidate whose title passes `match_tokens` and whose index would be `last_num+1` per the ported watch rule); `grab` defaults to false; on grab bumps `series.last_num`; result `{"series_scanned":N,"new_volumes":N,"queued":N}`.
  - `ImportScan`: reconciles queue rows with `stage IN ('downloaded','ingested','verified')` and `verified=0`, or `status='completed'` without a `files` row: checks the expected path exists (local `os.Stat`, or `ssh test -f` for ssh backend), upserts `files`, sets `verified=1`, appends `history` `imported` if absent. Result `{"scanned":N,"imported":N,"already_imported":N,"missing_file":N}`.
  - `Backup`: `VACUUM INTO '<home>/backups/librarry-YYYYMMDD-HHMMSS.db'` (fallback: sqlite online backup if VACUUM INTO unavailable), copy `secret.key` → `librarry-…-secret.key` (0600), fsync, prune to `settings backup.keep` newest pairs; result `{"path","size_bytes","kept":N}`.
  - `HealthCheck`: run §2.7 checks, store `settings["health.last"]` (JSON) and update `settings["health.last_at"]`; sends `on_health` notifications only on status change; result checks.
- **Scheduler** (goroutine, tick `settings scheduler.tick_seconds`, default 15 s; disabled via `--no-scheduler` or `scheduler.enabled=false`): for each scheduled job name, compute `last = MAX(finished_at)` from `jobs`; `due = last + interval` (interval from `settings scheduler.<Name>.interval_seconds`, default table below; if never ran → `due = startedAt + firstDelay`). If `now >= due` and no active job of that name → enqueue with `trigger='scheduler'`, `scheduled_for=now`. First-run delays (stagger): HealthCheck 5 s, RefreshSeries 60 s, ImportScan 120 s, Backup 15 min, RSSSync 1 h, SearchMissing 2 h (never all at once). Next-run computation is exposed in `GET /system/status`.

| Job | Default interval | Notes |
|---|---|---|
| `HealthCheck` | 3600 s (hourly) | cheap probes, result stored |
| `RefreshSeries` | 86400 s (daily) | 04:00-ish via stagger/interval |
| `ImportScan` | 120 s (2 min) | matches "every 2 min or event" (plan §3.4) |
| `Backup` | 86400 s (daily) | keeps `backup.keep` pairs |
| `RSSSync` | 1209600 s (14 days) | same cadence as the current Hermes watch |
| `SearchMissing` | 604800 s (weekly) | |

### 2.7 Health checks (`GET /api/v1/system/health`, authenticated form)

`{"status":"ok|warning|error","version":"0.2.0","checked_at":"…","checks":[{"name","status","message","elapsed_ms","required"}]}`
Names and rules: `db` (required; `SELECT 1` + `PRAGMA user_version` expected), `home_writable` (required;
create+remove a temp file in `<home>`), `library_writable` (required in local backend, else warning-only;
`library_dir` or `[ssh] library` reachable), `secret_key` (required; key file exists 0600 and decrypts a probe),
`libgen` (if a `libgen` indexer is enabled: HTTP HEAD/GET `extra.base_url` timeout 3 s, result cached
`settings health.probe_cache_seconds`), `ssh` (only `backend=ssh`: `ssh -o BatchMode=yes -o ConnectTimeout=5 host true`),
`kavita_api` (only if `kavita_api_key` or `kavita_url` set: `GET /api/System/Info` with `x-api-key`, 5 s),
`disk_space` (free bytes of the DB filesystem; < 1 GiB → warning). Overall: any required check failing → `error` (503 for the public endpoint), any non-required failing → `warning`, else `ok`. Public response never includes `checks` (only `status`,`version`), because it is unauthenticated. `librarry doctor` keeps its Python output contract and may call the same checks.

### 2.8 New CLI subcommands (phase 2; server-free except `serve`)

```
librarry serve        [--config] [--home] [--listen ADDR] [--no-scheduler] [--admin-password-file]
librarry db-import    (phase 1, §1.5)
librarry db-migrate   [--to N] | db-info [--json]
librarry user         add --username U [--admin] [--password-file F] | list | passwd --username U [--password-file F] | disable --username U | delete --username U
librarry apikey       create --name N [--role admin|user] [--expires 720h] | list | revoke --id N|--name N
librarry config       show [--json] | set key=value       # thin wrappers over the same config model
```
CLI and server share `internal/store`, `internal/auth`, `internal/jobs`; both respect `--config`/`--home`/env. `serve` failure messages: `librarry is already running (pid N)` exit 1; `port already in use` exit 1.

### 2.9 Day-1 demo script (works right after phase 2; plan §8)

```bash
#!/usr/bin/env bash
# librarry day-1 demo — run after: librarry db-import (once)
set -euo pipefail
LR=${LR:-http://127.0.0.1:8787}
CFG=${CFG:-/home/manicca/.config/librarry/librarry.toml}

# 0. one-time: bootstrap admin + a machine key (server may already be running)
librarry --config "$CFG" apikey create --name demo --role admin    # prints "key": "lr_..." once
KEY=${KEY:?export KEY=lr_... from the line above}
H=(-H "x-api-key: $KEY" -H "Content-Type: application/json")

# 1. public health (no auth)
curl -sS "$LR/api/v1/system/health" | jq .

# 2. status: version, db, counts, scheduler
curl -sS "${H[@]}" "$LR/api/v1/system/status" | jq '{version, database, counts, scheduler}'

# 3. monitored series (the 25 watched series from watchlist.json)
curl -sS "${H[@]}" "$LR/api/v1/series?monitored=true&page_size=100" | jq '.total, .items[0]'

# 4. one series detail + its books
SID=$(curl -sS "${H[@]}" "$LR/api/v1/series?q=Levon%20Cade" | jq -r '.items[0].id')
curl -sS "${H[@]}" "$LR/api/v1/series/$SID" | jq '{name,last_num,book_count,owned_count,missing_count}'

# 5. wanted/missing for one series (counts)
curl -sS "${H[@]}" "$LR/api/v1/wanted/missing?series=Levon%20Cade" | jq '{total, sample: .items[0]}'
curl -sS "${H[@]}" "$LR/api/v1/wanted/cutoff" | jq '.total'

# 6. book lookup (metadata only) and interactive search
curl -sS "${H[@]}" "$LR/api/v1/book/lookup?q=Levon%20Cade%20Run" | jq '.results[0]'
curl -sS "${H[@]}" "$LR/api/v1/search?q=Levon+Cade+Dixon&limit=5" | jq '.results[0]'

# 7. run the existing scan as a job: SearchMissing for series -> queue shows a candidate
JOB=$(curl -sS "${H[@]}" -X POST "$LR/api/v1/command" \
  -d "{\"name\":\"SearchMissing\",\"seriesId\":$SID,\"args\":{\"grab\":true,\"limit\":2}}" | jq -r '.id')
for i in $(seq 1 60); do
  ST=$(curl -sS "${H[@]}" "$LR/api/v1/command/$JOB" | jq -r '.status')
  [ "$ST" = succeeded ] || [ "$ST" = failed ] && break; sleep 2
done
curl -sS "${H[@]}" "$LR/api/v1/command/$JOB" | jq '{status,message,result}'

# 8. queue -> history imported (ImportScan reconciles files + history)
curl -sS "${H[@]}" "$LR/api/v1/queue?status=all" | jq '.items[0]'
curl -sS "${H[@]}" -X POST "$LR/api/v1/command" -d '{"name":"ImportScan"}' | jq -r '.id'
sleep 3
curl -sS "${H[@]}" "$LR/api/v1/history?event_type=imported&page_size=5" | jq '.total, .items[0]'

# 9. config surface, indexers, download clients, credentials, sources
curl -sS "${H[@]}" "$LR/api/v1/config" | jq '{general, api, auth: .auth.mode}'
curl -sS "${H[@]}" "$LR/api/v1/indexer" | jq '.items[] | {id,name,kind,enabled,last_test_ok}'
curl -sS "${H[@]}" -X POST "$LR/api/v1/indexer/test" \
  -d '{"name":"libgen","kind":"libgen","extra":{"base_url":"https://libgen.gl"}}' | jq .
curl -sS "${H[@]}" "$LR/api/v1/downloadclient" | jq '.items[] | {id,name,kind,enabled}'
curl -sS "${H[@]}" -X POST "$LR/api/v1/credential" \
  -d '{"kind":"hardcover_token","label":"Cameron Hardcover","secret":{"token":"'"${HARDCOVER_TOKEN:-}"'"}}' | jq .
curl -sS "${H[@]}" -X POST "$LR/api/v1/credential/1/test" | jq .
curl -sS "${H[@]}" "$LR/api/v1/sources" | jq '.items[] | {kind,implemented,usable}'

# 10. sessions (browser flow): login with the admin password, then cookie auth
curl -sS -c /tmp/lr.cookies -X POST "$LR/api/v1/auth/login" \
  -d '{"username":"admin","password":"'"$ADMIN_PASSWORD"'"}' | jq .
curl -sS -b /tmp/lr.cookies "$LR/api/v1/auth/me" | jq .
curl -sS -b /tmp/lr.cookies -X POST "$LR/api/v1/auth/logout" -o /dev/null -w '%{http_code}\n'

# 11. unauthenticated access is refused (expect 401), unknown path 404
curl -sS -o /dev/null -w '%{http_code}\n' "$LR/api/v1/system/status"
curl -sS -o /dev/null -w '%{http_code}\n' "$LR/api/v1/nope"
```
Every call above must return the stated status/fields on a freshly imported DB. `jq` is assumed.

### 2.10 Phase 2 acceptance tests

- `httptest` suite (`internal/api`): health public vs 401 for everything else; API key auth + role matrix (403 for a `user` key on `/indexer`); login → cookie → `/auth/me`; wrong password 401; rate limit 429 after 5; session expiry 401; logout revokes; `x-api-key` and Bearer both work; error envelope shape on 400/404/409/422; collection pagination shape.
- `internal/jobs`: enqueue dedupe (one active per name), claim order, retry/backoff to failed at `max_attempts`, crash recovery requeue, cancel; scheduler due-calculation with a fake clock; first-run stagger.
- Handlers against a temp DB + fixture sources (stubbed HTTP libgen): SearchMissing creates queue rows + history `search`; ImportScan sets files/verified/history `imported` for an existing local file; Backup produces a restorable DB copy + key file and prunes.
- `internal/auth`: scrypt round-trip and format; key hash lookup; session token hash; secret box encrypt/decrypt round-trip and AAD mismatch failure.
- `internal/crypto`: key file created 0600 once, not overwritten.
- `go test ./...`, `go vet ./...`, `go build -o librarry ./cmd/librarry`; the black-box acceptance suite stays on the Python contract (CLI subcommands unchanged; new subcommands only additive). Run `librarry db-import` against the real `~/.local/share/book-acquire` files (read-only) and assert `series >= 25 monitored` and `db-info` counts positive.
- Live smoke on the mini only: `librarry serve` + the §2.9 script with `LR=http://127.0.0.1:8787`; no ssh writes, no Kavita writes.

### 2.11 Explicitly out of scope for phases 1–2

Prowlarr/Torznab querying (phase 3), encrypted credential adapters for Libby/IA/Hoopla/zLib (3b), SABnzbd/qBittorrent grab+queue sync (4), new-release detection via Hardcover (5), the web UI (6), OIDC/Pocket ID login, Readarr-compat shim and `/torznab/api` provider (7), notifications delivery implementation (schema exists; send only if `notifications.enabled` rows exist — a no-op sender is acceptable in phase 2), Docker packaging (7). `sozluk`/other files outside `docs/` are not touched by this spec.

## 3. File checklist for the implementer

```
internal/store/{db.go,norm.go,migrations/0001_init.sql,migrations.go,seed.go,series.go,books.go,files.go,
                editions.go,queue.go,history.go,blocklist.go,indexers.go,download_clients.go,jobs.go,
                notifications.go,settings.go,credentials.go,loans.go,quota.go,users.go,sessions.go,
                apikeys.go,readonly.go,testdata/…}
internal/store/dbimport/{import.go,seriesmap.go,kavita.go,report.go}
internal/crypto/{box.go,key.go}
internal/auth/{scrypt.go,session.go,apikey.go,middleware.go,ratelimit.go,oidc_stub.go}
internal/jobs/{manager.go,worker.go,scheduler.go,logger.go,handlers.go}
internal/api/{server.go,router.go,json.go,errors.go,auth_handlers.go,system.go,series.go,book.go,
              queue.go,history.go,wanted.go,search.go,indexer.go,downloadclient.go,credential.go,
              sources.go,command.go,config.go}
internal/config/{config.go(+api/auth/scheduler/database structs),starter.go}
cmd/librarry/{main.go,serve.go,dbimport.go,user.go,apikey.go}
```
