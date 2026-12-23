CREATE TABLE fs_jobs (
  id         INTEGER PRIMARY KEY AUTOINCREMENT,
  kind       TEXT NOT NULL,
  phase      TEXT NOT NULL,
  payload    TEXT NOT NULL,
  created_at INTEGER NOT NULL,
  updated_at INTEGER NOT NULL
);

CREATE INDEX idx_fs_jobs_kind_phase ON fs_jobs(kind, phase);

CREATE TABLE pending_file_deletes (
  id         INTEGER PRIMARY KEY AUTOINCREMENT,
  path       TEXT NOT NULL UNIQUE,
  created_at INTEGER NOT NULL
);

CREATE INDEX idx_pending_file_deletes_created ON pending_file_deletes(created_at);
CREATE INDEX idx_timeline_items_track ON timeline_items(track_id, seq_base);
CREATE INDEX idx_queue_items_track ON queue_items(track_id);
CREATE INDEX idx_playlist_items_track ON playlist_items(track_id);
CREATE INDEX idx_history_track ON history(track_id);
CREATE INDEX idx_import_jobs_track ON import_jobs(track_id);
CREATE INDEX idx_tracks_created ON tracks(created_at);
CREATE INDEX idx_pending_remote_deletes_storage ON pending_remote_deletes(storage_id);

DELETE FROM upload_sessions
WHERE state IN ('open', 'completing')
  AND id NOT IN (
    SELECT id FROM (
      SELECT id, ROW_NUMBER() OVER (PARTITION BY fingerprint ORDER BY updated_at DESC, id DESC) AS rn
      FROM upload_sessions
      WHERE state IN ('open', 'completing')
    )
    WHERE rn = 1
  );

CREATE UNIQUE INDEX idx_upload_sessions_active_fingerprint
  ON upload_sessions(fingerprint)
  WHERE state IN ('open', 'completing');
