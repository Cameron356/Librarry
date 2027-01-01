-- 0005_requests.sql — Request portal (Jellyseerr-style ebook requests)
CREATE TABLE requests (
  id          INTEGER PRIMARY KEY,
  user_id     INTEGER NOT NULL REFERENCES users(id) ON DELETE CASCADE,
  title       TEXT NOT NULL,
  author      TEXT NOT NULL DEFAULT '',
  isbn        TEXT NOT NULL DEFAULT '',
  year        INTEGER,
  note        TEXT NOT NULL DEFAULT '',
  status      TEXT NOT NULL DEFAULT 'pending'
                CHECK (status IN ('pending','approved','searching','available','failed','denied')),
  book_id     INTEGER REFERENCES books(id) ON DELETE SET NULL,
  series_id   INTEGER REFERENCES series(id) ON DELETE SET NULL,
  decided_by  INTEGER REFERENCES users(id) ON DELETE SET NULL,
  decided_at  TEXT,
  created_at  TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%fZ','now')),
  updated_at  TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%fZ','now'))
);
CREATE INDEX idx_requests_user   ON requests(user_id);
CREATE INDEX idx_requests_status ON requests(status);
