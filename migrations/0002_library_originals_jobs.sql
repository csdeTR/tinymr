ALTER TABLE tracks ADD COLUMN size_bytes INTEGER NOT NULL DEFAULT 0;
ALTER TABLE tracks ADD COLUMN original_size_bytes INTEGER NOT NULL DEFAULT 0;
ALTER TABLE tracks ADD COLUMN original_storage TEXT NOT NULL DEFAULT 'local';
ALTER TABLE tracks ADD COLUMN original_key TEXT NOT NULL DEFAULT '';
ALTER TABLE tracks ADD COLUMN original_name TEXT NOT NULL DEFAULT '';
CREATE INDEX tracks_original_storage_idx ON tracks(original_storage);

ALTER TABLE import_jobs ADD COLUMN dir_id INTEGER REFERENCES dirs(id);
ALTER TABLE import_jobs ADD COLUMN metadata_json TEXT NOT NULL DEFAULT '';
ALTER TABLE import_jobs ADD COLUMN cancel_requested INTEGER NOT NULL DEFAULT 0;
CREATE INDEX import_jobs_dir_idx ON import_jobs(dir_id);

CREATE TABLE originals_staging (
  token         TEXT PRIMARY KEY,
  track_id      TEXT NOT NULL,
  path          TEXT NOT NULL,
  original_name TEXT NOT NULL,
  sha256        TEXT NOT NULL,
  size_bytes    INTEGER NOT NULL,
  metadata_json TEXT NOT NULL DEFAULT '',
  created_at    INTEGER NOT NULL
);
