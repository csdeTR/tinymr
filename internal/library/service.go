package library

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/csdeTR/tinymr/internal/catalog"
	"github.com/csdeTR/tinymr/internal/remote"
	"github.com/csdeTR/tinymr/internal/settings"
	"github.com/csdeTR/tinymr/internal/store"
	"github.com/csdeTR/tinymr/internal/transfer"
)

var (
	ErrDirTargetExists = errors.New("target directory already exists")
	ErrInvalidMode     = errors.New("invalid directory delete mode")
	ErrInvalidDirName  = errors.New("invalid directory name")
	ErrStorageMissing  = errors.New("original storage is not configured")
)

type RemoteDeleteError struct {
	Failures []string
}

func (e *RemoteDeleteError) Error() string {
	return strings.Join(e.Failures, "; ")
}

type Manager struct {
	dataDir   string
	store     *store.Store
	catalog   *catalog.Catalog
	transfers *transfer.Queue
	newRemote func(settings.Storage) (remote.Client, error)
}

type movedPath struct {
	from string
	to   string
}

type trackMove struct {
	track catalog.Track
	from  string
	to    string
	rel   string
}

func New(dataDir string, st *store.Store, cat *catalog.Catalog) *Manager {
	return &Manager{dataDir: dataDir, store: st, catalog: cat, newRemote: remote.New}
}

func (m *Manager) SetTransferQueue(queue *transfer.Queue) {
	m.transfers = queue
}

func (m *Manager) DeleteTracks(ctx context.Context, ids []string) (int, bool, error) {
	tracks, err := m.loadTracks(ctx, ids)
	if err != nil {
		return 0, false, err
	}
	return m.deleteTracks(ctx, tracks, nil)
}

func (m *Manager) loadTracks(ctx context.Context, ids []string) ([]catalog.Track, error) {
	seen := make(map[string]bool)
	tracks := make([]catalog.Track, 0, len(ids))
	for _, id := range ids {
		if id == "" || seen[id] {
			continue
		}
		seen[id] = true
		track, err := m.catalog.Track(ctx, id)
		if errors.Is(err, catalog.ErrNotFound) {
			continue
		}
		if err != nil {
			return nil, err
		}
		tracks = append(tracks, track)
	}
	return tracks, nil
}

func (m *Manager) deleteTracks(ctx context.Context, tracks []catalog.Track, dirIDs []int64) (int, bool, error) {
	if len(tracks) == 0 && len(dirIDs) == 0 {
		return 0, false, nil
	}
	ids := make([]string, len(tracks))
	for i, track := range tracks {
		ids[i] = track.ID
	}
	if m.transfers != nil && len(ids) > 0 {
		if err := m.transfers.Hold(ctx, ids); err != nil {
			return 0, false, err
		}
		reloaded, err := m.loadTracks(ctx, ids)
		if err != nil {
			m.transfers.Release(context.WithoutCancel(ctx), ids)
			return 0, false, err
		}
		tracks = reloaded
	}
	pending := m.collectRemoteDeletes(ctx, tracks)
	filePaths := m.trackFilePaths(tracks)
	playheadCleared, pendingIDs, err := m.deleteRows(ctx, tracks, dirIDs, pending, filePaths)
	if err != nil {
		if m.transfers != nil {
			m.transfers.Release(context.WithoutCancel(ctx), ids)
		}
		return 0, false, err
	}
	if err := m.processPendingFileDeletes(context.WithoutCancel(ctx)); err != nil {
		slog.Warn("delete track files", "error", err)
	}
	m.attemptRemoteDeletes(context.WithoutCancel(ctx), pending, pendingIDs)
	return len(tracks), playheadCleared, nil
}

func (m *Manager) trackFilePaths(tracks []catalog.Track) []string {
	seen := make(map[string]bool)
	var paths []string
	add := func(path string) {
		if path == "" || seen[path] {
			return
		}
		seen[path] = true
		paths = append(paths, path)
	}
	for _, track := range tracks {
		add(filepath.Join(m.dataDir, "library", filepath.FromSlash(track.LibraryPath)))
		if track.OriginalPath == "" {
			continue
		}
		if dir := catalog.OriginalDir(m.dataDir, track.ID, track.OriginalPath); dir != "" {
			add(dir)
		} else {
			add(track.OriginalPath)
		}
	}
	return paths
}

