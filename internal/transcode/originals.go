package transcode

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/csdeTR/tinymr/internal/catalog"
	"github.com/csdeTR/tinymr/internal/remote"
	"github.com/csdeTR/tinymr/internal/settings"
	"github.com/csdeTR/tinymr/internal/transfer"
)

type Metadata struct {
	Title  string `json:"title"`
	Artist string `json:"artist"`
	Album  string `json:"album"`
}

type OriginalPreparation struct {
	Token        string   `json:"token"`
	SHA256       string   `json:"sha256"`
	SizeBytes    int64    `json:"sizeBytes"`
	OriginalName string   `json:"originalName"`
	Metadata     Metadata `json:"metadata"`
}

type OriginalInfo struct {
	TrackID           string `json:"trackId"`
	OriginalKept      bool   `json:"originalKept"`
	DurationMS        int64  `json:"durationMs"`
	SizeBytes         int64  `json:"sizeBytes"`
	OriginalSizeBytes int64  `json:"originalSizeBytes"`
	SourceSHA256      string `json:"sourceSha256"`
	StorageID         string `json:"storageId"`
	StorageName       string `json:"storageName"`
	OriginalName      string `json:"originalName"`
	LocalExists       bool   `json:"localExists"`
	RemoteExists      bool   `json:"remoteExists"`
}

type stagingRecord struct {
	Token        string
	TrackID      string
	Path         string
	OriginalName string
	SHA256       string
	SizeBytes    int64
	MetadataJSON string
	CreatedAt    int64
}

func (s *Service) cleanupStaging(ctx context.Context) {
	cutoff := time.Now().Add(-24 * time.Hour).UnixMilli()
	rows, err := s.store.DB.QueryContext(ctx, `SELECT token, path FROM originals_staging WHERE created_at < ?`, cutoff)
	if err != nil {
		return
	}
	var tokens []string
	for rows.Next() {
		var token, path string
		if rows.Scan(&token, &path) == nil {
			_ = os.Remove(path)
			tokens = append(tokens, token)
		}
	}
	rows.Close()
	for _, token := range tokens {
		_, _ = s.store.DB.ExecContext(ctx, `DELETE FROM originals_staging WHERE token = ?`, token)
	}
}

func (s *Service) PrepareOriginal(ctx context.Context, trackID string, src io.Reader, originalName string, maxBytes ...int64) (OriginalPreparation, error) {
	if _, err := s.catalog.Track(ctx, trackID); err != nil {
		return OriginalPreparation{}, err
	}
	if err := s.ActiveJob(ctx, trackID); err != nil {
		return OriginalPreparation{}, err
	}
	originalName = filepath.Base(strings.TrimSpace(originalName))
	if originalName == "" || originalName == "." || originalName == ".." {
		return OriginalPreparation{}, errors.New("original filename is required")
	}
	ext := filepath.Ext(originalName)
	if len(ext) > 16 {
		ext = ""
	}
	token := catalog.NewID()
	dir := filepath.Join(s.cfg.DataDir, "tmp", "orig")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return OriginalPreparation{}, err
	}
	tmp, err := os.CreateTemp(dir, ".orig-*")
	if err != nil {
		return OriginalPreparation{}, err
	}
	tmpPath := tmp.Name()
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.Remove(tmpPath)
		}
	}()
	hash := sha256.New()
	size, err := io.Copy(io.MultiWriter(tmp, hash), src)
	if err != nil {
		_ = tmp.Close()
		return OriginalPreparation{}, err
	}
	if len(maxBytes) > 0 && maxBytes[0] > 0 && size > maxBytes[0] {
		_ = tmp.Close()
		return OriginalPreparation{}, ErrOriginalTooLarge
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		return OriginalPreparation{}, err
	}
	if err := tmp.Close(); err != nil {
		return OriginalPreparation{}, err
	}
	probe, err := probeFileGated(ctx, s, tmpPath)
	if err != nil {
		return OriginalPreparation{}, err
	}
	finalPath := filepath.Join(dir, token+ext)
	if err := os.Rename(tmpPath, finalPath); err != nil {
		return OriginalPreparation{}, err
	}
	cleanup = false
	meta := Metadata{Title: probe.Title, Artist: probe.Artist, Album: probe.Album}
	metadataJSON, _ := json.Marshal(meta)
	now := time.Now().UnixMilli()
	if _, err := s.store.DB.ExecContext(ctx, `INSERT INTO originals_staging
		(token, track_id, path, original_name, sha256, size_bytes, metadata_json, created_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?)`,
		token, trackID, finalPath, originalName, hex.EncodeToString(hash.Sum(nil)), size, string(metadataJSON), now); err != nil {
		_ = os.Remove(finalPath)
		return OriginalPreparation{}, err
	}
	return OriginalPreparation{
		Token: token, SHA256: hex.EncodeToString(hash.Sum(nil)), SizeBytes: size,
		OriginalName: originalName, Metadata: meta,
	}, nil
}

