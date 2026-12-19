CREATE TABLE upload_sessions (
  id               TEXT PRIMARY KEY,
  fingerprint      TEXT NOT NULL,
  file_name        TEXT NOT NULL,
  size_bytes       INTEGER NOT NULL,
  chunk_size       INTEGER NOT NULL,
  total_chunks     INTEGER NOT NULL,
  received_bitmap  BLOB NOT NULL,
  received_chunks  INTEGER NOT NULL DEFAULT 0,
  received_bytes   INTEGER NOT NULL DEFAULT 0,
  expected_sha256  TEXT NOT NULL DEFAULT '',
  state            TEXT NOT NULL DEFAULT 'open' CHECK (state IN ('open', 'completing', 'done')),
  final_name       TEXT NOT NULL DEFAULT '',
  created_at       INTEGER NOT NULL,
  updated_at       INTEGER NOT NULL,
  expires_at       INTEGER NOT NULL
);

CREATE INDEX idx_upload_sessions_state_expiry ON upload_sessions(state, expires_at);
CREATE INDEX idx_upload_sessions_fingerprint ON upload_sessions(fingerprint);
