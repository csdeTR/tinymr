CREATE TABLE IF NOT EXISTS storage_retirements (
  storage_id TEXT PRIMARY KEY,
  target_id  TEXT NOT NULL,
  created_at INTEGER NOT NULL
);