func (s *Service) CommitOriginal(ctx context.Context, trackID, token string) (catalog.Track, error) {
	track, err := s.catalog.Track(ctx, trackID)
	if err != nil {
		return catalog.Track{}, err
	}
	staging, err := s.staging(ctx, token, trackID)
	if err != nil {
		return catalog.Track{}, err
	}
	held := false
	if s.transfers != nil {
		if err := s.transfers.Hold(ctx, []string{trackID}); err != nil {
			return catalog.Track{}, err
		}
		held = true
		track, err = s.catalog.Track(ctx, trackID)
		if err != nil {
			return catalog.Track{}, err
		}
	}
	committed := false
	defer func() {
		if held && !committed {
			s.transfers.Release(context.WithoutCancel(ctx), []string{trackID})
		}
	}()
	if err := s.ActiveJob(ctx, trackID); err != nil {
		return catalog.Track{}, err
	}
	cfg, err := settings.Load(ctx, s.store.DB)
	if err != nil {
		return catalog.Track{}, err
	}
	storageID := track.OriginalStorage
	if storageID == "" || !track.OriginalKept || (storageID == "local" && track.OriginalPath == "") {
		storageID = cfg.KeepOriginalStorage
	}
	if storageID == "" {
		storageID = "local"
	}
	storage, err := findStorage(cfg, storageID)
	if err != nil {
		return catalog.Track{}, err
	}
	ext := strings.ToLower(filepath.Ext(staging.OriginalName))
	target := filepath.Join(s.cfg.DataDir, "originals", trackID, "original-"+token+ext)
	if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
		return catalog.Track{}, err
	}
	jobID, err := s.createFSJob(ctx, fsJobOriginalCommit, originalsJobPayload{
		TrackID: trackID, From: staging.Path, To: target, OldPath: track.OriginalPath,
	})
	if err != nil {
		return catalog.Track{}, err
	}
	if err := os.Rename(staging.Path, target); err != nil {
		s.finishFSJob(ctx, jobID)
		return catalog.Track{}, err
	}
	updated := track
	updated.SourceSHA256 = staging.SHA256
	updated.OriginalSizeBytes = staging.SizeBytes
	updated.OriginalName = staging.OriginalName
	updated.OriginalKept = true
	updated.OriginalStorage = storageID
	updated.OriginalPath = target
	updated.OriginalKey = ""
	updated.RemoteSynced = false
	updated.RemoteState = ""
	updated.RemoteError = ""
	if storage.Type != "local" {
		updated.RemoteState = "pending"
	}
	if err := s.catalog.UpdateOriginal(ctx, updated); err != nil {
		_ = os.Rename(target, staging.Path)
		return catalog.Track{}, err
	}
	committed = true
	_, _ = s.store.DB.ExecContext(ctx, `DELETE FROM originals_staging WHERE token = ?`, token)
	_ = os.Remove(staging.Path)
	if track.OriginalPath != "" && track.OriginalPath != target {
		_ = s.store.QueueFileDelete(ctx, track.OriginalPath)
	}
	s.finishFSJob(ctx, jobID)

	oldStorageID := track.OriginalStorage
	oldKey := track.OriginalKey
	targetKey := "originals/" + trackID + "/original" + ext
	if storage.Type == "local" {
		if s.transfers != nil {
			s.transfers.RemoveTrack(context.WithoutCancel(ctx), trackID)
		}
		if oldStorageID != "" && oldStorageID != "local" && oldKey != "" {
			if err := s.deleteRemoteStorageKey(ctx, oldStorageID, oldKey); err != nil && !errors.Is(err, remote.ErrNotFound) {
				s.recordPendingRemoteDelete(ctx, trackID, track.Title, oldStorageID, oldKey, err.Error())
			}
		}
		return s.catalog.Track(ctx, trackID)
	}

	cleanupStorage, cleanupKey := "", ""
	if oldStorageID != "" && oldStorageID != "local" && oldKey != "" && (oldStorageID != storageID || oldKey != targetKey) {
		cleanupStorage = oldStorageID
		cleanupKey = oldKey
	}
	if s.transfers == nil {
		_ = s.catalog.SetRemoteState(ctx, trackID, "failed", "远端传输队列不可用")
		return s.catalog.Track(ctx, trackID)
	}
	queued, queueErr := s.transfers.EnqueueUpload(ctx, transfer.UploadRequest{
		TrackID:        trackID,
		TargetStorage:  storageID,
		SourcePath:     target,
		TargetKey:      targetKey,
		CleanupStorage: cleanupStorage,
		CleanupKey:     cleanupKey,
	})
	if queueErr != nil {
		s.transfers.RemoveTrack(context.WithoutCancel(ctx), trackID)
		_ = s.catalog.SetRemoteState(ctx, trackID, "failed", truncateError(queueErr))
		if cleanupStorage != "" {
			s.recordPendingRemoteDelete(ctx, trackID, track.Title, cleanupStorage, cleanupKey, queueErr.Error())
		}
	} else if !queued {
		s.transfers.RemoveTrack(context.WithoutCancel(ctx), trackID)
		_ = s.catalog.SetRemoteState(ctx, trackID, "failed", "该曲目已有传输任务")
	}
	return s.catalog.Track(ctx, trackID)
}