func (m *Manager) collectRemoteDeletes(ctx context.Context, tracks []catalog.Track) []pendingRemote {
	cfg, cfgErr := settings.Load(ctx, m.store.DB)
	var pending []pendingRemote
	addPending := func(track catalog.Track, storageID, key, message string) {
		pending = append(pending, pendingRemote{
			trackID: track.ID, title: track.Title, storageID: storageID, key: key, message: message,
		})
	}
	for _, track := range tracks {
		storageID := strings.TrimSpace(track.OriginalStorage)
		if storageID == "" || storageID == "local" {
			if !track.RemoteSynced {
				continue
			}
			if cfgErr != nil {
				addPending(track, storageID, "", "读取存储设置失败："+cfgErr.Error())
				continue
			}
			storageID = strings.TrimSpace(cfg.KeepOriginalStorage)
			if storageID == "" || storageID == "local" {
				continue
			}
		}
		key := track.OriginalKey
		if key == "" && track.OriginalPath != "" {
			key = "originals/" + track.ID + "/" + filepath.Base(track.OriginalPath)
		}
		prefix := ""
		if key == "" {
			prefix = "originals/" + track.ID + "/"
		}
		if cfgErr != nil {
			addPending(track, storageID, key+prefix, "读取存储设置失败："+cfgErr.Error())
			continue
		}
		if _, found := findRemoteStorage(cfg, storageID); !found {
			addPending(track, storageID, key+prefix, fmt.Sprintf("原始文件存储 %s 不存在", storageID))
			continue
		}
		addPending(track, storageID, key+prefix, "")
	}
	return pending
}

func (m *Manager) attemptRemoteDeletes(ctx context.Context, pending []pendingRemote, ids []int64) {
	if len(pending) != len(ids) {
		return
	}
	clients := make(map[string]remote.Client)
	for i, item := range pending {
		if item.storageID == "" || item.storageID == "local" {
			continue
		}
		cfg, err := settings.Load(ctx, m.store.DB)
		if err != nil {
			_ = m.UpdatePendingRemoteDelete(ctx, ids[i], "读取存储设置失败："+err.Error())
			continue
		}
		storage, found := findRemoteStorage(cfg, item.storageID)
		if !found {
			_ = m.UpdatePendingRemoteDelete(ctx, ids[i], fmt.Sprintf("原始文件存储 %s 不存在", item.storageID))
			continue
		}
		client := clients[storage.ID]
		if client == nil {
			client, err = m.newRemote(storage)
			if err != nil {
				_ = m.UpdatePendingRemoteDelete(ctx, ids[i], fmt.Sprintf("存储 %s 配置无效：%v", storage.ID, err))
				continue
			}
			clients[storage.ID] = client
		}
		key := item.key
		prefix := ""
		if strings.HasSuffix(key, "/") {
			prefix = key
			key = ""
		}
		deleteCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
		err = deleteRemoteOriginal(deleteCtx, client, key, prefix)
		cancel()
		if err != nil && !errors.Is(err, remote.ErrNotFound) {
			_ = m.UpdatePendingRemoteDelete(ctx, ids[i], fmt.Sprintf("从存储 %s 删除原始文件失败：%v", item.storageID, err))
			continue
		}
		_ = m.DeletePendingRemoteDelete(ctx, ids[i])
	}
}

type pendingRemote struct {
	trackID   string
	title     string
	storageID string
	key       string
	message   string
}

func findRemoteStorage(cfg settings.Settings, id string) (settings.Storage, bool) {
	for _, storage := range cfg.Storages {
		if storage.ID == id && storage.Type != "local" {
			return storage, true
		}
	}
	return settings.Storage{ID: id}, false
}

func deleteRemoteOriginal(ctx context.Context, client remote.Client, key, prefix string) error {
	if key != "" {
		return client.Delete(ctx, key)
	}
	if prefix == "" {
		return errors.New("无法确定远端对象键")
	}
	objects, err := client.List(ctx, prefix)
	if err != nil {
		return err
	}
	for _, object := range objects {
		if err := client.Delete(ctx, object.Key); err != nil {
			return err
		}
	}
	return nil
}

