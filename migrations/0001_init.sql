CREATE TABLE dirs (
  id        INTEGER PRIMARY KEY AUTOINCREMENT,
  parent_id INTEGER REFERENCES dirs(id) ON DELETE RESTRICT,
  name      TEXT NOT NULL,
  CHECK (length(trim(name)) > 0)
);

CREATE UNIQUE INDEX dirs_unique_sibling ON dirs(COALESCE(parent_id, 0), name);

CREATE TABLE tracks (
  id             TEXT PRIMARY KEY,
  dir_id         INTEGER NOT NULL REFERENCES dirs(id) ON DELETE RESTRICT,
  title          TEXT NOT NULL,
  artist         TEXT NOT NULL DEFAULT '',
  album          TEXT NOT NULL DEFAULT '',
  duration_ms    INTEGER NOT NULL,
  bitrate        INTEGER NOT NULL,
  sample_rate    INTEGER NOT NULL,
  channels       INTEGER NOT NULL,
  source_sha256  TEXT,
  original_path  TEXT NOT NULL DEFAULT '',
  original_kept  INTEGER NOT NULL DEFAULT 0,
  remote_synced  INTEGER NOT NULL DEFAULT 0,
  segments_json  TEXT NOT NULL,
  segment_count  INTEGER NOT NULL,
  library_path   TEXT NOT NULL,
  created_at     INTEGER NOT NULL,
  updated_at     INTEGER NOT NULL
);

CREATE INDEX tracks_dir ON tracks(dir_id);
CREATE INDEX tracks_title ON tracks(title);

CREATE TABLE playlists (
  id         INTEGER PRIMARY KEY AUTOINCREMENT,
  name       TEXT NOT NULL,
  created_at INTEGER NOT NULL
);

CREATE TABLE playlist_items (
  id            INTEGER PRIMARY KEY AUTOINCREMENT,
  playlist_id   INTEGER NOT NULL REFERENCES playlists(id) ON DELETE CASCADE,
  track_id      TEXT NOT NULL REFERENCES tracks(id) ON DELETE RESTRICT,
  position      INTEGER NOT NULL,
  alias_title   TEXT NOT NULL DEFAULT '',
  alias_artist  TEXT NOT NULL DEFAULT '',
  alias_album   TEXT NOT NULL DEFAULT '',
  show_title    INTEGER NOT NULL DEFAULT 1,
  show_artist   INTEGER NOT NULL DEFAULT 1,
  show_album    INTEGER NOT NULL DEFAULT 0,
  UNIQUE (playlist_id, track_id)
);

CREATE INDEX playlist_items_order ON playlist_items(playlist_id, position);

CREATE TABLE queue_items (
  position  INTEGER PRIMARY KEY,
  track_id  TEXT NOT NULL REFERENCES tracks(id) ON DELETE RESTRICT,
  title     TEXT NOT NULL DEFAULT '',
  artist    TEXT NOT NULL DEFAULT '',
  album     TEXT NOT NULL DEFAULT ''
);

CREATE TABLE playhead (
  id            INTEGER PRIMARY KEY CHECK (id = 1),
  track_id      TEXT REFERENCES tracks(id) ON DELETE RESTRICT,
  playing       INTEGER NOT NULL DEFAULT 0,
  position_ms       INTEGER NOT NULL DEFAULT 0,
  media_seq         INTEGER NOT NULL DEFAULT 0,
  shuffle_count     INTEGER NOT NULL DEFAULT 0,
  cache_elapsed_ms  INTEGER NOT NULL DEFAULT 0,
  title         TEXT NOT NULL DEFAULT '',
  artist        TEXT NOT NULL DEFAULT '',
  album         TEXT NOT NULL DEFAULT '',
  updated_at    INTEGER NOT NULL
);

INSERT INTO playhead (id, updated_at) VALUES (1, CAST(strftime('%s', 'now') AS INTEGER) * 1000);

CREATE TABLE history (
  id          INTEGER PRIMARY KEY AUTOINCREMENT,
  track_id    TEXT NOT NULL,
  title       TEXT NOT NULL DEFAULT '',
  artist      TEXT NOT NULL DEFAULT '',
  started_at  INTEGER NOT NULL,
  duration_ms INTEGER NOT NULL
);

CREATE INDEX history_started ON history(started_at DESC);

CREATE TABLE settings (
  key   TEXT PRIMARY KEY,
  value TEXT NOT NULL
);

CREATE TABLE sessions (
  id         TEXT PRIMARY KEY,
  username   TEXT NOT NULL,
  created_at INTEGER NOT NULL,
  last_seen  INTEGER NOT NULL,
  expires_at INTEGER NOT NULL,
  ip         TEXT NOT NULL DEFAULT '',
  user_agent TEXT NOT NULL DEFAULT ''
);

CREATE INDEX sessions_expiry ON sessions(expires_at);

CREATE TABLE import_jobs (
  id            TEXT PRIMARY KEY,
  source_path   TEXT NOT NULL,
  original_name TEXT NOT NULL,
  status        TEXT NOT NULL,
  progress      REAL NOT NULL DEFAULT 0,
  size_bytes    INTEGER NOT NULL DEFAULT 0,
  track_id      TEXT,
  error         TEXT NOT NULL DEFAULT '',
  created_at    INTEGER NOT NULL,
  updated_at    INTEGER NOT NULL
);

CREATE INDEX import_jobs_status ON import_jobs(status);