func (s *Service) RemoveOriginal(ctx context.Context, trackID string) (string, error) {
	track, err := s.catalog.Track(ctx, trackID)
	if err != nil {
		return "", err
	}
	held := false
	if s.transfers != nil {
		if err := s.transfers.Hold(ctx, []string{trackID}); err != nil {
			return "", err
		}
		held = true
		track, err = s.catalog.Track(ctx, trackID)
		if err != nil {
			return "", err
		}
	}
	committed := false
	defer func() {
		if held && !committed {
			s.transfers.Release(context.WithoutCancel(ctx), []string{trackID})
		}
	}()
	if err := s.ActiveJob(ctx, trackID); err != nil {
		return "", err
	}
	oldStorage := track.OriginalStorage
	oldKey := track.OriginalKey
	oldPath := track.OriginalPath
	track.SourceSHA256 = ""
	track.OriginalPath = ""
	track.OriginalStorage = "local"
	track.OriginalKey = ""
	track.OriginalName = ""
	track.OriginalSizeBytes = 0
	track.OriginalKept = false
	track.RemoteSynced = false
	track.RemoteState = ""
	track.RemoteError = ""
	if err := s.catalog.UpdateOriginal(ctx, track); err != nil {
		return "", err
	}
	committed = true
	if s.transfers != nil {
		s.transfers.RemoveTrack(context.WithoutCancel(ctx), trackID)
	}
	if oldPath != "" {
		_ = s.store.QueueFileDelete(ctx, oldPath)
		if err := os.Remove(oldPath); err == nil {
			_ = s.store.ClearPendingFileDelete(ctx, oldPath)
		}
		if dir := catalog.OriginalDir(s.cfg.DataDir, trackID, oldPath); dir != "" {
			_ = os.Remove(dir)
		}
	}
	warning := ""
	if oldStorage != "" && oldStorage != "local" && oldKey != "" {
		if err := s.deleteRemoteStorageKey(ctx, oldStorage, oldKey); err != nil && !errors.Is(err, remote.ErrNotFound) {
			s.recordPendingRemoteDelete(ctx, trackID, track.Title, oldStorage, oldKey, err.Error())
			warning = "远端原始文件删除失败：" + err.Error()
		}
	}
	return warning, nil
}

