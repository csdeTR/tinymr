CREATE TABLE timeline_items (
  id             INTEGER PRIMARY KEY AUTOINCREMENT,
  track_id       TEXT NOT NULL,
  duration_ms    INTEGER NOT NULL,
  segment_count  INTEGER NOT NULL,
  seq_base       INTEGER NOT NULL,
  deleted        INTEGER NOT NULL DEFAULT 0,
  created_at     INTEGER NOT NULL
);

CREATE INDEX timeline_items_seq ON timeline_items(seq_base);
