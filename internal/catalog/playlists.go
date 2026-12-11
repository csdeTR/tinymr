package catalog

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
)

type Playlist struct {
	ID         int64  `json:"id"`
	Name       string `json:"name"`
	CreatedAt  int64  `json:"createdAt"`
	ItemCount  int    `json:"itemCount"`
	ShowArtist bool   `json:"showArtist"`
	ShowAlbum  bool   `json:"showAlbum"`
}

type PlaylistItem struct {
	ID          int64  `json:"id"`
	PlaylistID  int64  `json:"playlistId"`
	TrackID     string `json:"trackId"`
	Position    int    `json:"position"`
	AliasTitle  string `json:"aliasTitle"`
	AliasArtist string `json:"aliasArtist"`
	AliasAlbum  string `json:"aliasAlbum"`
	ShowTitle   bool   `json:"showTitle"`
	ShowArtist  bool   `json:"showArtist"`
	ShowAlbum   bool   `json:"showAlbum"`
	Title       string `json:"title"`
	Artist      string `json:"artist"`
	Album       string `json:"album"`
	DurationMS  int64  `json:"durationMs"`
	Bitrate     int    `json:"bitrate"`
}

func (c *Catalog) Playlists(ctx context.Context) ([]Playlist, error) {
	rows, err := c.store.DB.QueryContext(ctx, `SELECT p.id, p.name, p.created_at,
		p.show_artist, p.show_album,
		(SELECT COUNT(*) FROM playlist_items i WHERE i.playlist_id = p.id)
		FROM playlists p ORDER BY p.name COLLATE NOCASE`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var playlists []Playlist
	for rows.Next() {
		var playlist Playlist
		var showArtist, showAlbum int
		if err := rows.Scan(&playlist.ID, &playlist.Name, &playlist.CreatedAt, &showArtist, &showAlbum, &playlist.ItemCount); err != nil {
			return nil, err
		}
		playlist.ShowArtist = showArtist != 0
		playlist.ShowAlbum = showAlbum != 0
		playlists = append(playlists, playlist)
	}
	return playlists, rows.Err()
}

func (c *Catalog) Playlist(ctx context.Context, id int64) (Playlist, []PlaylistItem, error) {
	var playlist Playlist
	var showArtist, showAlbum int
	if err := c.store.DB.QueryRowContext(ctx, `SELECT id, name, created_at, show_artist, show_album FROM playlists WHERE id = ?`, id).
		Scan(&playlist.ID, &playlist.Name, &playlist.CreatedAt, &showArtist, &showAlbum); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return Playlist{}, nil, ErrNotFound
		}
		return Playlist{}, nil, err
	}
	playlist.ShowArtist = showArtist != 0
	playlist.ShowAlbum = showAlbum != 0
	items, err := c.PlaylistItems(ctx, id)
	if err != nil {
		return Playlist{}, nil, err
	}
	playlist.ItemCount = len(items)
	return playlist, items, nil
}

func (c *Catalog) CreatePlaylist(ctx context.Context, name string) (Playlist, error) {
	name = strings.TrimSpace(name)
	if name == "" || len(name) > 128 {
		return Playlist{}, errors.New("playlist name must be 1 to 128 characters")
	}
	res, err := c.store.DB.ExecContext(ctx, `INSERT INTO playlists (name, created_at) VALUES (?, ?)`, name, nowMillis())
	if err != nil {
		return Playlist{}, err
	}
	id, err := res.LastInsertId()
	if err != nil {
		return Playlist{}, err
	}
	return Playlist{ID: id, Name: name, CreatedAt: nowMillis()}, nil
}

func (c *Catalog) UpdatePlaylist(ctx context.Context, id int64, name *string, showArtist, showAlbum *bool) error {
	current, _, err := c.Playlist(ctx, id)
	if err != nil {
		return err
	}
	nextName := current.Name
	if name != nil {
		nextName = strings.TrimSpace(*name)
		if nextName == "" || len(nextName) > 128 {
			return errors.New("playlist name must be 1 to 128 characters")
		}
	}
	nextArtist := current.ShowArtist
	if showArtist != nil {
		nextArtist = *showArtist
	}
	nextAlbum := current.ShowAlbum
	if showAlbum != nil {
		nextAlbum = *showAlbum
	}
	res, err := c.store.DB.ExecContext(ctx, `UPDATE playlists SET name = ?, show_artist = ?, show_album = ? WHERE id = ?`,
		nextName, boolInt(nextArtist), boolInt(nextAlbum), id)
	if err != nil {
		return err
	}
	if affected, _ := res.RowsAffected(); affected == 0 {
		return ErrNotFound
	}
	return nil
}

func (c *Catalog) DeletePlaylist(ctx context.Context, id int64) error {
	res, err := c.store.DB.ExecContext(ctx, `DELETE FROM playlists WHERE id = ?`, id)
	if err != nil {
		return err
	}
	if affected, _ := res.RowsAffected(); affected == 0 {
		return ErrNotFound
	}
	return nil
}

