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
