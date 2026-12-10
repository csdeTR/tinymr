CREATE TABLE playlist_items_new (
  id            INTEGER PRIMARY KEY AUTOINCREMENT,
  playlist_id   INTEGER NOT NULL REFERENCES playlists(id) ON DELETE CASCADE,
  track_id      TEXT NOT NULL REFERENCES tracks(id) ON DELETE RESTRICT,
  position      INTEGER NOT NULL,
  alias_title   TEXT NOT NULL DEFAULT '',
  alias_artist  TEXT NOT NULL DEFAULT '',
  alias_album   TEXT NOT NULL DEFAULT '',
  show_title    INTEGER NOT NULL DEFAULT 1,
  show_artist   INTEGER NOT NULL DEFAULT 1,
  show_album    INTEGER NOT NULL DEFAULT 0
);

INSERT INTO playlist_items_new
  (id, playlist_id, track_id, position, alias_title, alias_artist, alias_album, show_title, show_artist, show_album)
SELECT
  id, playlist_id, track_id, position, alias_title, alias_artist, alias_album, show_title, show_artist, show_album
FROM playlist_items;

DROP TABLE playlist_items;
ALTER TABLE playlist_items_new RENAME TO playlist_items;
CREATE INDEX playlist_items_order ON playlist_items(playlist_id, position);