func (c *Catalog) PlaylistItems(ctx context.Context, playlistID int64) ([]PlaylistItem, error) {
	rows, err := c.store.DB.QueryContext(ctx, `SELECT i.id, i.playlist_id, i.track_id, i.position,
		i.alias_title, i.alias_artist, i.alias_album, i.show_title, i.show_artist, i.show_album,
		t.title, t.artist, t.album, t.duration_ms, t.bitrate
		FROM playlist_items i JOIN tracks t ON t.id = i.track_id
		WHERE i.playlist_id = ? ORDER BY i.position`, playlistID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var items []PlaylistItem
	for rows.Next() {
		var item PlaylistItem
		var showTitle, showArtist, showAlbum int
		if err := rows.Scan(&item.ID, &item.PlaylistID, &item.TrackID, &item.Position,
			&item.AliasTitle, &item.AliasArtist, &item.AliasAlbum,
			&showTitle, &showArtist, &showAlbum,
			&item.Title, &item.Artist, &item.Album, &item.DurationMS, &item.Bitrate); err != nil {
			return nil, err
		}
		item.ShowTitle = showTitle != 0
		item.ShowArtist = showArtist != 0
		item.ShowAlbum = showAlbum != 0
		items = append(items, item)
	}
	return items, rows.Err()
}

func (c *Catalog) AddPlaylistItems(ctx context.Context, playlistID int64, trackIDs []string, skipDuplicates bool) (int, int, error) {
	tx, err := c.store.DB.BeginTx(ctx, nil)
	if err != nil {
		return 0, 0, err
	}
	defer tx.Rollback()

	var exists int
	if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM playlists WHERE id = ?`, playlistID).Scan(&exists); err != nil {
		return 0, 0, err
	}
	if exists == 0 {
		return 0, 0, ErrNotFound
	}
	var next int
	if err := tx.QueryRowContext(ctx, `SELECT COALESCE(MAX(position), -1) + 1 FROM playlist_items WHERE playlist_id = ?`, playlistID).Scan(&next); err != nil {
		return 0, 0, err
	}
	existing := make(map[string]bool)
	if skipDuplicates {
		rows, err := tx.QueryContext(ctx, `SELECT track_id FROM playlist_items WHERE playlist_id = ?`, playlistID)
		if err != nil {
			return 0, 0, err
		}
		for rows.Next() {
			var trackID string
			if err := rows.Scan(&trackID); err != nil {
				rows.Close()
				return 0, 0, err
			}
			existing[trackID] = true
		}
		if err := rows.Err(); err != nil {
			rows.Close()
			return 0, 0, err
		}
		rows.Close()
	}

	added, skipped := 0, 0
	for _, trackID := range trackIDs {
		var trackExists int
		if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM tracks WHERE id = ?`, trackID).Scan(&trackExists); err != nil {
			return 0, 0, err
		}
		if trackExists == 0 {
			return 0, 0, ErrNotFound
		}
		if skipDuplicates && existing[trackID] {
			skipped++
			continue
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO playlist_items (playlist_id, track_id, position) VALUES (?, ?, ?)`,
			playlistID, trackID, next); err != nil {
			return 0, 0, err
		}
		existing[trackID] = true
		added++
		next++
	}
	if err := tx.Commit(); err != nil {
		return 0, 0, err
	}
	return added, skipped, nil
}

func (c *Catalog) UpdatePlaylistItem(ctx context.Context, playlistID, itemID int64, aliasTitle, aliasArtist, aliasAlbum string, showTitle, showArtist, showAlbum bool) error {
	res, err := c.store.DB.ExecContext(ctx, `UPDATE playlist_items SET
		alias_title = ?, alias_artist = ?, alias_album = ?,
		show_title = ?, show_artist = ?, show_album = ?
		WHERE id = ? AND playlist_id = ?`,
		aliasTitle, aliasArtist, aliasAlbum, boolInt(showTitle), boolInt(showArtist), boolInt(showAlbum), itemID, playlistID)
	if err != nil {
		return err
	}
	if affected, _ := res.RowsAffected(); affected == 0 {
		return ErrNotFound
	}
	return nil
}

func (c *Catalog) RemovePlaylistItem(ctx context.Context, playlistID, itemID int64) error {
	tx, err := c.store.DB.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	res, err := tx.ExecContext(ctx, `DELETE FROM playlist_items WHERE id = ? AND playlist_id = ?`, itemID, playlistID)
	if err != nil {
		return err
	}
	if affected, _ := res.RowsAffected(); affected == 0 {
		return ErrNotFound
	}
	if err := renumberPlaylist(ctx, tx, playlistID); err != nil {
		return err
	}
	return tx.Commit()
}

func (c *Catalog) RemovePlaylistItems(ctx context.Context, playlistID int64, itemIDs []int64) (int, error) {
	tx, err := c.store.DB.BeginTx(ctx, nil)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()
	removed := 0
	for _, itemID := range uniqueIDs(itemIDs) {
		res, err := tx.ExecContext(ctx, `DELETE FROM playlist_items WHERE id = ? AND playlist_id = ?`, itemID, playlistID)
		if err != nil {
			return 0, err
		}
		if affected, _ := res.RowsAffected(); affected > 0 {
			removed++
		}
	}
	if err := renumberPlaylist(ctx, tx, playlistID); err != nil {
		return 0, err
	}
	if err := tx.Commit(); err != nil {
		return 0, err
	}
	return removed, nil
}

func (c *Catalog) CopyPlaylistItems(ctx context.Context, sourceID, targetID int64, itemIDs []int64, move, skipDuplicates bool) (int, int, int, error) {
	if sourceID == targetID {
		return 0, 0, 0, errors.New("target playlist must be different")
	}
	var exists int
	if err := c.store.DB.QueryRowContext(ctx, `SELECT COUNT(*) FROM playlists WHERE id IN (?, ?)`, sourceID, targetID).Scan(&exists); err != nil {
		return 0, 0, 0, err
	}
	if exists != 2 {
		return 0, 0, 0, ErrNotFound
	}
	items, err := c.PlaylistItems(ctx, sourceID)
	if err != nil {
		return 0, 0, 0, err
	}
	selected := make(map[int64]bool)
	for _, id := range itemIDs {
		selected[id] = true
	}
	tx, err := c.store.DB.BeginTx(ctx, nil)
	if err != nil {
		return 0, 0, 0, err
	}
	defer tx.Rollback()
	var next int
	if err := tx.QueryRowContext(ctx, `SELECT COALESCE(MAX(position), -1) + 1 FROM playlist_items WHERE playlist_id = ?`, targetID).Scan(&next); err != nil {
		return 0, 0, 0, err
	}
	existing := make(map[string]bool)
	if skipDuplicates {
		rows, err := tx.QueryContext(ctx, `SELECT track_id FROM playlist_items WHERE playlist_id = ?`, targetID)
		if err != nil {
			return 0, 0, 0, err
		}
		for rows.Next() {
			var trackID string
			if err := rows.Scan(&trackID); err != nil {
				rows.Close()
				return 0, 0, 0, err
			}
			existing[trackID] = true
		}
		if err := rows.Err(); err != nil {
			rows.Close()
			return 0, 0, 0, err
		}
		rows.Close()
	}

	added, skipped, removed := 0, 0, 0
	for _, item := range items {
		if !selected[item.ID] {
			continue
		}
		if skipDuplicates && existing[item.TrackID] {
			skipped++
		} else {
			if _, err := tx.ExecContext(ctx, `INSERT INTO playlist_items
				(playlist_id, track_id, position, alias_title, alias_artist, alias_album, show_title, show_artist, show_album)
				VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)`,
				targetID, item.TrackID, next, item.AliasTitle, item.AliasArtist, item.AliasAlbum,
				boolInt(item.ShowTitle), boolInt(item.ShowArtist), boolInt(item.ShowAlbum)); err != nil {
				return 0, 0, 0, err
			}
			existing[item.TrackID] = true
			next++
			added++
		}
		if move {
			if _, err := tx.ExecContext(ctx, `DELETE FROM playlist_items WHERE id = ? AND playlist_id = ?`, item.ID, sourceID); err != nil {
				return 0, 0, 0, err
			}
			removed++
		}
	}
	if move {
		if err := renumberPlaylist(ctx, tx, sourceID); err != nil {
			return 0, 0, 0, err
		}
	}
	if err := tx.Commit(); err != nil {
		return 0, 0, 0, err
	}
	return added, skipped, removed, nil
}

func uniqueIDs(ids []int64) []int64 {
	seen := make(map[int64]bool)
	out := make([]int64, 0, len(ids))
	for _, id := range ids {
		if seen[id] {
			continue
		}
		seen[id] = true
		out = append(out, id)
	}
	return out
}

func (c *Catalog) ReorderPlaylistItems(ctx context.Context, playlistID int64, itemIDs []int64) error {
	tx, err := c.store.DB.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()

	rows, err := tx.QueryContext(ctx, `SELECT id FROM playlist_items WHERE playlist_id = ? ORDER BY position`, playlistID)
	if err != nil {
		return err
	}
	existing := make(map[int64]bool)
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			rows.Close()
			return err
		}
		existing[id] = true
	}
	rows.Close()
	if len(itemIDs) != len(existing) {
		return errors.New("reorder list must contain every item")
	}
	for position, id := range itemIDs {
		if !existing[id] {
			return fmt.Errorf("item %d does not belong to playlist", id)
		}
		if _, err := tx.ExecContext(ctx, `UPDATE playlist_items SET position = ? WHERE id = ? AND playlist_id = ?`, position, id, playlistID); err != nil {
			return err
		}
	}
	return tx.Commit()
}

func renumberPlaylist(ctx context.Context, tx *sql.Tx, playlistID int64) error {
	rows, err := tx.QueryContext(ctx, `SELECT id FROM playlist_items WHERE playlist_id = ? ORDER BY position`, playlistID)
	if err != nil {
		return err
	}
	var ids []int64
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			rows.Close()
			return err
		}
		ids = append(ids, id)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}
	for position, id := range ids {
		if _, err := tx.ExecContext(ctx, `UPDATE playlist_items SET position = ? WHERE id = ?`, position, id); err != nil {
			return err
		}
	}
	return nil
}
