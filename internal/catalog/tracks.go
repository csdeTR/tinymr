package catalog

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"time"
)

type Segment struct {
	Name       string `json:"name"`
	DurationMS int64  `json:"durationMs"`
}

type Track struct {
	ID                string    `json:"id"`
	DirID             int64     `json:"dirId"`
	Title             string    `json:"title"`
	Artist            string    `json:"artist"`
	Album             string    `json:"album"`
	DurationMS        int64     `json:"durationMs"`
	Bitrate           int       `json:"bitrate"`
	SampleRate        int       `json:"sampleRate"`
	Channels          int       `json:"channels"`
	SourceSHA256      string    `json:"sourceSha256,omitempty"`
	OriginalPath      string    `json:"originalPath,omitempty"`
	OriginalKept      bool      `json:"originalKept"`
	RemoteSynced      bool      `json:"remoteSynced"`
	SizeBytes         int64     `json:"sizeBytes"`
	OriginalSizeBytes int64     `json:"originalSizeBytes"`
	OriginalStorage   string    `json:"originalStorage"`
	OriginalKey       string    `json:"originalKey,omitempty"`
	OriginalName      string    `json:"originalName,omitempty"`
	RemoteState       string    `json:"remoteState,omitempty"`
	RemoteError       string    `json:"remoteError,omitempty"`
	Segments          []Segment `json:"segments,omitempty"`
	SegmentCount      int       `json:"segmentCount"`
	LibraryPath       string    `json:"libraryPath"`
	CreatedAt         int64     `json:"createdAt"`
	UpdatedAt         int64     `json:"updatedAt"`
	AudioVersion      int64     `json:"audioVersion"`
}

type TrackRefs struct {
	Playing   bool     `json:"playing"`
	Queue     []int64  `json:"queue"`
	Playlists []string `json:"playlists"`
}

func NewID() string {
	buf := make([]byte, 16)
	if _, err := rand.Read(buf); err != nil {
		return strings.Repeat("0", 32)
	}
	buf[6] = (buf[6] & 0x0f) | 0x40
	buf[8] = (buf[8] & 0x3f) | 0x80
	return hex.EncodeToString(buf[0:4]) + "-" + hex.EncodeToString(buf[4:6]) + "-" +
		hex.EncodeToString(buf[6:8]) + "-" + hex.EncodeToString(buf[8:10]) + "-" +
		hex.EncodeToString(buf[10:16])
}

const trackColumns = `id, dir_id, title, artist, album, duration_ms, bitrate, sample_rate, channels,
	source_sha256, original_path, original_kept, remote_synced, size_bytes, original_size_bytes,
	original_storage, original_key, original_name, remote_state, remote_error,
	segments_json, segment_count, library_path, created_at, updated_at, audio_version`

type rowScanner interface {
	Scan(dest ...any) error
}

func scanTrack(row rowScanner) (Track, error) {
	var track Track
	var sourceSHA sql.NullString
	var originalKept, remoteSynced int
	var segmentsJSON string
	if err := row.Scan(&track.ID, &track.DirID, &track.Title, &track.Artist, &track.Album,
		&track.DurationMS, &track.Bitrate, &track.SampleRate, &track.Channels,
		&sourceSHA, &track.OriginalPath, &originalKept, &remoteSynced,
		&track.SizeBytes, &track.OriginalSizeBytes, &track.OriginalStorage, &track.OriginalKey, &track.OriginalName,
		&track.RemoteState, &track.RemoteError,
		&segmentsJSON, &track.SegmentCount,
		&track.LibraryPath, &track.CreatedAt, &track.UpdatedAt, &track.AudioVersion); err != nil {
		return Track{}, err
	}
	track.SourceSHA256 = sourceSHA.String
	track.OriginalKept = originalKept != 0
	track.RemoteSynced = remoteSynced != 0
	if err := json.Unmarshal([]byte(segmentsJSON), &track.Segments); err != nil {
		return Track{}, fmt.Errorf("parse segments for %s: %w", track.ID, err)
	}
	return track, nil
}

