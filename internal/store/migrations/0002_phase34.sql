-- 0002_phase34.sql — Phase 3–4 (see docs/PHASE3-4-SPEC.md §1.1)
CREATE TABLE jobs_new (
  id            INTEGER PRIMARY KEY,
  name          TEXT NOT NULL CHECK (name IN ('RefreshSeries','SearchMissing','SearchSeries','RSSSync','ImportScan','Backup','HealthCheck','QueueSync')),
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
CREATE INDEX idx_history_release ON history(indexer_id, download_id, occurred_at);
CREATE INDEX idx_queue_client    ON queue(download_client_id, status);
CREATE INDEX idx_blocklist_book  ON blocklist(book_id, title_norm);