func (m *Manager) stageTrackFiles(tracks []catalog.Track, trashRoot string) ([]movedPath, error) {
	var staged []movedPath
	stage := func(from string, isDir bool) error {
		if from == "" {
			return nil
		}
		if _, err := os.Lstat(from); errors.Is(err, os.ErrNotExist) {
			return nil
		} else if err != nil {
			return err
		}
		target := filepath.Join(trashRoot, fmt.Sprintf("%03d-%s", len(staged), filepath.Base(from)))
		if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
			return err
		}
		if err := os.Rename(from, target); err != nil {
			return err
		}
		staged = append(staged, movedPath{from: from, to: target})
		_ = isDir
		return nil
	}
	for _, track := range tracks {
		if err := stage(filepath.Join(m.dataDir, "library", filepath.FromSlash(track.LibraryPath)), true); err != nil {
			m.rollbackStaged(staged)
			return nil, err
		}
		if track.OriginalPath != "" {
			from := track.OriginalPath
			isDir := false
			if dir := catalog.OriginalDir(m.dataDir, track.ID, track.OriginalPath); dir != "" {
				from = dir
				isDir = true
			}
			if err := stage(from, isDir); err != nil {
				m.rollbackStaged(staged)
				return nil, err
			}
		}
	}
	return staged, nil
}

func (m *Manager) rollbackStaged(staged []movedPath) {
	for i := len(staged) - 1; i >= 0; i-- {
		move := staged[i]
		_ = os.MkdirAll(filepath.Dir(move.from), 0o755)
		_ = os.Rename(move.to, move.from)
	}
}

func (m *Manager) deleteRows(ctx context.Context, tracks []catalog.Track, dirIDs []int64, pending []pendingRemote, filePaths []string) (bool, []int64, error) {
	tx, err := m.store.DB.BeginTx(ctx, nil)
	if err != nil {
		return false, nil, err
	}
	defer tx.Rollback()

	ids := make([]string, len(tracks))
	for i, track := range tracks {
		ids[i] = track.ID
	}
	playheadCleared := false
	if len(ids) > 0 {
		args := make([]any, 0, len(ids)+1)
		args = append(args, time.Now().UnixMilli())
		for _, id := range ids {
			args = append(args, id)
		}
		res, err := tx.ExecContext(ctx, `UPDATE playhead SET track_id = NULL, playing = 0, position_ms = 0,
			media_seq = media_seq + 1, title = '', artist = '', album = '', updated_at = ?
			WHERE id = 1 AND track_id IN (`+placeholders(len(ids))+`)`, args...)
		if err != nil {
			return false, nil, err
		}
		if affected, _ := res.RowsAffected(); affected > 0 {
			playheadCleared = true
		}
		if _, err := tx.ExecContext(ctx, `DELETE FROM history WHERE track_id IN (`+placeholders(len(ids))+`)`, stringArgs(ids)...); err != nil {
			return false, nil, err
		}
		if _, err := tx.ExecContext(ctx, `DELETE FROM queue_items WHERE track_id IN (`+placeholders(len(ids))+`)`, stringArgs(ids)...); err != nil {
			return false, nil, err
		}
		playlists, err := playlistIDs(ctx, tx, ids)
		if err != nil {
			return false, nil, err
		}
		if _, err := tx.ExecContext(ctx, `DELETE FROM playlist_items WHERE track_id IN (`+placeholders(len(ids))+`)`, stringArgs(ids)...); err != nil {
			return false, nil, err
		}
		for _, playlistID := range playlists {
			if err := renumberPlaylist(ctx, tx, playlistID); err != nil {
				return false, nil, err
			}
		}
		if _, err := tx.ExecContext(ctx, `DELETE FROM tracks WHERE id IN (`+placeholders(len(ids))+`)`, stringArgs(ids)...); err != nil {
			return false, nil, err
		}
		if _, err := tx.ExecContext(ctx, `DELETE FROM original_transfers WHERE track_id IN (`+placeholders(len(ids))+`)`, stringArgs(ids)...); err != nil {
			return false, nil, err
		}
	}
	pendingIDs, err := insertPendingRemoteDeletes(ctx, tx, pending)
	if err != nil {
		return false, nil, err
	}
	for _, path := range filePaths {
		if err := store.QueueFileDeleteTx(ctx, tx, path); err != nil {
			return false, nil, err
		}
	}
	if err := clearImportJobDirRefs(ctx, tx, dirIDs); err != nil {
		return false, nil, err
	}
	for _, dirID := range dirIDs {
		if _, err := tx.ExecContext(ctx, `DELETE FROM dirs WHERE id = ?`, dirID); err != nil {
			return false, nil, err
		}
	}
	if err := tx.Commit(); err != nil {
		return false, nil, err
	}
	return playheadCleared, pendingIDs, nil
}

