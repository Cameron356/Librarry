-- 0004_phase3b.sql — Phase 3b (library accounts, lending, loans/holds)
-- 1. jobs.name gains LoanSync, ReturnDueLoans, HoldSync: rebuild (CHECK cannot be altered).
CREATE TABLE jobs_new (
  id            INTEGER PRIMARY KEY,
  name          TEXT NOT NULL CHECK (name IN ('RefreshSeries','SearchMissing','SearchSeries','RSSSync','ImportScan','Backup','HealthCheck','QueueSync','NewReleases','LoanSync','ReturnDueLoans','HoldSync')),
  series_id     INTEGER REFERENCES series(id) ON DELETE CASCADE,
  book_id       INTEGER REFERENCES books(id) ON DELETE CASCADE,
  args          TEXT NOT NULL DEFAULT '{}',
  status        TEXT NOT NULL DEFAULT 'queued' CHECK (status IN ('queued','running','succeeded','failed','cancelled')),
  priority      INTEGER NOT NULL DEFAULT 0,
  attempts      INTEGER NOT NULL DEFAULT 0,
  max_attempts  INTEGER NOT NULL DEFAULT 3,
  scheduled_for TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%fZ','now')),
  started_at    TEXT,
  finished_at   TEXT,
  duration_ms   INTEGER,
  trigger_src   TEXT NOT NULL DEFAULT 'manual' CHECK (trigger_src IN ('manual','api','scheduler','retry','cli')),
  message       TEXT NOT NULL DEFAULT '',
  result        TEXT NOT NULL DEFAULT '{}',
  log           TEXT NOT NULL DEFAULT '',
  created_at    TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%fZ','now')),
  updated_at    TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%fZ','now'))
);
INSERT INTO jobs_new SELECT id,name,series_id,book_id,args,status,priority,attempts,max_attempts,
  scheduled_for,started_at,finished_at,duration_ms,trigger_src,message,result,log,created_at,updated_at FROM jobs;
DROP TABLE jobs;
ALTER TABLE jobs_new RENAME TO jobs;
CREATE UNIQUE INDEX uq_jobs_active ON jobs(name) WHERE status IN ('queued','running');
CREATE INDEX idx_jobs_status ON jobs(status, scheduled_for);
CREATE INDEX idx_jobs_name   ON jobs(name, started_at);

-- 2. history.event_type gains lending events: rebuild.
CREATE TABLE history_new (
  id                 INTEGER PRIMARY KEY,
  book_id            INTEGER REFERENCES books(id) ON DELETE SET NULL,
  series_id          INTEGER REFERENCES series(id) ON DELETE SET NULL,
  series             TEXT NOT NULL DEFAULT '',
  title              TEXT NOT NULL DEFAULT '',
  num                TEXT NOT NULL DEFAULT '',
  event_type         TEXT NOT NULL CHECK (event_type IN ('grabbed','download_failed','imported','import_failed','verify_failed','deleted','renamed','blocked','search',
    'borrowed','borrow_failed','loan_downloaded','loan_imported','loan_returned','loan_expired','loan_renewed','loan_failed',
    'hold_placed','hold_ready','hold_cancelled','purchase_hint')),
  source             TEXT NOT NULL DEFAULT '',
  indexer_id         INTEGER,
  download_client_id INTEGER,
  download_id        TEXT NOT NULL DEFAULT '',
  data               TEXT NOT NULL DEFAULT '{}',
  occurred_at        TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%fZ','now')),
  created_at         TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%fZ','now'))
);
INSERT INTO history_new SELECT id,book_id,series_id,series,title,num,event_type,source,indexer_id,
  download_client_id,download_id,data,occurred_at,created_at FROM history;
DROP TABLE history;
ALTER TABLE history_new RENAME TO history;
CREATE INDEX idx_history_book ON history(book_id, occurred_at);
CREATE INDEX idx_history_type ON history(event_type, occurred_at);
CREATE INDEX idx_history_release ON history(indexer_id, download_id, occurred_at);

-- 3. loans: lifecycle columns + indexes.
ALTER TABLE loans ADD COLUMN author TEXT NOT NULL DEFAULT '';
ALTER TABLE loans ADD COLUMN series TEXT NOT NULL DEFAULT '';
ALTER TABLE loans ADD COLUMN library_key TEXT NOT NULL DEFAULT '';
ALTER TABLE loans ADD COLUMN card_id TEXT NOT NULL DEFAULT '';
ALTER TABLE loans ADD COLUMN title_id TEXT NOT NULL DEFAULT '';
ALTER TABLE loans ADD COLUMN format_requested TEXT NOT NULL DEFAULT '';
ALTER TABLE loans ADD COLUMN auto_return INTEGER NOT NULL DEFAULT 1;
ALTER TABLE loans ADD COLUMN renewed_count INTEGER NOT NULL DEFAULT 0;
ALTER TABLE loans ADD COLUMN imported_at TEXT;
ALTER TABLE loans ADD COLUMN last_error TEXT NOT NULL DEFAULT '';
ALTER TABLE loans ADD COLUMN attempts INTEGER NOT NULL DEFAULT 0;
ALTER TABLE loans ADD COLUMN hold_id TEXT NOT NULL DEFAULT '';
CREATE UNIQUE INDEX uq_loans_active ON loans(credential_id, source, title_id) WHERE state='active' AND title_id<>'';
CREATE INDEX idx_loans_book ON loans(book_id, state);

-- 4. holds.
CREATE TABLE holds (
  id             INTEGER PRIMARY KEY,
  credential_id  INTEGER REFERENCES credentials(id) ON DELETE CASCADE,
  book_id        INTEGER REFERENCES books(id) ON DELETE SET NULL,
  source         TEXT NOT NULL DEFAULT '',
  library_key    TEXT NOT NULL DEFAULT '',
  card_id        TEXT NOT NULL DEFAULT '',
  title_id       TEXT NOT NULL DEFAULT '',
  hold_id        TEXT NOT NULL DEFAULT '',
  title          TEXT NOT NULL DEFAULT '',
  author         TEXT NOT NULL DEFAULT '',
  format         TEXT NOT NULL DEFAULT '',
  state          TEXT NOT NULL DEFAULT 'waiting' CHECK (state IN ('waiting','ready','borrowed','cancelled','expired')),
  position       INTEGER,
  wait_days      INTEGER,
  placed_at      TEXT NOT NULL,
  ready_at       TEXT,
  borrowed_at    TEXT,
  cancelled_at   TEXT,
  last_synced_at TEXT,
  data           TEXT NOT NULL DEFAULT '{}',
  created_at     TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%fZ','now')),
  updated_at     TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%fZ','now'))
);
CREATE INDEX idx_holds_state ON holds(state, credential_id);
CREATE UNIQUE INDEX uq_holds_open ON holds(credential_id, source, title_id) WHERE state IN ('waiting','ready');

-- 5. lending_sessions (chip identity JWT + linked card).
CREATE TABLE lending_sessions (
  credential_id INTEGER PRIMARY KEY REFERENCES credentials(id) ON DELETE CASCADE,
  source        TEXT NOT NULL DEFAULT '',
  identity_enc  BLOB,
  chip          TEXT NOT NULL DEFAULT '',
  card_id       TEXT NOT NULL DEFAULT '',
  website_id    INTEGER,
  ils           TEXT NOT NULL DEFAULT '',
  extra         TEXT NOT NULL DEFAULT '{}',
  expires_at    TEXT,
  created_at    TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%fZ','now')),
  updated_at    TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%fZ','now'))
);