func (c *Catalog) Track(ctx context.Context, id string) (Track, error) {
	row := c.store.DB.QueryRowContext(ctx, `SELECT `+trackColumns+` FROM tracks WHERE id = ?`, id)
	track, err := scanTrack(row)
	if errors.Is(err, sql.ErrNoRows) {
		return Track{}, ErrNotFound
	}
	return track, err
}

func (c *Catalog) Tracks(ctx context.Context, dirID *int64, query string, limit, offset int) ([]Track, int, error) {
	if limit <= 0 || limit > 500 {
		limit = 200
	}
	if offset < 0 {
		offset = 0
	}
	where := []string{"1 = 1"}
	args := []any{}
	if dirID != nil {
		where = append(where, "dir_id = ?")
		args = append(args, *dirID)
	}
	if query = strings.TrimSpace(query); query != "" {
		where = append(where, `(title LIKE ? OR artist LIKE ? OR album LIKE ?)`)
		like := "%" + query + "%"
		args = append(args, like, like, like)
	}
	whereSQL := strings.Join(where, " AND ")

	var total int
	if err := c.store.DB.QueryRowContext(ctx, `SELECT COUNT(*) FROM tracks WHERE `+whereSQL, args...).Scan(&total); err != nil {
		return nil, 0, err
	}
	rows, err := c.store.DB.QueryContext(ctx, `SELECT `+trackColumns+` FROM tracks WHERE `+whereSQL+`
		ORDER BY created_at DESC, title COLLATE NOCASE LIMIT ? OFFSET ?`, append(args, limit, offset)...)
	if err != nil {
		return nil, 0, err
	}
	defer rows.Close()

	var tracks []Track
	for rows.Next() {
		track, err := scanTrack(rows)
		if err != nil {
			return nil, 0, err
		}
		tracks = append(tracks, track)
	}
	if err := rows.Err(); err != nil {
		return nil, 0, err
	}
	return tracks, total, nil
}