func clearImportJobDirRefs(ctx context.Context, tx *sql.Tx, dirIDs []int64) error {
	if len(dirIDs) == 0 {
		return nil
	}
	args := make([]any, 0, len(dirIDs)+1)
	args = append(args, time.Now().UnixMilli())
	for _, id := range dirIDs {
		args = append(args, id)
	}
	where := `dir_id IN (` + placeholders(len(dirIDs)) + `)`
	if _, err := tx.ExecContext(ctx, `UPDATE import_jobs SET status = 'failed', error = '目标目录已删除', updated_at = ?
		WHERE `+where+` AND status IN ('pending', 'paused', 'probing', 'transcoding')`, args...); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `UPDATE import_jobs SET dir_id = NULL WHERE `+where, intArgs(dirIDs)...); err != nil {
		return err
	}
	return nil
}

func intArgs(values []int64) []any {
	args := make([]any, len(values))
	for i, value := range values {
		args[i] = value
	}
	return args
}

func playlistIDs(ctx context.Context, tx *sql.Tx, trackIDs []string) ([]int64, error) {
	rows, err := tx.QueryContext(ctx, `SELECT DISTINCT playlist_id FROM playlist_items WHERE track_id IN (`+placeholders(len(trackIDs))+`)`, stringArgs(trackIDs)...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var ids []int64
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		ids = append(ids, id)
	}
	return ids, rows.Err()
}

func renumberPlaylist(ctx context.Context, tx *sql.Tx, playlistID int64) error {
	_, err := tx.ExecContext(ctx, `
		WITH ranked AS (
			SELECT id, ROW_NUMBER() OVER (ORDER BY position, id) - 1 AS new_position
			FROM playlist_items
			WHERE playlist_id = ?
		)
		UPDATE playlist_items
		SET position = (SELECT new_position FROM ranked WHERE ranked.id = playlist_items.id)
		WHERE playlist_id = ?`, playlistID, playlistID)
	return err
}

func (m *Manager) MoveTracks(ctx context.Context, ids []string, targetDirID int64) (int, error) {
	target, err := m.catalog.Dir(ctx, targetDirID)
	if err != nil {
		return 0, err
	}
	tracks, err := m.loadTracks(ctx, ids)
	if err != nil {
		return 0, err
	}
	var moves []trackMove
	seen := make(map[string]bool)
	for _, track := range tracks {
		if track.DirID == targetDirID || seen[track.ID] {
			continue
		}
		seen[track.ID] = true
		rel := filepath.ToSlash(filepath.Join(target.Path, track.ID))
		from := filepath.Join(m.dataDir, "library", filepath.FromSlash(track.LibraryPath))
		to := filepath.Join(m.dataDir, "library", filepath.FromSlash(rel))
		if _, err := os.Stat(from); err != nil {
			return 0, fmt.Errorf("audio %s library files are missing", track.ID)
		}
		if _, err := os.Stat(to); err == nil {
			return 0, ErrDirTargetExists
		}
		moves = append(moves, trackMove{track: track, from: from, to: to, rel: rel})
	}
	if len(moves) == 0 {
		return 0, nil
	}
	jobPayload := fsJobPayload{}
	for _, item := range moves {
		jobPayload.Tracks = append(jobPayload.Tracks, fsJobTrack{
			ID: item.track.ID, From: item.from, To: item.to, ToRel: item.rel,
		})
	}
	jobID, err := m.createMoveJob(ctx, fsJobMoveTracks, jobPayload)
	if err != nil {
		return 0, err
	}
	moved := 0
	for _, item := range moves {
		if err := os.MkdirAll(filepath.Dir(item.to), 0o755); err != nil {
			m.rollbackMoves(moves[:moved])
			return moved, err
		}
		if err := os.Rename(item.from, item.to); err != nil {
			m.rollbackMoves(moves[:moved])
			return moved, err
		}
		moved++
	}
	tx, err := m.store.DB.BeginTx(ctx, nil)
	if err != nil {
		m.rollbackMoves(moves)
		return 0, err
	}
	now := time.Now().UnixMilli()
	for _, item := range moves {
		if _, err := tx.ExecContext(ctx, `UPDATE tracks SET dir_id = ?, library_path = ?, updated_at = ? WHERE id = ?`,
			targetDirID, item.rel, now, item.track.ID); err != nil {
			tx.Rollback()
			m.rollbackMoves(moves)
			return 0, err
		}
	}
	if err := tx.Commit(); err != nil {
		m.rollbackMoves(moves)
		return 0, err
	}
	m.finishMoveJob(ctx, jobID)
	return len(moves), nil
}

