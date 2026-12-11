ALTER TABLE import_jobs ADD COLUMN bitrate INTEGER NOT NULL DEFAULT 0;
ALTER TABLE import_jobs ADD COLUMN remote_state TEXT NOT NULL DEFAULT '';
ALTER TABLE import_jobs ADD COLUMN remote_error TEXT NOT NULL DEFAULT '';
ALTER TABLE import_jobs ADD COLUMN remote_key TEXT NOT NULL DEFAULT '';
ALTER TABLE import_jobs ADD COLUMN remote_storage TEXT NOT NULL DEFAULT '';
ALTER TABLE tracks ADD COLUMN remote_state TEXT NOT NULL DEFAULT '';
ALTER TABLE tracks ADD COLUMN remote_error TEXT NOT NULL DEFAULT '';
CREATE INDEX import_jobs_order ON import_jobs(created_at, id);
CREATE INDEX tracks_remote_state ON tracks(remote_state);