func (s *Service) PurgeOriginalStorage(ctx context.Context, storageID string) (int, []string, error) {
	if storageID == "" || storageID == "local" {
		return 0, nil, errors.New("local storage cannot be purged")
	}
	cfg, err := settings.Load(ctx, s.store.DB)
	if err != nil {
		return 0, nil, err
	}
	storage, err := findStorage(cfg, storageID)
	if err != nil {
		return 0, nil, err
	}
	client, err := remote.New(storage)
	if err != nil {
		return 0, nil, err
	}
	type sourceTrack struct {
		id    string
		title string
		key   string
	}
	var tracks []sourceTrack
	rows, err := s.store.DB.QueryContext(ctx, `SELECT id, title, original_key FROM tracks
		WHERE original_kept = 1 AND original_storage = ?`, storageID)
	if err != nil {
		return 0, nil, err
	}
	for rows.Next() {
		var item sourceTrack
		if err := rows.Scan(&item.id, &item.title, &item.key); err != nil {
			rows.Close()
			return 0, nil, err
		}
		tracks = append(tracks, item)
	}
	if err := rows.Close(); err != nil {
		return 0, nil, err
	}
	pendingKeys := make(map[string]bool)
	pendingRows, err := s.store.DB.QueryContext(ctx, `SELECT id, object_key FROM pending_remote_deletes WHERE storage_id = ?`, storageID)
	if err != nil {
		return 0, nil, err
	}
	type pendingRow struct {
		id  int64
		key string
	}
	var pending []pendingRow
	for pendingRows.Next() {
		var item pendingRow
		if err := pendingRows.Scan(&item.id, &item.key); err != nil {
			pendingRows.Close()
			return 0, nil, err
		}
		pending = append(pending, item)
		if item.key != "" {
			pendingKeys[item.key] = true
		}
	}
	if err := pendingRows.Close(); err != nil {
		return 0, nil, err
	}
	keys := make(map[string]bool)
	for _, item := range tracks {
		if item.key != "" {
			keys[item.key] = true
		}
	}
	for key := range pendingKeys {
		keys[key] = true
	}
	ids := make([]string, 0, len(tracks))
	for _, item := range tracks {
		ids = append(ids, item.id)
	}
	held := s.transfers != nil
	settled := false
	processed := make(map[string]bool)
	if held {
		if err := s.transfers.Hold(ctx, ids); err != nil {
			return 0, nil, err
		}
		defer func() {
			if settled {
				return
			}
			cleanupCtx := context.WithoutCancel(ctx)
			for _, id := range ids {
				if processed[id] {
					s.transfers.RemoveTrack(cleanupCtx, id)
				} else {
					s.transfers.Release(cleanupCtx, []string{id})
				}
			}
		}()
	}
	deleted := make(map[string]bool)
	var failures []string
	for key := range keys {
		if strings.HasSuffix(key, "/") {
			opCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
			objects, listErr := client.List(opCtx, key)
			cancel()
			if listErr != nil {
				failures = append(failures, key+"："+listErr.Error())
				continue
			}
			prefixOK := true
			for _, object := range objects {
				opCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
				err := client.Delete(opCtx, object.Key)
				cancel()
				if err != nil && !errors.Is(err, remote.ErrNotFound) {
					failures = append(failures, object.Key+"："+err.Error())
					prefixOK = false
				}
			}
			if prefixOK {
				deleted[key] = true
			}
			continue
		}
		opCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
		err := client.Delete(opCtx, key)
		cancel()
		if err == nil || errors.Is(err, remote.ErrNotFound) {
			deleted[key] = true
		} else {
			failures = append(failures, key+"："+err.Error())
		}
	}
	purged := 0
	for _, item := range tracks {
		if item.key == "" {
			failures = append(failures, item.title+"：无法确定远端对象键，已保留")
			continue
		}
		if !deleted[item.key] {
			continue
		}
		if _, err := s.store.DB.ExecContext(ctx, `UPDATE tracks SET source_sha256 = '', original_path = '',
			original_storage = 'local', original_key = '', original_name = '', original_size_bytes = 0,
			original_kept = 0, remote_synced = 0, remote_state = '', remote_error = '', updated_at = ?
			WHERE id = ?`, time.Now().UnixMilli(), item.id); err != nil {
			return purged, failures, err
		}
		processed[item.id] = true
		purged++
	}
	for _, item := range pending {
		if item.key == "" || deleted[item.key] {
			_, _ = s.store.DB.ExecContext(ctx, `DELETE FROM pending_remote_deletes WHERE id = ?`, item.id)
		}
	}
	if held {
		for _, id := range ids {
			s.transfers.RemoveTrack(context.WithoutCancel(ctx), id)
		}
		settled = true
	}
	return purged, failures, nil
}