func (m *Manager) rollbackMoves(moves []trackMove) {
	for i := len(moves) - 1; i >= 0; i-- {
		_ = os.MkdirAll(filepath.Dir(moves[i].from), 0o755)
		_ = os.Rename(moves[i].to, moves[i].from)
	}
}

func (m *Manager) CopyTracks(ctx context.Context, ids []string, targetDirID int64) (int, error) {
	target, err := m.catalog.Dir(ctx, targetDirID)
	if err != nil {
		return 0, err
	}
	tracks, err := m.loadTracks(ctx, ids)
	if err != nil {
		return 0, err
	}
	now := time.Now().UnixMilli()
	copied := 0
	for _, track := range tracks {
		newID := catalog.NewID()
		rel := filepath.ToSlash(filepath.Join(target.Path, newID))
		srcDir := filepath.Join(m.dataDir, "library", filepath.FromSlash(track.LibraryPath))
		dstDir := filepath.Join(m.dataDir, "library", filepath.FromSlash(rel))
		if err := copyDirectory(srcDir, dstDir); err != nil {
			return copied, err
		}
		next := track
		next.ID = newID
		next.DirID = targetDirID
		next.LibraryPath = rel
		next.CreatedAt = now
		next.UpdatedAt = now
		next.RemoteState = ""
		next.RemoteError = ""
		next.RemoteSynced = false
		next.OriginalKey = ""
		next.OriginalName = ""
		next.OriginalStorage = "local"
		next.OriginalPath = ""
		next.OriginalKept = false
		if track.OriginalKept && track.OriginalPath != "" {
			originalName := filepath.Base(track.OriginalPath)
			newOriginal := filepath.Join(m.dataDir, "originals", newID, originalName)
			if err := copyFile(track.OriginalPath, newOriginal); err == nil {
				next.OriginalPath = newOriginal
				next.OriginalKept = true
				next.OriginalName = track.OriginalName
				next.OriginalSizeBytes = track.OriginalSizeBytes
				next.SourceSHA256 = track.SourceSHA256
			}
		}
		if err := m.catalog.CreateTrack(ctx, next); err != nil {
			_ = os.RemoveAll(dstDir)
			if next.OriginalPath != "" {
				_ = os.RemoveAll(filepath.Dir(next.OriginalPath))
			}
			return copied, err
		}
		copied++
	}
	return copied, nil
}

func copyDirectory(src, dst string) error {
	info, err := os.Stat(src)
	if err != nil {
		return err
	}
	if !info.IsDir() {
		return errors.New("source library path is not a directory")
	}
	if err := os.MkdirAll(dst, info.Mode().Perm()); err != nil {
		return err
	}
	entries, err := os.ReadDir(src)
	if err != nil {
		return err
	}
	for _, entry := range entries {
		from := filepath.Join(src, entry.Name())
		to := filepath.Join(dst, entry.Name())
		if entry.IsDir() {
			if err := copyDirectory(from, to); err != nil {
				return err
			}
			continue
		}
		if err := copyFile(from, to); err != nil {
			return err
		}
	}
	return nil
}

func copyFile(src, dst string) error {
	if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
		return err
	}
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := os.Create(dst)
	if err != nil {
		return err
	}
	if _, err := io.Copy(out, in); err != nil {
		out.Close()
		_ = os.Remove(dst)
		return err
	}
	if err := out.Close(); err != nil {
		_ = os.Remove(dst)
		return err
	}
	return nil
}

