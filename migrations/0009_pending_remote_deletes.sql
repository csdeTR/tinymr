CREATE TABLE pending_remote_deletes (
  id INTEGER PRIMARY KEY AUTOINCREMENT,
  track_id TEXT NOT NULL,
  title TEXT NOT NULL,
  storage_id TEXT NOT NULL,
  object_key TEXT NOT NULL,
  last_error TEXT NOT NULL,
  created_at INTEGER NOT NULL,
  updated_at INTEGER NOT NULL
);

CREATE INDEX idx_pending_remote_deletes_created ON pending_remote_deletes(created_at);
