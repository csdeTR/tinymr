CREATE TABLE import_jobs_new (
  id               TEXT PRIMARY KEY,
  source_path      TEXT NOT NULL,
  original_name    TEXT NOT NULL,
  status           TEXT NOT NULL,
  progress         REAL NOT NULL DEFAULT 0,
  size_bytes       INTEGER NOT NULL DEFAULT 0,
  track_id         TEXT,
  error            TEXT NOT NULL DEFAULT '',
  created_at       INTEGER NOT NULL,
  updated_at       INTEGER NOT NULL,
  dir_id           INTEGER REFERENCES dirs(id) ON DELETE SET NULL,
  metadata_json    TEXT NOT NULL DEFAULT '',
  cancel_requested INTEGER NOT NULL DEFAULT 0,
  bitrate          INTEGER NOT NULL DEFAULT 0
);

INSERT INTO import_jobs_new
  (id, source_path, original_name, status, progress, size_bytes, track_id, error, created_at, updated_at,
   dir_id, metadata_json, cancel_requested, bitrate)
SELECT
  id, source_path, original_name, status, progress, size_bytes, track_id, error, created_at, updated_at,
  dir_id, metadata_json, cancel_requested, bitrate
FROM import_jobs;

DROP TABLE import_jobs;
ALTER TABLE import_jobs_new RENAME TO import_jobs;
CREATE INDEX import_jobs_status ON import_jobs(status);
CREATE INDEX import_jobs_dir_idx ON import_jobs(dir_id);
CREATE INDEX import_jobs_order ON import_jobs(created_at, id);