func (m *Manager) MoveDir(ctx context.Context, id int64, name string, parentID *int64) (catalog.Dir, bool, error) {
	name = strings.TrimSpace(name)
	if name == "" || len(name) > 128 || name == "." || name == ".." || strings.ContainsAny(name, "/\\") {
		return catalog.Dir{}, false, ErrInvalidDirName
	}
	dirs, err := m.catalog.ListDirs(ctx)
	if err != nil {
		return catalog.Dir{}, false, err
	}
	byID := make(map[int64]catalog.Dir, len(dirs))
	for _, dir := range dirs {
		byID[dir.ID] = dir
	}
	dir, ok := byID[id]
	if !ok {
		return catalog.Dir{}, false, catalog.ErrNotFound
	}
	if dir.System && (name != dir.Name || !sameParent(dir.ParentID, parentID)) {
		return catalog.Dir{}, false, catalog.ErrSystemDir
	}
	if parentID == nil && dir.ParentID != nil {
		return catalog.Dir{}, false, catalog.ErrParentRequired
	}
	if parentID != nil && *parentID <= 0 {
		return catalog.Dir{}, false, catalog.ErrParentRequired
	}
	subtree, err := subtreeIDs(dirs, id)
	if err != nil {
		return catalog.Dir{}, false, err
	}
	if parentID != nil {
		if subtree[*parentID] {
			return catalog.Dir{}, false, catalog.ErrDirCycle
		}
		if _, ok := byID[*parentID]; !ok {
			return catalog.Dir{}, false, catalog.ErrParentInvalid
		}
	}
	for _, other := range dirs {
		if other.ID == id || other.Name != name {
			continue
		}
		if sameParent(other.ParentID, parentID) {
			return catalog.Dir{}, false, catalog.ErrExists
		}
	}
	oldPath := dir.Path
	newPath := name
	if parentID != nil {
		newPath = byID[*parentID].Path + "/" + name
	}
	if oldPath == newPath {
		return dir, false, nil
	}
	oldPhysical := filepath.Join(m.dataDir, "library", filepath.FromSlash(oldPath))
	newPhysical := filepath.Join(m.dataDir, "library", filepath.FromSlash(newPath))
	allTracks, err := m.catalog.AllTracksLite(ctx)
	if err != nil {
		return catalog.Dir{}, false, err
	}
	prefix := oldPath + "/"
	var changed []catalog.Track
	for _, track := range allTracks {
		if strings.HasPrefix(track.LibraryPath, prefix) {
			track.LibraryPath = newPath + strings.TrimPrefix(track.LibraryPath, oldPath)
			changed = append(changed, track)
		}
	}
	renamed := false
	jobID := int64(0)
	if _, statErr := os.Stat(oldPhysical); statErr == nil {
		if _, err := os.Stat(newPhysical); err == nil {
			return catalog.Dir{}, false, ErrDirTargetExists
		}
		payload := fsJobPayload{Dirs: []fsJobDir{{ID: id, From: oldPhysical, To: newPhysical, NewName: name, ParentID: parentID}}}
		for _, track := range changed {
			oldRel := oldPath + strings.TrimPrefix(track.LibraryPath, newPath)
			from := filepath.Join(m.dataDir, "library", filepath.FromSlash(oldRel))
			to := filepath.Join(m.dataDir, "library", filepath.FromSlash(track.LibraryPath))
			payload.Tracks = append(payload.Tracks, fsJobTrack{ID: track.ID, From: from, To: to, ToRel: track.LibraryPath})
		}
		jobID, err = m.createMoveJob(ctx, fsJobMoveDir, payload)
		if err != nil {
			return catalog.Dir{}, false, err
		}
		if err := os.MkdirAll(filepath.Dir(newPhysical), 0o755); err != nil {
			return catalog.Dir{}, false, err
		}
		if err := os.Rename(oldPhysical, newPhysical); err != nil {
			return catalog.Dir{}, false, err
		}
		renamed = true
	}
	tx, err := m.store.DB.BeginTx(ctx, nil)
	if err != nil {
		if renamed {
			_ = os.Rename(newPhysical, oldPhysical)
		}
		return catalog.Dir{}, false, err
	}
	defer tx.Rollback()
	var parentArg any
	if parentID != nil {
		parentArg = *parentID
	}
	if _, err := tx.ExecContext(ctx, `UPDATE dirs SET parent_id = ?, name = ? WHERE id = ?`, parentArg, name, id); err != nil {
		if renamed {
			_ = os.Rename(newPhysical, oldPhysical)
		}
		if strings.Contains(err.Error(), "UNIQUE") {
			return catalog.Dir{}, false, catalog.ErrExists
		}
		return catalog.Dir{}, false, err
	}
	now := time.Now().UnixMilli()
	for _, track := range changed {
		if _, err := tx.ExecContext(ctx, `UPDATE tracks SET library_path = ?, updated_at = ? WHERE id = ?`, track.LibraryPath, now, track.ID); err != nil {
			if renamed {
				_ = os.Rename(newPhysical, oldPhysical)
			}
			return catalog.Dir{}, false, err
		}
	}
	if err := tx.Commit(); err != nil {
		if renamed {
			_ = os.Rename(newPhysical, oldPhysical)
		}
		return catalog.Dir{}, false, err
	}
	m.finishMoveJob(ctx, jobID)
	updated, err := m.catalog.Dir(ctx, id)
	if err != nil {
		return catalog.Dir{}, false, err
	}
	return updated, m.hasCurrent(ctx, changed), nil
}

