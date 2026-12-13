ALTER TABLE original_transfers RENAME TO original_transfers_old;

CREATE TABLE original_transfers (
  id                INTEGER PRIMARY KEY AUTOINCREMENT,
  track_id          TEXT NOT NULL UNIQUE,
  kind              TEXT NOT NULL CHECK (kind IN ('upload', 'migrate', 'move')),
  source_storage    TEXT NOT NULL DEFAULT '',
  source_key        TEXT NOT NULL DEFAULT '',
  source_path       TEXT NOT NULL DEFAULT '',
  source_sha256     TEXT NOT NULL DEFAULT '',
  target_storage    TEXT NOT NULL,
  target_key        TEXT NOT NULL,
  state             TEXT NOT NULL DEFAULT 'pending' CHECK (state IN ('pending', 'running', 'failed', 'done')),
  attempts          INTEGER NOT NULL DEFAULT 0,
  next_attempt_at   INTEGER NOT NULL DEFAULT 0,
  size_bytes        INTEGER NOT NULL DEFAULT 0,
  transferred_bytes INTEGER NOT NULL DEFAULT 0,
  last_error        TEXT NOT NULL DEFAULT '',
  cleanup_storage   TEXT NOT NULL DEFAULT '',
  cleanup_key       TEXT NOT NULL DEFAULT '',
  cancel_requested  INTEGER NOT NULL DEFAULT 0,
  started_at        INTEGER NOT NULL DEFAULT 0,
  created_at        INTEGER NOT NULL,
  updated_at        INTEGER NOT NULL
);

INSERT INTO original_transfers
  (id, track_id, kind, source_storage, source_key, source_path, source_sha256, target_storage, target_key,
   state, attempts, next_attempt_at, size_bytes, transferred_bytes, last_error, cleanup_storage, cleanup_key,
   cancel_requested, started_at, created_at, updated_at)
SELECT id, track_id, kind, source_storage, source_key, source_path, source_sha256, target_storage, target_key,
   state, attempts, next_attempt_at, size_bytes, transferred_bytes, last_error, cleanup_storage, cleanup_key,
   cancel_requested, started_at, created_at, updated_at
FROM original_transfers_old;

DROP TABLE original_transfers_old;

CREATE INDEX idx_original_transfers_claim ON original_transfers(state, next_attempt_at, created_at);
CREATE INDEX idx_original_transfers_target ON original_transfers(target_storage);
CREATE INDEX idx_original_transfers_source ON original_transfers(source_storage);