func (s *Service) OriginalInfo(ctx context.Context, trackID string) (OriginalInfo, error) {
	track, err := s.catalog.Track(ctx, trackID)
	if err != nil {
		return OriginalInfo{}, err
	}
	cfg, err := settings.Load(ctx, s.store.DB)
	if err != nil {
		return OriginalInfo{}, err
	}
	storageID := track.OriginalStorage
	if storageID == "" {
		storageID = "local"
	}
	info := OriginalInfo{
		TrackID: trackID, OriginalKept: track.OriginalKept, DurationMS: track.DurationMS,
		SizeBytes: track.SizeBytes, OriginalSizeBytes: track.OriginalSizeBytes,
		SourceSHA256: track.SourceSHA256, StorageID: storageID, OriginalName: track.OriginalName,
	}
	if storage, err := findStorage(cfg, storageID); err == nil {
		info.StorageName = storage.Name
		if info.StorageName == "" && storage.Type == "local" {
			info.StorageName = "本机"
		}
	}
	if track.OriginalPath != "" {
		if stat, err := os.Stat(track.OriginalPath); err == nil {
			info.LocalExists = true
			if info.OriginalSizeBytes == 0 {
				info.OriginalSizeBytes = stat.Size()
			}
		}
	}
	if storageID != "local" && track.OriginalKey != "" {
		if storage, err := findStorage(cfg, storageID); err == nil {
			if client, err := remote.New(storage); err == nil {
				statCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
				object, statErr := client.Stat(statCtx, track.OriginalKey)
				cancel()
				if statErr == nil {
					info.RemoteExists = true
					if info.OriginalSizeBytes == 0 {
						info.OriginalSizeBytes = object.Size
					}
				}
			}
		}
	}
	if info.SizeBytes == 0 || (info.OriginalSizeBytes > 0 && info.OriginalSizeBytes != track.OriginalSizeBytes) {
		libraryDir := filepath.Join(s.cfg.DataDir, "library", filepath.FromSlash(track.LibraryPath))
		if info.SizeBytes == 0 {
			info.SizeBytes = directorySize(libraryDir)
		}
		_, _ = s.store.DB.ExecContext(ctx, `UPDATE tracks SET size_bytes = ?, original_size_bytes = ? WHERE id = ?`,
			info.SizeBytes, info.OriginalSizeBytes, trackID)
	}
	return info, nil
}

func (s *Service) OriginalMetadata(ctx context.Context, trackID string) (Metadata, error) {
	track, err := s.catalog.Track(ctx, trackID)
	if err != nil {
		return Metadata{}, err
	}
	path, cleanup, err := s.originalPath(ctx, track)
	if err != nil {
		return Metadata{}, err
	}
	defer cleanup()
	probe, err := probeFileGated(ctx, s, path)
	if err != nil {
		return Metadata{}, err
	}
	return Metadata{Title: probe.Title, Artist: probe.Artist, Album: probe.Album}, nil
}

func (s *Service) originalPath(ctx context.Context, track catalog.Track) (string, func(), error) {
	if !track.OriginalKept {
		return "", func() {}, ErrOriginalUnavailable
	}
	if track.OriginalPath != "" {
		if _, err := os.Stat(track.OriginalPath); err == nil {
			return track.OriginalPath, func() {}, nil
		}
	}
	if track.OriginalStorage == "" || track.OriginalStorage == "local" {
		return "", func() {}, ErrOriginalUnavailable
	}
	if track.OriginalKey == "" {
		return "", func() {}, ErrOriginalUnavailable
	}
	cfg, err := settings.Load(ctx, s.store.DB)
	if err != nil {
		return "", func() {}, err
	}
	storage, err := findStorage(cfg, track.OriginalStorage)
	if err != nil {
		return "", func() {}, err
	}
	client, err := remote.New(storage)
	if err != nil {
		return "", func() {}, err
	}
	opCtx, cancel := context.WithTimeout(ctx, 6*time.Hour)
	body, _, err := client.Get(opCtx, track.OriginalKey)
	if err != nil {
		cancel()
		if errors.Is(err, remote.ErrNotFound) {
			return "", func() {}, fmt.Errorf("%w: 远端原始文件不存在", ErrOriginalUnavailable)
		}
		return "", func() {}, err
	}
	defer func() {
		body.Close()
		cancel()
	}()
	dir := filepath.Join(s.cfg.DataDir, "tmp", "orig")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return "", func() {}, err
	}
	name := filepath.Base(track.OriginalName)
	if name == "" || name == "." {
		name = "original" + filepath.Ext(track.OriginalKey)
	}
	path := filepath.Join(dir, "retranscode-"+catalog.NewID()+"-"+name)
	out, err := os.Create(path)
	if err != nil {
		return "", func() {}, err
	}
	if _, err := io.Copy(out, body); err != nil {
		out.Close()
		os.Remove(path)
		return "", func() {}, err
	}
	if err := out.Close(); err != nil {
		os.Remove(path)
		return "", func() {}, err
	}
	return path, func() { _ = os.Remove(path) }, nil
}