func (m *Manager) DeleteDir(ctx context.Context, id int64, mode string, targetID *int64) (int, bool, error) {
	if mode != "delete" && mode != "merge" {
		return 0, false, ErrInvalidMode
	}
	dirs, err := m.catalog.ListDirs(ctx)
	if err != nil {
		return 0, false, err
	}
	byID := make(map[int64]catalog.Dir, len(dirs))
	for _, dir := range dirs {
		byID[dir.ID] = dir
	}
	dir, ok := byID[id]
	if !ok {
		return 0, false, catalog.ErrNotFound
	}
	subtree, err := subtreeIDs(dirs, id)
	if err != nil {
		return 0, false, err
	}
	var subtreeDirs []catalog.Dir
	for _, item := range dirs {
		if subtree[item.ID] {
			subtreeDirs = append(subtreeDirs, item)
			if item.System {
				return 0, false, catalog.ErrSystemDir
			}
		}
	}
	sort.Slice(subtreeDirs, func(i, j int) bool { return len(subtreeDirs[i].Path) > len(subtreeDirs[j].Path) })
	dirIDs := make([]int64, len(subtreeDirs))
	for i, item := range subtreeDirs {
		dirIDs[i] = item.ID
	}
	allTracks, err := m.catalog.AllTracksLite(ctx)
	if err != nil {
		return 0, false, err
	}
	var tracks []catalog.Track
	for _, track := range allTracks {
		if subtree[track.DirID] {
			tracks = append(tracks, track)
		}
	}
	if mode == "delete" {
		deleted, playhead, err := m.deleteTracks(ctx, tracks, dirIDs)
		if err != nil {
			return 0, false, err
		}
		m.queueDirDelete(ctx, dir.Path)
		return deleted, playhead, nil
	}

	if targetID == nil {
		return 0, false, errors.New("target directory is required")
	}
	if subtree[*targetID] {
		return 0, false, catalog.ErrDirCycle
	}
	target, ok := byID[*targetID]
	if !ok {
		return 0, false, catalog.ErrNotFound
	}
	moved, playhead, err := m.mergeInto(ctx, tracks, target, dirIDs)
	if err != nil {
		return 0, false, err
	}
	m.queueDirDelete(ctx, dir.Path)
	return moved, playhead, nil
}

func (m *Manager) queueDirDelete(ctx context.Context, rel string) {
	path := filepath.Join(m.dataDir, "library", filepath.FromSlash(rel))
	if err := m.store.QueueFileDelete(ctx, path); err != nil {
		slog.Warn("queue directory delete", "path", path, "error", err)
		return
	}
	if err := m.processPendingFileDeletes(ctx); err != nil {
		slog.Warn("delete directory", "path", path, "error", err)
	}
}

