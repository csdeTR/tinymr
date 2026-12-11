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

func (s *Service) PrepareOriginal(ctx context.Context, trackID string, src io.Reader, originalName string) (OriginalPreparation, error) {
	if _, err := s.catalog.Track(ctx, trackID); err != nil {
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
	path := filepath.Join(dir, token+ext)
	out, err := os.Create(path)
	if err != nil {
		return OriginalPreparation{}, err
	}
	hash := sha256.New()
	size, err := io.Copy(io.MultiWriter(out, hash), src)
	if err != nil {
		out.Close()
		os.Remove(path)
		return OriginalPreparation{}, err
	}
	if err := out.Sync(); err != nil {
		out.Close()
		os.Remove(path)
		return OriginalPreparation{}, err
	}
	if err := out.Close(); err != nil {
		os.Remove(path)
		return OriginalPreparation{}, err
	}
	probe, err := probeFile(ctx, s.cfg.FFprobe, path)
	if err != nil {
		os.Remove(path)
		return OriginalPreparation{}, err
	}
	meta := Metadata{Title: probe.Title, Artist: probe.Artist, Album: probe.Album}
	metadataJSON, _ := json.Marshal(meta)
	now := time.Now().UnixMilli()
	if _, err := s.store.DB.ExecContext(ctx, `INSERT INTO originals_staging
		(token, track_id, path, original_name, sha256, size_bytes, metadata_json, created_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?)`,
		token, trackID, path, originalName, hex.EncodeToString(hash.Sum(nil)), size, string(metadataJSON), now); err != nil {
		os.Remove(path)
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
	updated := track
	updated.SourceSHA256 = staging.SHA256
	updated.OriginalSizeBytes = staging.SizeBytes
	updated.OriginalName = staging.OriginalName
	updated.OriginalKept = true
	updated.OriginalStorage = storageID
	if storage.Type == "local" {
		target := filepath.Join(s.cfg.DataDir, "originals", trackID, "original"+ext)
		if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
			return catalog.Track{}, err
		}
		backup := ""
		if _, err := os.Stat(target); err == nil {
			backup = filepath.Join(s.cfg.DataDir, "tmp", "orig-backup-"+catalog.NewID())
			if err := os.Rename(target, backup); err != nil {
				return catalog.Track{}, err
			}
		}
		if err := os.Rename(staging.Path, target); err != nil {
			if backup != "" {
				_ = os.Rename(backup, target)
			}
			return catalog.Track{}, err
		}
		updated.OriginalPath = target
		updated.OriginalKey = ""
		updated.RemoteSynced = false
		if err := s.catalog.UpdateOriginal(ctx, updated); err != nil {
			_ = os.Remove(target)
			if backup != "" {
				_ = os.Rename(backup, target)
			}
			return catalog.Track{}, err
		}
		if backup != "" {
			_ = os.Remove(backup)
		}
	} else {
		file, err := os.Open(staging.Path)
		if err != nil {
			return catalog.Track{}, err
		}
		key := "originals/" + trackID + "/original" + ext
		client, err := remote.New(storage)
		if err != nil {
			file.Close()
			return catalog.Track{}, err
		}
		err = client.Put(ctx, key, file, staging.SizeBytes, contentTypeForName(key))
		file.Close()
		if err != nil {
			return catalog.Track{}, err
		}
		updated.OriginalPath = ""
		updated.OriginalKey = key
		updated.RemoteSynced = true
		if err := s.catalog.UpdateOriginal(ctx, updated); err != nil {
			_ = client.Delete(context.WithoutCancel(ctx), key)
			return catalog.Track{}, err
		}
	}
	_, _ = s.store.DB.ExecContext(ctx, `DELETE FROM originals_staging WHERE token = ?`, token)
	_ = os.Remove(staging.Path)
	if track.OriginalPath != "" && track.OriginalPath != updated.OriginalPath {
		_ = os.Remove(track.OriginalPath)
	}
	if track.OriginalStorage != "" && track.OriginalStorage != "local" && track.OriginalKey != "" &&
		(track.OriginalStorage != storageID || track.OriginalKey != updated.OriginalKey) {
		if oldStorage, err := findStorage(cfg, track.OriginalStorage); err == nil && oldStorage.Type != "local" {
			if client, err := remote.New(oldStorage); err == nil {
				_ = client.Delete(context.WithoutCancel(ctx), track.OriginalKey)
			}
		}
	}
	return s.catalog.Track(ctx, trackID)
}

func (s *Service) RemoveOriginal(ctx context.Context, trackID string) error {
	track, err := s.catalog.Track(ctx, trackID)
	if err != nil {
		return err
	}
	if track.OriginalStorage != "" && track.OriginalStorage != "local" && track.OriginalKey != "" {
		cfg, err := settings.Load(ctx, s.store.DB)
		if err != nil {
			return err
		}
		storage, err := findStorage(cfg, track.OriginalStorage)
		if err != nil {
			return err
		}
		client, err := remote.New(storage)
		if err != nil {
			return err
		}
		if err := client.Delete(ctx, track.OriginalKey); err != nil {
			return fmt.Errorf("remove remote original: %w", err)
		}
	}
	if track.OriginalPath != "" {
		if err := os.Remove(track.OriginalPath); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
		_ = os.Remove(filepath.Dir(track.OriginalPath))
	}
	track.SourceSHA256 = ""
	track.OriginalPath = ""
	track.OriginalStorage = "local"
	track.OriginalKey = ""
	track.OriginalName = ""
	track.OriginalSizeBytes = 0
	track.OriginalKept = false
	track.RemoteSynced = false
	return s.catalog.UpdateOriginal(ctx, track)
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
				if object, err := client.Stat(ctx, track.OriginalKey); err == nil {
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
	probe, err := probeFile(ctx, s.cfg.FFprobe, path)
	if err != nil {
		return Metadata{}, err
	}
	return Metadata{Title: probe.Title, Artist: probe.Artist, Album: probe.Album}, nil
}

func (s *Service) originalPath(ctx context.Context, track catalog.Track) (string, func(), error) {
	if !track.OriginalKept {
		return "", func() {}, ErrOriginalUnavailable
	}
	if track.OriginalStorage == "" || track.OriginalStorage == "local" {
		if track.OriginalPath == "" {
			return "", func() {}, ErrOriginalUnavailable
		}
		if _, err := os.Stat(track.OriginalPath); err != nil {
			return "", func() {}, ErrOriginalUnavailable
		}
		return track.OriginalPath, func() {}, nil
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
	body, _, err := client.Get(ctx, track.OriginalKey)
	if err != nil {
		return "", func() {}, err
	}
	defer body.Close()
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
	if track.RemoteSynced && track.OriginalPath == "" {
		return track, nil
	}
	if !track.OriginalKept || track.OriginalStorage == "" || track.OriginalStorage == "local" || track.OriginalPath == "" {
		return catalog.Track{}, ErrOriginalUnavailable
	}
	if _, err := os.Stat(track.OriginalPath); err != nil {
		return catalog.Track{}, ErrOriginalUnavailable
	}
	originalName := track.OriginalName
	if originalName == "" {
		originalName = track.Title + filepath.Ext(track.OriginalPath)
	}
	_ = s.catalog.SetRemoteState(ctx, trackID, "uploading", "")
	_, _ = s.store.DB.ExecContext(ctx, `UPDATE import_jobs SET remote_state = ?, remote_error = '', updated_at = ?
		WHERE track_id = ?`, "uploading", time.Now().UnixMilli(), trackID)
	key, err := s.uploadOriginalFile(ctx, track.OriginalStorage, trackID, track.OriginalPath, originalName)
	if err != nil {
		message := truncateError(err)
		_ = s.catalog.SetRemoteState(ctx, trackID, "failed", message)
		_, _ = s.store.DB.ExecContext(ctx, `UPDATE import_jobs SET remote_state = ?, remote_error = ?, updated_at = ?
			WHERE track_id = ?`, "failed", message, time.Now().UnixMilli(), trackID)
		return catalog.Track{}, err
	}
	localPath := track.OriginalPath
	track.OriginalPath = ""
	track.OriginalKey = key
	track.RemoteSynced = true
	track.RemoteState = "done"
	track.RemoteError = ""
	if err := s.catalog.UpdateOriginal(ctx, track); err != nil {
		s.deleteRemoteKey(context.WithoutCancel(ctx), track.OriginalStorage, key)
		message := truncateError(err)
		_ = s.catalog.SetRemoteState(ctx, trackID, "failed", message)
		return catalog.Track{}, err
	}
	_ = s.catalog.SetRemoteState(ctx, trackID, "done", "")
	_, _ = s.store.DB.ExecContext(ctx, `UPDATE import_jobs SET remote_state = ?, remote_error = '',
		remote_key = ?, remote_storage = ?, updated_at = ? WHERE track_id = ?`,
		"done", key, track.OriginalStorage, time.Now().UnixMilli(), trackID)
	_ = os.Remove(localPath)
	_ = os.Remove(filepath.Dir(localPath))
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

func (s *Service) uploadOriginalFile(ctx context.Context, storageID, trackID, path, originalName string) (string, error) {
	cfg, err := settings.Load(ctx, s.store.DB)
	if err != nil {
		return "", err
	}
	storage, err := findStorage(cfg, storageID)
	if err != nil {
		return "", err
	}
	client, err := remote.New(storage)
	if err != nil {
		return "", err
	}
	file, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil {
		return "", err
	}
	ext := strings.ToLower(filepath.Ext(originalName))
	key := "originals/" + trackID + "/original" + ext
	if err := client.Put(ctx, key, file, info.Size(), contentTypeForName(key)); err != nil {
		return "", err
	}
	return key, nil
}

func (s *Service) deleteRemoteKey(ctx context.Context, storageID, key string) {
	if storageID == "" || storageID == "local" || key == "" {
		return
	}
	cfg, err := settings.Load(ctx, s.store.DB)
	if err != nil {
		return
	}
	storage, err := findStorage(cfg, storageID)
	if err != nil {
		return
	}
	if client, err := remote.New(storage); err == nil {
		_ = client.Delete(ctx, key)
	}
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

func contentTypeForName(name string) string {
	switch strings.ToLower(filepath.Ext(name)) {
	case ".mp3":
		return "audio/mpeg"
	case ".flac":
		return "audio/flac"
	case ".ogg", ".opus":
		return "audio/ogg"
	case ".wav":
		return "audio/wav"
	case ".m4a", ".mp4", ".aac":
		return "audio/mp4"
	default:
		return "application/octet-stream"
	}
}