func (c *Catalog) AllTracks(ctx context.Context) ([]Track, error) {
	rows, err := c.store.DB.QueryContext(ctx, `SELECT `+trackColumns+` FROM tracks ORDER BY created_at`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var tracks []Track
	for rows.Next() {
		track, err := scanTrack(rows)
		if err != nil {
			return nil, err
		}
		tracks = append(tracks, track)
	}
	return tracks, rows.Err()
}

func (c *Catalog) AllTracksLite(ctx context.Context) ([]Track, error) {
	rows, err := c.store.DB.QueryContext(ctx, `SELECT id, dir_id, title, artist, album, duration_ms, bitrate,
		sample_rate, channels, source_sha256, original_path, original_kept, remote_synced, size_bytes,
		original_size_bytes, original_storage, original_key, original_name, remote_state, remote_error,
		'[]' AS segments_json, segment_count, library_path, created_at, updated_at, audio_version
		FROM tracks ORDER BY created_at`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var tracks []Track
	for rows.Next() {
		track, err := scanTrack(rows)
		if err != nil {
			return nil, err
		}
		tracks = append(tracks, track)
	}
	return tracks, rows.Err()
}

func (c *Catalog) CreateTrack(ctx context.Context, track Track) error {
	segmentsJSON, err := json.Marshal(track.Segments)
	if err != nil {
		return err
	}
	_, err = c.store.DB.ExecContext(ctx, `INSERT INTO tracks
		(id, dir_id, title, artist, album, duration_ms, bitrate, sample_rate, channels,
		 source_sha256, original_path, original_kept, remote_synced, size_bytes, original_size_bytes,
		 original_storage, original_key, original_name, remote_state, remote_error,
		 segments_json, segment_count, library_path, created_at, updated_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		track.ID, track.DirID, track.Title, track.Artist, track.Album, track.DurationMS,
		track.Bitrate, track.SampleRate, track.Channels, nullable(track.SourceSHA256),
		track.OriginalPath, boolInt(track.OriginalKept), boolInt(track.RemoteSynced),
		track.SizeBytes, track.OriginalSizeBytes, defaultStorage(track.OriginalStorage),
		track.OriginalKey, track.OriginalName, track.RemoteState, track.RemoteError, string(segmentsJSON),
		len(track.Segments), track.LibraryPath, track.CreatedAt, track.UpdatedAt)
	if err != nil {
		return fmt.Errorf("create track: %w", err)
	}
	return nil
}

func (c *Catalog) UpdateTrackMeta(ctx context.Context, id, title, artist, album string) error {
	title = strings.TrimSpace(title)
	if title == "" {
		return errors.New("title is required")
	}
	res, err := c.store.DB.ExecContext(ctx, `UPDATE tracks SET title = ?, artist = ?, album = ?, updated_at = ? WHERE id = ?`,
		title, artist, album, nowMillis(), id)
	if err != nil {
		return err
	}
	if affected, _ := res.RowsAffected(); affected == 0 {
		return ErrNotFound
	}
	return nil
}

func (c *Catalog) ReplaceTrackAudio(ctx context.Context, track Track) error {
	return c.replaceTrackAudio(ctx, nil, track)
}

func (c *Catalog) ReplaceTrackAudioWithDeletes(ctx context.Context, track Track, deletes []string) error {
	return c.store.WithTx(ctx, func(tx *sql.Tx) error {
		if err := c.replaceTrackAudio(ctx, tx, track); err != nil {
			return err
		}
		for _, path := range deletes {
			if _, err := tx.ExecContext(ctx, `INSERT OR IGNORE INTO pending_file_deletes (path, created_at) VALUES (?, ?)`,
				path, time.Now().UnixMilli()); err != nil {
				return err
			}
		}
		return nil
	})
}

func (c *Catalog) replaceTrackAudio(ctx context.Context, tx *sql.Tx, track Track) error {
	segmentsJSON, err := json.Marshal(track.Segments)
	if err != nil {
		return err
	}
	exec := func(query string, args ...any) (sql.Result, error) {
		if tx != nil {
			return tx.ExecContext(ctx, query, args...)
		}
		return c.store.DB.ExecContext(ctx, query, args...)
	}
	res, err := exec(`UPDATE tracks SET
		duration_ms = ?, bitrate = ?, sample_rate = ?, channels = ?,
		source_sha256 = ?, original_path = ?, original_kept = ?, remote_synced = 0,
		size_bytes = ?, original_size_bytes = ?, original_storage = ?, original_key = ?, original_name = ?,
		segments_json = ?, segment_count = ?, library_path = ?, updated_at = ?, audio_version = audio_version + 1
		WHERE id = ?`,
		track.DurationMS, track.Bitrate, track.SampleRate, track.Channels,
		nullable(track.SourceSHA256), track.OriginalPath, boolInt(track.OriginalKept),
		track.SizeBytes, track.OriginalSizeBytes, defaultStorage(track.OriginalStorage),
		track.OriginalKey, track.OriginalName,
		string(segmentsJSON), len(track.Segments), track.LibraryPath, nowMillis(), track.ID)
	if err != nil {
		return err
	}
	if affected, _ := res.RowsAffected(); affected == 0 {
		return ErrNotFound
	}
	return nil
}

func (c *Catalog) UpdateOriginal(ctx context.Context, track Track) error {
	res, err := c.store.DB.ExecContext(ctx, `UPDATE tracks SET
		source_sha256 = ?, original_path = ?, original_kept = ?, remote_synced = ?,
		original_size_bytes = ?, original_storage = ?, original_key = ?, original_name = ?,
		remote_state = ?, remote_error = ?, updated_at = ?
		WHERE id = ?`,
		nullable(track.SourceSHA256), track.OriginalPath, boolInt(track.OriginalKept), boolInt(track.RemoteSynced),
		track.OriginalSizeBytes, defaultStorage(track.OriginalStorage), track.OriginalKey, track.OriginalName,
		track.RemoteState, track.RemoteError, nowMillis(), track.ID)
	if err != nil {
		return err
	}
	if affected, _ := res.RowsAffected(); affected == 0 {
		return ErrNotFound
	}
	return nil
}

func OriginalDir(dataDir, trackID, originalPath string) string {
	if originalPath == "" {
		return ""
	}
	expected := filepath.Clean(filepath.Join(dataDir, "originals", trackID))
	if filepath.Clean(filepath.Dir(originalPath)) != expected {
		return ""
	}
	return expected
}

func (c *Catalog) SetRemoteSynced(ctx context.Context, id string, synced bool) error {
	_, err := c.store.DB.ExecContext(ctx, `UPDATE tracks SET remote_synced = ?, updated_at = ? WHERE id = ?`,
		boolInt(synced), nowMillis(), id)
	return err
}

func (c *Catalog) SetRemoteState(ctx context.Context, id, state, message string) error {
	_, err := c.store.DB.ExecContext(ctx, `UPDATE tracks SET remote_state = ?, remote_error = ?, updated_at = ? WHERE id = ?`,
		state, message, nowMillis(), id)
	return err
}

func (c *Catalog) Refs(ctx context.Context, id string) (TrackRefs, error) {
	var refs TrackRefs
	var playing int
	err := c.store.DB.QueryRowContext(ctx, `SELECT playing FROM playhead WHERE id = 1 AND track_id = ?`, id).Scan(&playing)
	if err == nil {
		refs.Playing = true
	} else if !errors.Is(err, sql.ErrNoRows) {
		return TrackRefs{}, err
	}

	rows, err := c.store.DB.QueryContext(ctx, `SELECT position FROM queue_items WHERE track_id = ? ORDER BY position`, id)
	if err != nil {
		return TrackRefs{}, err
	}
	for rows.Next() {
		var position int64
		if err := rows.Scan(&position); err != nil {
			rows.Close()
			return TrackRefs{}, err
		}
		refs.Queue = append(refs.Queue, position)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return TrackRefs{}, err
	}

	rows, err = c.store.DB.QueryContext(ctx, `SELECT p.name FROM playlist_items i JOIN playlists p ON p.id = i.playlist_id
		WHERE i.track_id = ? GROUP BY p.id ORDER BY p.name COLLATE NOCASE`, id)
	if err != nil {
		return TrackRefs{}, err
	}
	defer rows.Close()
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			return TrackRefs{}, err
		}
		refs.Playlists = append(refs.Playlists, name)
	}
	if refs.Queue == nil {
		refs.Queue = []int64{}
	}
	if refs.Playlists == nil {
		refs.Playlists = []string{}
	}
	return refs, rows.Err()
}

func (c *Catalog) DeleteTrack(ctx context.Context, id string) error {
	refs, err := c.Refs(ctx, id)
	if err != nil {
		return err
	}
	if refs.Playing || len(refs.Queue) > 0 || len(refs.Playlists) > 0 {
		return ErrTrackInUse
	}
	tx, err := c.store.DB.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, `DELETE FROM history WHERE track_id = ?`, id); err != nil {
		return err
	}
	res, err := tx.ExecContext(ctx, `DELETE FROM tracks WHERE id = ?`, id)
	if err != nil {
		return err
	}
	if affected, _ := res.RowsAffected(); affected == 0 {
		return ErrNotFound
	}
	return tx.Commit()
}

func (c *Catalog) DirPath(ctx context.Context, id int64) (string, error) {
	dirs, err := c.ListDirs(ctx)
	if err != nil {
		return "", err
	}
	for _, dir := range dirs {
		if dir.ID == id {
			return dir.Path, nil
		}
	}
	return "", ErrNotFound
}

func defaultStorage(value string) string {
	if value == "" {
		return "local"
	}
	return value
}

func nullable(value string) any {
	if value == "" {
		return nil
	}
	return value
}

func boolInt(value bool) int {
	if value {
		return 1
	}
	return 0
}

func nowMillis() int64 {
	return time.Now().UnixMilli()
}