func (m *Manager) mergeInto(ctx context.Context, tracks []catalog.Track, target catalog.Dir, dirIDs []int64) (int, bool, error) {
	type pendingMove struct {
		track  catalog.Track
		newRel string
	}
	var pending []pendingMove
	var moves []movedPath
	rollback := func() {
		for i := len(moves) - 1; i >= 0; i-- {
			_ = os.MkdirAll(filepath.Dir(moves[i].from), 0o755)
			_ = os.Rename(moves[i].to, moves[i].from)
		}
	}
	for _, track := range tracks {
		newRel := filepath.ToSlash(filepath.Join(target.Path, track.ID))
		oldPhysical := filepath.Join(m.dataDir, "library", filepath.FromSlash(track.LibraryPath))
		newPhysical := filepath.Join(m.dataDir, "library", filepath.FromSlash(newRel))
		if oldPhysical != newPhysical {
			if _, err := os.Stat(oldPhysical); err == nil {
				if _, err := os.Stat(newPhysical); err == nil {
					rollback()
					return 0, false, ErrDirTargetExists
				}
				if err := os.MkdirAll(filepath.Dir(newPhysical), 0o755); err != nil {
					rollback()
					return 0, false, err
				}
				if err := os.Rename(oldPhysical, newPhysical); err != nil {
					rollback()
					return 0, false, err
				}
				moves = append(moves, movedPath{from: oldPhysical, to: newPhysical})
			}
		}
		pending = append(pending, pendingMove{track: track, newRel: newRel})
	}
	payload := fsJobPayload{}
	for _, item := range pending {
		payload.Tracks = append(payload.Tracks, fsJobTrack{
			ID:    item.track.ID,
			From:  filepath.Join(m.dataDir, "library", filepath.FromSlash(item.track.LibraryPath)),
			To:    filepath.Join(m.dataDir, "library", filepath.FromSlash(item.newRel)),
			ToRel: item.newRel,
		})
	}
	jobID, err := m.createMoveJob(ctx, fsJobMergeDir, payload)
	if err != nil {
		rollback()
		return 0, false, err
	}
	tx, err := m.store.DB.BeginTx(ctx, nil)
	if err != nil {
		rollback()
		return 0, false, err
	}
	defer tx.Rollback()
	now := time.Now().UnixMilli()
	for _, item := range pending {
		if _, err := tx.ExecContext(ctx, `UPDATE tracks SET dir_id = ?, library_path = ?, updated_at = ? WHERE id = ?`,
			target.ID, item.newRel, now, item.track.ID); err != nil {
			rollback()
			return 0, false, err
		}
	}
	if err := clearImportJobDirRefs(ctx, tx, dirIDs); err != nil {
		rollback()
		return 0, false, err
	}
	for _, dirID := range dirIDs {
		if _, err := tx.ExecContext(ctx, `DELETE FROM dirs WHERE id = ?`, dirID); err != nil {
			rollback()
			return 0, false, err
		}
	}
	if err := tx.Commit(); err != nil {
		rollback()
		return 0, false, err
	}
	m.finishMoveJob(ctx, jobID)
	return len(tracks), m.hasCurrent(ctx, tracks), nil
}

func subtreeIDs(dirs []catalog.Dir, rootID int64) (map[int64]bool, error) {
	children := make(map[int64][]int64)
	found := false
	for _, dir := range dirs {
		if dir.ID == rootID {
			found = true
		}
		if dir.ParentID != nil {
			children[*dir.ParentID] = append(children[*dir.ParentID], dir.ID)
		}
	}
	if !found {
		return nil, catalog.ErrNotFound
	}
	out := map[int64]bool{rootID: true}
	stack := append([]int64(nil), children[rootID]...)
	for len(stack) > 0 {
		id := stack[len(stack)-1]
		stack = stack[:len(stack)-1]
		if out[id] {
			continue
		}
		out[id] = true
		stack = append(stack, children[id]...)
	}
	return out, nil
}

func (m *Manager) hasCurrent(ctx context.Context, tracks []catalog.Track) bool {
	var current sql.NullString
	if err := m.store.DB.QueryRowContext(ctx, `SELECT track_id FROM playhead WHERE id = 1`).Scan(&current); err != nil {
		return false
	}
	if !current.Valid {
		return false
	}
	for _, track := range tracks {
		if track.ID == current.String {
			return true
		}
	}
	return false
}

func sameParent(a, b *int64) bool {
	if a == nil || b == nil {
		return a == nil && b == nil
	}
	return *a == *b
}

func placeholders(n int) string {
	if n <= 0 {
		return ""
	}
	return strings.TrimSuffix(strings.Repeat("?,", n), ",")
}

func stringArgs(ids []string) []any {
	args := make([]any, len(ids))
	for i, id := range ids {
		args[i] = id
	}
	return args
}