func (s *Service) RetryUploadTrack(ctx context.Context, trackID string) (catalog.Track, error) {
	track, err := s.catalog.Track(ctx, trackID)
	if err != nil {
		return catalog.Track{}, err
	}
	if err := s.ActiveJob(ctx, trackID); err != nil {
		return catalog.Track{}, err
	}
	if s.transfers != nil {
		retried, err := s.transfers.RetryTrack(ctx, trackID)
		if err != nil {
			return catalog.Track{}, err
		}
		if retried {
			return s.catalog.Track(ctx, trackID)
		}
	}
	if track.RemoteSynced && track.OriginalPath == "" {
		return track, nil
	}
	if !track.OriginalKept || track.OriginalStorage == "" || track.OriginalStorage == "local" || track.OriginalPath == "" {
		return catalog.Track{}, ErrOriginalUnavailable
	}
	if _, err := os.Stat(track.OriginalPath); err != nil {
		return catalog.Track{}, ErrOriginalUnavailable
	}
	if s.transfers == nil {
		return catalog.Track{}, errors.New("remote transfer queue is not available")
	}
	if _, err := s.transfers.EnqueueUpload(ctx, transfer.UploadRequest{
		TrackID:       trackID,
		TargetStorage: track.OriginalStorage,
		SourcePath:    track.OriginalPath,
	}); err != nil {
		return catalog.Track{}, err
	}
	return s.catalog.Track(ctx, trackID)
}

func (s *Service) RetryUploadJob(ctx context.Context, jobID string) (catalog.Track, error) {
	var trackID string
	if err := s.store.DB.QueryRowContext(ctx, `SELECT COALESCE(track_id, '') FROM import_jobs WHERE id = ?`, jobID).Scan(&trackID); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return catalog.Track{}, catalog.ErrNotFound
		}
		return catalog.Track{}, err
	}
	if trackID == "" {
		return catalog.Track{}, ErrOriginalUnavailable
	}
	return s.RetryUploadTrack(ctx, trackID)
}

func (s *Service) deleteRemoteStorageKey(ctx context.Context, storageID, key string) error {
	if storageID == "" || storageID == "local" || key == "" {
		return nil
	}
	cfg, err := settings.Load(ctx, s.store.DB)
	if err != nil {
		return err
	}
	storage, err := findStorage(cfg, storageID)
	if err != nil {
		return err
	}
	client, err := remote.New(storage)
	if err != nil {
		return err
	}
	opCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
	defer cancel()
	return client.Delete(opCtx, key)
}

func (s *Service) recordPendingRemoteDelete(ctx context.Context, trackID, title, storageID, key, message string) {
	now := time.Now().UnixMilli()
	_, _ = s.store.DB.ExecContext(ctx, `INSERT INTO pending_remote_deletes
		(track_id, title, storage_id, object_key, last_error, created_at, updated_at)
		VALUES (?, ?, ?, ?, ?, ?, ?)`, trackID, title, storageID, key, truncateError(errors.New(message)), now, now)
}

func (s *Service) staging(ctx context.Context, token, trackID string) (stagingRecord, error) {
	var record stagingRecord
	err := s.store.DB.QueryRowContext(ctx, `SELECT token, track_id, path, original_name, sha256, size_bytes, metadata_json, created_at
		FROM originals_staging WHERE token = ? AND track_id = ?`, token, trackID).
		Scan(&record.Token, &record.TrackID, &record.Path, &record.OriginalName, &record.SHA256, &record.SizeBytes, &record.MetadataJSON, &record.CreatedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return stagingRecord{}, catalog.ErrNotFound
	}
	return record, err
}

func findStorage(cfg settings.Settings, id string) (settings.Storage, error) {
	for _, storage := range cfg.Storages {
		if storage.ID == id {
			return storage, nil
		}
	}
	return settings.Storage{}, fmt.Errorf("%w: %s", ErrOriginalUnavailable, id)
}

func directorySize(root string) int64 {
	var total int64
	_ = filepath.WalkDir(root, func(path string, entry os.DirEntry, err error) error {
		if err != nil || entry.IsDir() {
			return nil
		}
		if info, err := entry.Info(); err == nil {
			total += info.Size()
		}
		return nil
	})
	return total
}
