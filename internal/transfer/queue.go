package transfer

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/csdeTR/tinymr/internal/catalog"
	"github.com/csdeTR/tinymr/internal/lowmem"
	"github.com/csdeTR/tinymr/internal/remote"
	"github.com/csdeTR/tinymr/internal/settings"
	"github.com/csdeTR/tinymr/internal/store"
)

const (
	DefaultWorkers     = 2
	DefaultMaxAttempts = 5
	DefaultBackoffBase = 30 * time.Second
	holdTimeout        = 30 * time.Second
	stopTimeout        = 10 * time.Second
)

type Config struct {
	DataDir     string
	Store       *store.Store
	Catalog     *catalog.Catalog
	Workers     int
	MaxAttempts int
	BackoffBase time.Duration
	NewRemote   func(settings.Storage) (remote.Client, error)
	Gate        *lowmem.Gate
	LowMemory   bool
}

type Queue struct {
	cfg    Config
	notify chan struct{}

	lifeMu sync.Mutex
	cancel context.CancelFunc
	done   chan struct{}

	runMu   sync.Mutex
	running map[string]context.CancelFunc
}

func New(cfg Config) *Queue {
	if cfg.Workers <= 0 {
		cfg.Workers = DefaultWorkers
	}
	if cfg.MaxAttempts <= 0 {
		cfg.MaxAttempts = DefaultMaxAttempts
	}
	if cfg.BackoffBase <= 0 {
		cfg.BackoffBase = DefaultBackoffBase
	}
	if cfg.NewRemote == nil {
		cfg.NewRemote = remote.New
	}
	return &Queue{
		cfg:     cfg,
		notify:  make(chan struct{}, 1),
		running: make(map[string]context.CancelFunc),
	}
}

func (q *Queue) Start(ctx context.Context) error {
	q.lifeMu.Lock()
	if q.cancel != nil {
		q.lifeMu.Unlock()
		return nil
	}
	runCtx, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	q.cancel = cancel
	q.done = done
	q.lifeMu.Unlock()

	if err := q.recover(runCtx); err != nil {
		cancel()
		q.lifeMu.Lock()
		q.cancel = nil
		q.done = nil
		q.lifeMu.Unlock()
		return err
	}

	var wg sync.WaitGroup
	wg.Add(q.cfg.Workers)
	for i := 0; i < q.cfg.Workers; i++ {
		go func() {
			defer wg.Done()
			q.loop(runCtx)
		}()
	}
	go func() {
		wg.Wait()
		close(done)
	}()
	q.Notify()
	return nil
}

func (q *Queue) Stop() {
	q.lifeMu.Lock()
	cancel := q.cancel
	done := q.done
	q.cancel = nil
	q.done = nil
	q.lifeMu.Unlock()
	if cancel != nil {
		cancel()
	}
	if done != nil {
		select {
		case <-done:
		case <-time.After(stopTimeout):
		}
	}
}

func (q *Queue) Running() bool {
	q.lifeMu.Lock()
	defer q.lifeMu.Unlock()
	return q.cancel != nil
}

func (q *Queue) RetireStorage(ctx context.Context, source, target string) error {
	_, err := q.cfg.Store.DB.ExecContext(ctx, `INSERT INTO storage_retirements (storage_id, target_id, created_at)
		VALUES (?, ?, ?) ON CONFLICT(storage_id) DO UPDATE SET target_id = excluded.target_id, created_at = excluded.created_at`,
		source, target, time.Now().UnixMilli())
	return err
}

func (q *Queue) finalizeRetirement(ctx context.Context, source string) {
	if source == "" {
		return
	}
	var target string
	if err := q.cfg.Store.DB.QueryRowContext(ctx, `SELECT target_id FROM storage_retirements WHERE storage_id = ?`, source).Scan(&target); err != nil {
		return
	}
	var unfinished, tracks, pendingDeletes int
	if err := q.cfg.Store.DB.QueryRowContext(ctx, `SELECT COUNT(*) FROM original_transfers
		WHERE (source_storage = ? OR target_storage = ?) AND state IN ('pending', 'running', 'failed')`, source, source).Scan(&unfinished); err != nil {
		return
	}
	if unfinished > 0 {
		return
	}
	if err := q.cfg.Store.DB.QueryRowContext(ctx, `SELECT COUNT(*) FROM pending_remote_deletes WHERE storage_id = ?`, source).Scan(&pendingDeletes); err != nil || pendingDeletes > 0 {
		return
	}
	if err := q.cfg.Store.DB.QueryRowContext(ctx, `SELECT COUNT(*) FROM tracks WHERE original_storage = ? AND original_kept = 1`, source).Scan(&tracks); err != nil || tracks > 0 {
		return
	}
	cfg, err := settings.Load(ctx, q.cfg.Store.DB)
	if err != nil {
		return
	}
	out := make([]settings.Storage, 0, len(cfg.Storages))
	for _, storage := range cfg.Storages {
		if storage.ID != source {
			out = append(out, storage)
		}
	}
	if len(out) == len(cfg.Storages) {
		_, _ = q.cfg.Store.DB.ExecContext(ctx, `DELETE FROM storage_retirements WHERE storage_id = ?`, source)
		return
	}
	cfg.Storages = out
	if cfg.KeepOriginalStorage == source {
		cfg.KeepOriginalStorage = "local"
	}
	if err := settings.Save(ctx, q.cfg.Store.DB, cfg); err != nil {
		return
	}
	_, _ = q.cfg.Store.DB.ExecContext(ctx, `DELETE FROM storage_retirements WHERE storage_id = ?`, source)
}

func (q *Queue) Remove(ctx context.Context, ids []int64) (int, error) {
	if len(ids) == 0 {
		return 0, nil
	}
	args := make([]any, 0, len(ids))
	for _, id := range ids {
		args = append(args, id)
	}
	rows, err := q.cfg.Store.DB.QueryContext(ctx, `SELECT track_id, state FROM original_transfers WHERE id IN (`+placeholders(len(ids))+`)`, args...)
	if err != nil {
		return 0, err
	}
	var trackIDs []string
	var resetIDs []string
	for rows.Next() {
		var trackID, state string
		if err := rows.Scan(&trackID, &state); err != nil {
			rows.Close()
			return 0, err
		}
		trackIDs = append(trackIDs, trackID)
		if state != string(StateDone) {
			resetIDs = append(resetIDs, trackID)
		}
	}
	if err := rows.Close(); err != nil {
		return 0, err
	}
	if err := q.Hold(ctx, trackIDs); err != nil {
		return 0, err
	}
	tx, err := q.cfg.Store.DB.BeginTx(ctx, nil)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()
	if len(resetIDs) > 0 {
		if _, err := tx.ExecContext(ctx, `UPDATE tracks SET remote_state = '', remote_error = '', updated_at = ?
			WHERE id IN (`+placeholders(len(resetIDs))+`)`, append([]any{time.Now().UnixMilli()}, stringArgs(resetIDs)...)...); err != nil {
			return 0, err
		}
	}
	res, err := tx.ExecContext(ctx, `DELETE FROM original_transfers WHERE id IN (`+placeholders(len(ids))+`)`, args...)
	if err != nil {
		return 0, err
	}
	if err := tx.Commit(); err != nil {
		return 0, err
	}
	affected, _ := res.RowsAffected()
	return int(affected), nil
}

func (q *Queue) Notify() {
	select {
	case q.notify <- struct{}{}:
	default:
	}
}

func (q *Queue) recover(ctx context.Context) error {
	now := time.Now().UnixMilli()
	if _, err := q.cfg.Store.DB.ExecContext(ctx, `UPDATE original_transfers
		SET state = 'pending', next_attempt_at = 0, started_at = 0,
			cancel_requested = 0, transferred_bytes = 0, updated_at = ?
		WHERE state = 'running'`, now); err != nil {
		return err
	}
	if _, err := q.cfg.Store.DB.ExecContext(ctx, `UPDATE original_transfers
		SET cancel_requested = 0 WHERE state = 'pending'`); err != nil {
		return err
	}
	tmp := filepath.Join(q.cfg.DataDir, "tmp", "transfers")
	_ = os.RemoveAll(tmp)
	return os.MkdirAll(tmp, 0o755)
}

func (q *Queue) EnqueueUpload(ctx context.Context, req UploadRequest) (bool, error) {
	_, queued, err := q.EnqueueUploadWithID(ctx, req)
	return queued, err
}

func (q *Queue) EnqueueUploadWithID(ctx context.Context, req UploadRequest) (int64, bool, error) {
	cfg, err := settings.Load(ctx, q.cfg.Store.DB)
	if err != nil {
		return 0, false, err
	}
	return q.enqueueUpload(ctx, cfg, req)
}

func (q *Queue) enqueueUpload(ctx context.Context, cfg settings.Settings, req UploadRequest) (int64, bool, error) {
	target, err := findStorage(cfg, req.TargetStorage)
	if err != nil {
		return 0, false, err
	}
	if target.Type == "local" {
		return 0, false, errors.New("target storage must be remote")
	}
	track, err := q.cfg.Catalog.Track(ctx, req.TrackID)
	if err != nil {
		return 0, false, err
	}
	sourcePath := strings.TrimSpace(req.SourcePath)
	if sourcePath == "" {
		sourcePath = track.OriginalPath
	}
	if sourcePath == "" {
		return 0, false, errors.New("source file is not available")
	}
	info, err := os.Stat(sourcePath)
	if err != nil {
		return 0, false, err
	}
	key := strings.TrimSpace(req.TargetKey)
	if key == "" {
		name := track.OriginalName
		if name == "" {
			name = filepath.Base(sourcePath)
		}
		key = objectKey(track.ID, name)
	}
	now := time.Now().UnixMilli()
	var id int64
	err = q.cfg.Store.DB.QueryRowContext(ctx, `INSERT INTO original_transfers
		(track_id, kind, source_storage, source_key, source_path, source_sha256, target_storage, target_key,
		 state, attempts, next_attempt_at, size_bytes, transferred_bytes, last_error, cleanup_storage, cleanup_key,
		 cancel_requested, started_at, created_at, updated_at)
		VALUES (?, 'upload', '', '', ?, ?, ?, ?, 'pending', 0, 0, ?, 0, '', ?, ?, 0, 0, ?, ?)
		ON CONFLICT(track_id) DO UPDATE SET
			kind = 'upload', source_storage = '', source_key = '', source_path = excluded.source_path,
			source_sha256 = excluded.source_sha256, target_storage = excluded.target_storage,
			target_key = excluded.target_key, state = 'pending', attempts = 0, next_attempt_at = 0,
			size_bytes = excluded.size_bytes, transferred_bytes = 0, last_error = '',
			cleanup_storage = excluded.cleanup_storage, cleanup_key = excluded.cleanup_key,
			cancel_requested = 0, started_at = 0, updated_at = excluded.updated_at
		WHERE original_transfers.state <> 'running'
		RETURNING id`,
		track.ID, sourcePath, track.SourceSHA256, req.TargetStorage, key, info.Size(),
		req.CleanupStorage, req.CleanupKey, now, now).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, false, nil
	}
	if err != nil {
		return 0, false, err
	}
	if _, err := q.cfg.Store.DB.ExecContext(ctx, `UPDATE tracks SET remote_state = 'pending', remote_error = '', updated_at = ? WHERE id = ?`, now, track.ID); err != nil {
		return 0, false, err
	}
	q.Notify()
	return id, true, nil
}

func (q *Queue) EnqueueMigration(ctx context.Context, req MigrationRequest) (bool, error) {
	cfg, err := settings.Load(ctx, q.cfg.Store.DB)
	if err != nil {
		return false, err
	}
	return q.enqueueMigration(ctx, cfg, req)
}

func (q *Queue) enqueueMigration(ctx context.Context, cfg settings.Settings, req MigrationRequest) (bool, error) {
	source, err := findStorage(cfg, req.SourceStorage)
	if err != nil {
		return false, err
	}
	target, err := findStorage(cfg, req.TargetStorage)
	if err != nil {
		return false, err
	}
	if source.Type == "local" || target.Type == "local" {
		return false, errors.New("migration requires remote storages")
	}
	if source.ID == target.ID {
		return false, errors.New("source and target storage must differ")
	}
	track, err := q.cfg.Catalog.Track(ctx, req.TrackID)
	if err != nil {
		return false, err
	}
	sourceKey := strings.TrimSpace(req.SourceKey)
	if sourceKey == "" {
		sourceKey = track.OriginalKey
	}
	if sourceKey == "" {
		return false, errors.New("source object key is not available")
	}
	key := strings.TrimSpace(req.TargetKey)
	if key == "" {
		key = sourceKey
	}
	now := time.Now().UnixMilli()
	var id int64
	err = q.cfg.Store.DB.QueryRowContext(ctx, `INSERT INTO original_transfers
		(track_id, kind, source_storage, source_key, source_path, source_sha256, target_storage, target_key,
		 state, attempts, next_attempt_at, size_bytes, transferred_bytes, last_error, cleanup_storage, cleanup_key,
		 cancel_requested, started_at, created_at, updated_at)
		VALUES (?, 'migrate', ?, ?, '', ?, ?, ?, 'pending', 0, 0, ?, 0, '', ?, ?, 0, 0, ?, ?)
		ON CONFLICT(track_id) DO UPDATE SET
			kind = 'migrate', source_storage = excluded.source_storage, source_key = excluded.source_key,
			source_path = '', source_sha256 = excluded.source_sha256, target_storage = excluded.target_storage,
			target_key = excluded.target_key, state = 'pending', attempts = 0, next_attempt_at = 0,
			size_bytes = excluded.size_bytes, transferred_bytes = 0, last_error = '',
			cleanup_storage = excluded.cleanup_storage, cleanup_key = excluded.cleanup_key,
			cancel_requested = 0, started_at = 0, updated_at = excluded.updated_at
		WHERE original_transfers.state <> 'running'
		RETURNING id`,
		track.ID, source.ID, sourceKey, track.SourceSHA256, target.ID, key, track.OriginalSizeBytes,
		source.ID, sourceKey, now, now).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if _, err := q.cfg.Store.DB.ExecContext(ctx, `UPDATE tracks SET remote_state = 'pending', remote_error = '', updated_at = ? WHERE id = ?`, now, track.ID); err != nil {
		return false, err
	}
	q.Notify()
	return true, nil
}

func (q *Queue) EnqueueMove(ctx context.Context, req MoveRequest) (bool, error) {
	cfg, err := settings.Load(ctx, q.cfg.Store.DB)
	if err != nil {
		return false, err
	}
	return q.enqueueMove(ctx, cfg, req)
}

func (q *Queue) EnqueueMoveAll(ctx context.Context, sourceStorage, targetStorage string) (EnqueueResult, error) {
	cfg, err := settings.Load(ctx, q.cfg.Store.DB)
	if err != nil {
		return EnqueueResult{}, err
	}
	source, err := findStorage(cfg, sourceStorage)
	if err != nil {
		return EnqueueResult{}, err
	}
	if _, err := findStorage(cfg, targetStorage); err != nil {
		return EnqueueResult{}, err
	}
	if source.ID == targetStorage {
		return EnqueueResult{}, errors.New("source and target storage must differ")
	}
	tracks, err := q.cfg.Catalog.AllTracks(ctx)
	if err != nil {
		return EnqueueResult{}, err
	}
	result := EnqueueResult{SkipReasons: make(map[string]int)}
	for _, track := range tracks {
		stored := track.OriginalStorage
		if stored == "" {
			stored = "local"
		}
		if stored != source.ID {
			result.skip(SkipNotOnSource)
			continue
		}
		if !track.OriginalKept {
			result.skip(SkipNoOriginal)
			continue
		}
		ok, err := q.enqueueMove(ctx, cfg, MoveRequest{TrackID: track.ID, TargetStorage: targetStorage})
		if err != nil {
			if errors.Is(err, ErrJobActive) {
				result.skip(SkipTrackBusy)
			} else {
				result.skip(SkipQueueError)
			}
			continue
		}
		if ok {
			result.Queued++
		} else {
			result.skip(SkipAlreadyQueued)
		}
	}
	return result, nil
}

func (q *Queue) Active(ctx context.Context, trackID string) (bool, error) {
	var count int
	err := q.cfg.Store.DB.QueryRowContext(ctx, `SELECT COUNT(*) FROM original_transfers
		WHERE track_id = ? AND state IN ('pending', 'running')`, trackID).Scan(&count)
	return count > 0, err
}

func (q *Queue) transcodeActive(ctx context.Context, trackID string) error {
	var count int
	if err := q.cfg.Store.DB.QueryRowContext(ctx, `SELECT COUNT(*) FROM import_jobs
		WHERE track_id = ? AND status IN ('pending', 'paused', 'probing', 'transcoding')`, trackID).Scan(&count); err != nil {
		return err
	}
	if count > 0 {
		return ErrJobActive
	}
	return nil
}

func (q *Queue) enqueueMove(ctx context.Context, cfg settings.Settings, req MoveRequest) (bool, error) {
	target, err := findStorage(cfg, req.TargetStorage)
	if err != nil {
		return false, err
	}
	track, err := q.cfg.Catalog.Track(ctx, req.TrackID)
	if err != nil {
		return false, err
	}
	if err := q.transcodeActive(ctx, track.ID); err != nil {
		return false, err
	}
	if !track.OriginalKept {
		return false, errors.New("original file is not available")
	}
	sourceID := track.OriginalStorage
	if sourceID == "" {
		sourceID = "local"
	}
	if sourceID == target.ID {
		return false, errors.New("source and target storage are the same")
	}
	source, err := findStorage(cfg, sourceID)
	if err != nil {
		return false, err
	}
	var sourceKey, sourcePath, ext string
	var sourceSize int64
	if source.Type == "local" {
		sourcePath = strings.TrimSpace(track.OriginalPath)
		if sourcePath == "" {
			return false, errors.New("source file is not available")
		}
		info, err := os.Stat(sourcePath)
		if err != nil {
			return false, err
		}
		sourceSize = info.Size()
		ext = strings.ToLower(filepath.Ext(sourcePath))
	} else {
		sourceKey = strings.TrimSpace(track.OriginalKey)
		if sourceKey == "" {
			return false, errors.New("source object key is not available")
		}
		sourceSize = track.OriginalSizeBytes
		ext = strings.ToLower(path.Ext(sourceKey))
		if ext == "" {
			ext = strings.ToLower(filepath.Ext(track.OriginalName))
		}
	}
	targetKey := ""
	if target.Type == "local" {
		if source.Type == "local" {
			return false, errors.New("source and target storage are the same")
		}
		targetKey = "originals/" + track.ID + "/original" + ext
	} else if source.Type == "local" {
		targetKey = objectKey(track.ID, track.OriginalName)
		if targetKey == "originals/"+track.ID+"/original" {
			targetKey += ext
		}
	} else {
		targetKey = sourceKey
	}
	cleanupStorage, cleanupKey := "", ""
	if source.Type != "local" {
		cleanupStorage, cleanupKey = source.ID, sourceKey
	}
	now := time.Now().UnixMilli()
	var id int64
	err = q.cfg.Store.DB.QueryRowContext(ctx, `INSERT INTO original_transfers
		(track_id, kind, source_storage, source_key, source_path, source_sha256, target_storage, target_key,
		 state, attempts, next_attempt_at, size_bytes, transferred_bytes, last_error, cleanup_storage, cleanup_key,
		 cancel_requested, started_at, created_at, updated_at)
		VALUES (?, 'move', ?, ?, ?, ?, ?, ?, 'pending', 0, 0, ?, 0, '', ?, ?, 0, 0, ?, ?)
		ON CONFLICT(track_id) DO UPDATE SET
			kind = 'move', source_storage = excluded.source_storage, source_key = excluded.source_key,
			source_path = excluded.source_path, source_sha256 = excluded.source_sha256,
			target_storage = excluded.target_storage, target_key = excluded.target_key,
			state = 'pending', attempts = 0, next_attempt_at = 0, size_bytes = excluded.size_bytes,
			transferred_bytes = 0, last_error = '', cleanup_storage = excluded.cleanup_storage,
			cleanup_key = excluded.cleanup_key, cancel_requested = 0, started_at = 0, updated_at = excluded.updated_at
		WHERE original_transfers.state <> 'running'
		RETURNING id`,
		track.ID, source.ID, sourceKey, sourcePath, track.SourceSHA256, target.ID, targetKey,
		sourceSize, cleanupStorage, cleanupKey, now, now).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	remoteState := ""
	if target.Type != "local" {
		remoteState = "pending"
	}
	if _, err := q.cfg.Store.DB.ExecContext(ctx, `UPDATE tracks SET remote_state = ?, remote_error = '', updated_at = ? WHERE id = ?`, remoteState, now, track.ID); err != nil {
		return false, err
	}
	q.Notify()
	return true, nil
}

func (q *Queue) EnqueueSyncAll(ctx context.Context, targetStorage string) (EnqueueResult, error) {
	cfg, err := settings.Load(ctx, q.cfg.Store.DB)
	if err != nil {
		return EnqueueResult{}, err
	}
	target, err := findStorage(cfg, targetStorage)
	if err != nil {
		return EnqueueResult{}, err
	}
	if target.Type == "local" {
		return EnqueueResult{}, errors.New("target storage must be remote")
	}
	tracks, err := q.cfg.Catalog.AllTracks(ctx)
	if err != nil {
		return EnqueueResult{}, err
	}
	result := EnqueueResult{SkipReasons: make(map[string]int)}
	for _, track := range tracks {
		if track.RemoteSynced && track.OriginalStorage == target.ID {
			result.skip(SkipAlreadyOnTarget)
			continue
		}
		if !track.OriginalKept || track.OriginalPath == "" {
			result.skip(SkipNoLocalOriginal)
			continue
		}
		req := UploadRequest{TrackID: track.ID, TargetStorage: target.ID}
		if track.OriginalStorage != "" && track.OriginalStorage != "local" && track.OriginalKey != "" {
			req.CleanupStorage = track.OriginalStorage
			req.CleanupKey = track.OriginalKey
		}
		_, ok, err := q.enqueueUpload(ctx, cfg, req)
		if err != nil {
			result.skip(SkipQueueError)
			continue
		}
		if ok {
			result.Queued++
		} else {
			result.skip(SkipAlreadyQueued)
		}
	}
	return result, nil
}

func (q *Queue) EnqueueMigrateAll(ctx context.Context, sourceStorage, targetStorage string) (EnqueueResult, error) {
	cfg, err := settings.Load(ctx, q.cfg.Store.DB)
	if err != nil {
		return EnqueueResult{}, err
	}
	if sourceStorage == targetStorage {
		return EnqueueResult{}, errors.New("source and target storage must differ")
	}
	source, err := findStorage(cfg, sourceStorage)
	if err != nil {
		return EnqueueResult{}, err
	}
	target, err := findStorage(cfg, targetStorage)
	if err != nil {
		return EnqueueResult{}, err
	}
	if source.Type == "local" || target.Type == "local" {
		return EnqueueResult{}, errors.New("migration requires remote storages")
	}
	tracks, err := q.cfg.Catalog.AllTracks(ctx)
	if err != nil {
		return EnqueueResult{}, err
	}
	result := EnqueueResult{SkipReasons: make(map[string]int)}
	for _, track := range tracks {
		if track.OriginalStorage != source.ID || !track.RemoteSynced || track.OriginalKey == "" {
			result.skip(SkipNotOnSource)
			continue
		}
		ok, err := q.enqueueMigration(ctx, cfg, MigrationRequest{
			TrackID: track.ID, SourceStorage: source.ID, SourceKey: track.OriginalKey, TargetStorage: target.ID,
		})
		if err != nil {
			result.skip(SkipQueueError)
			continue
		}
		if ok {
			result.Queued++
		} else {
			result.skip(SkipAlreadyQueued)
		}
	}
	return result, nil
}

func (r *EnqueueResult) skip(reason string) {
	r.Skipped++
	if r.SkipReasons == nil {
		r.SkipReasons = make(map[string]int)
	}
	r.SkipReasons[reason]++
}

func (q *Queue) Status(ctx context.Context, storageID string) (Summary, error) {
	return q.status(ctx, `WHERE tr.target_storage = ? OR tr.source_storage = ?`, storageID, storageID)
}

func (q *Queue) StatusAll(ctx context.Context) (Summary, error) {
	return q.status(ctx, "")
}

func (q *Queue) status(ctx context.Context, where string, args ...any) (Summary, error) {
	query := `SELECT tr.id, tr.track_id, COALESCE(t.title, ''), tr.kind,
		tr.source_storage, tr.source_key, tr.source_path, tr.source_sha256, tr.target_storage, tr.target_key,
		tr.state, tr.attempts, tr.next_attempt_at, tr.size_bytes, tr.transferred_bytes, tr.last_error,
		tr.cleanup_storage, tr.cleanup_key, tr.cancel_requested, tr.started_at, tr.created_at, tr.updated_at
		FROM original_transfers tr LEFT JOIN tracks t ON t.id = tr.track_id ` + where +
		` ORDER BY CASE tr.state WHEN 'running' THEN 0 WHEN 'pending' THEN 1 WHEN 'failed' THEN 2 ELSE 3 END,
		 tr.updated_at DESC, tr.id DESC`
	rows, err := q.cfg.Store.DB.QueryContext(ctx, query, args...)
	if err != nil {
		return Summary{}, err
	}
	defer rows.Close()
	var out Summary
	for rows.Next() {
		var item Transfer
		var kind, state string
		var cancel int
		if err := rows.Scan(&item.ID, &item.TrackID, &item.Title, &kind,
			&item.SourceStorage, &item.SourceKey, &item.SourcePath, &item.SourceSHA256,
			&item.TargetStorage, &item.TargetKey, &state, &item.Attempts, &item.NextAttemptAt,
			&item.SizeBytes, &item.TransferredBytes, &item.LastError, &item.CleanupStorage, &item.CleanupKey,
			&cancel, &item.StartedAt, &item.CreatedAt, &item.UpdatedAt); err != nil {
			return Summary{}, err
		}
		item.Kind = Kind(kind)
		item.State = State(state)
		item.CancelRequested = cancel != 0
		switch item.State {
		case StatePending:
			out.Pending++
		case StateRunning:
			out.Running++
		case StateFailed:
			out.Failed++
		case StateDone:
			out.Done++
		}
		out.Items = append(out.Items, item)
	}
	return out, rows.Err()
}

func (q *Queue) Retry(ctx context.Context, id int64) error {
	now := time.Now().UnixMilli()
	res, err := q.cfg.Store.DB.ExecContext(ctx, `UPDATE original_transfers
		SET state = 'pending', attempts = 0, next_attempt_at = 0, transferred_bytes = 0,
			last_error = '', cancel_requested = 0, started_at = 0, updated_at = ?
		WHERE id = ? AND state = 'failed'`, now, id)
	if err != nil {
		return err
	}
	if affected, _ := res.RowsAffected(); affected == 0 {
		return sql.ErrNoRows
	}
	_, _ = q.cfg.Store.DB.ExecContext(ctx, `UPDATE tracks SET remote_state = 'pending', remote_error = '', updated_at = ?
		WHERE id = (SELECT track_id FROM original_transfers WHERE id = ?)`, now, id)
	q.Notify()
	return nil
}

func (q *Queue) RemoveTrack(ctx context.Context, trackID string) {
	_, _ = q.cfg.Store.DB.ExecContext(ctx, `DELETE FROM original_transfers WHERE track_id = ?`, trackID)
}

func (q *Queue) RetryTrack(ctx context.Context, trackID string) (bool, error) {
	var id int64
	err := q.cfg.Store.DB.QueryRowContext(ctx, `SELECT id FROM original_transfers
		WHERE track_id = ? AND state = 'failed'`, trackID).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if err := q.Retry(ctx, id); err != nil {
		return false, err
	}
	return true, nil
}

func (q *Queue) RetryAllFailed(ctx context.Context) (int, error) {
	now := time.Now().UnixMilli()
	tx, err := q.cfg.Store.DB.BeginTx(ctx, nil)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, `UPDATE tracks SET remote_state = 'pending', remote_error = '', updated_at = ?
		WHERE id IN (SELECT track_id FROM original_transfers WHERE state = 'failed')`, now); err != nil {
		return 0, err
	}
	res, err := tx.ExecContext(ctx, `UPDATE original_transfers
		SET state = 'pending', attempts = 0, next_attempt_at = 0, transferred_bytes = 0,
			last_error = '', cancel_requested = 0, started_at = 0, updated_at = ?
		WHERE state = 'failed'`, now)
	if err != nil {
		return 0, err
	}
	if err := tx.Commit(); err != nil {
		return 0, err
	}
	affected, _ := res.RowsAffected()
	if affected > 0 {
		q.Notify()
	}
	return int(affected), nil
}

func (q *Queue) ClearAllFailed(ctx context.Context) (int, error) {
	now := time.Now().UnixMilli()
	tx, err := q.cfg.Store.DB.BeginTx(ctx, nil)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, `UPDATE tracks SET remote_state = '', remote_error = '', updated_at = ?
		WHERE id IN (SELECT track_id FROM original_transfers WHERE state = 'failed')`, now); err != nil {
		return 0, err
	}
	res, err := tx.ExecContext(ctx, `DELETE FROM original_transfers WHERE state = 'failed'`)
	if err != nil {
		return 0, err
	}
	if err := tx.Commit(); err != nil {
		return 0, err
	}
	affected, _ := res.RowsAffected()
	return int(affected), nil
}

func (q *Queue) ClearAllDone(ctx context.Context) (int, error) {
	res, err := q.cfg.Store.DB.ExecContext(ctx, `DELETE FROM original_transfers WHERE state = 'done'`)
	if err != nil {
		return 0, err
	}
	affected, _ := res.RowsAffected()
	return int(affected), nil
}

func (q *Queue) RetryFailed(ctx context.Context, storageID string) (int, error) {
	now := time.Now().UnixMilli()
	tx, err := q.cfg.Store.DB.BeginTx(ctx, nil)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, `UPDATE tracks SET remote_state = 'pending', remote_error = '', updated_at = ?
		WHERE id IN (SELECT track_id FROM original_transfers WHERE state = 'failed' AND (target_storage = ? OR source_storage = ?))`,
		now, storageID, storageID); err != nil {
		return 0, err
	}
	res, err := tx.ExecContext(ctx, `UPDATE original_transfers
		SET state = 'pending', attempts = 0, next_attempt_at = 0, transferred_bytes = 0,
			last_error = '', cancel_requested = 0, started_at = 0, updated_at = ?
		WHERE state = 'failed' AND (target_storage = ? OR source_storage = ?)`, now, storageID, storageID)
	if err != nil {
		return 0, err
	}
	if err := tx.Commit(); err != nil {
		return 0, err
	}
	affected, _ := res.RowsAffected()
	if affected > 0 {
		q.Notify()
	}
	return int(affected), nil
}

func (q *Queue) ClearFailed(ctx context.Context, storageID string) (int, error) {
	now := time.Now().UnixMilli()
	tx, err := q.cfg.Store.DB.BeginTx(ctx, nil)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, `UPDATE tracks SET remote_state = '', remote_error = '', updated_at = ?
		WHERE id IN (SELECT track_id FROM original_transfers WHERE state = 'failed' AND (target_storage = ? OR source_storage = ?))`,
		now, storageID, storageID); err != nil {
		return 0, err
	}
	res, err := tx.ExecContext(ctx, `DELETE FROM original_transfers WHERE state = 'failed' AND (target_storage = ? OR source_storage = ?)`, storageID, storageID)
	if err != nil {
		return 0, err
	}
	if err := tx.Commit(); err != nil {
		return 0, err
	}
	affected, _ := res.RowsAffected()
	return int(affected), nil
}

func (q *Queue) Hold(ctx context.Context, trackIDs []string) error {
	if len(trackIDs) == 0 {
		return nil
	}
	ids := uniqueStrings(trackIDs)
	now := time.Now().UnixMilli()
	args := make([]any, 0, len(ids)+1)
	args = append(args, now)
	for _, id := range ids {
		args = append(args, id)
	}
	if _, err := q.cfg.Store.DB.ExecContext(ctx, `UPDATE original_transfers SET cancel_requested = 1, updated_at = ?
		WHERE state IN ('pending', 'running') AND track_id IN (`+placeholders(len(ids))+`)`, args...); err != nil {
		return err
	}
	q.runMu.Lock()
	for _, id := range ids {
		if cancel := q.running[id]; cancel != nil {
			cancel()
		}
	}
	q.runMu.Unlock()
	deadline := time.Now().Add(holdTimeout)
	for {
		var running int
		query := `SELECT COUNT(*) FROM original_transfers WHERE state = 'running' AND track_id IN (` + placeholders(len(ids)) + `)`
		if err := q.cfg.Store.DB.QueryRowContext(ctx, query, stringArgs(ids)...).Scan(&running); err != nil {
			return err
		}
		if running == 0 {
			break
		}
		if time.Now().After(deadline) {
			return errors.New("timed out waiting for transfer to stop")
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(50 * time.Millisecond):
		}
	}
	_, err := q.cfg.Store.DB.ExecContext(ctx, `UPDATE original_transfers SET cancel_requested = 1, updated_at = ?
		WHERE state IN ('pending', 'running') AND track_id IN (`+placeholders(len(ids))+`)`, args...)
	return err
}

func (q *Queue) Release(ctx context.Context, trackIDs []string) {
	if len(trackIDs) == 0 {
		return
	}
	ids := uniqueStrings(trackIDs)
	now := time.Now().UnixMilli()
	args := make([]any, 0, len(ids)+1)
	args = append(args, now)
	for _, id := range ids {
		args = append(args, id)
	}
	_, _ = q.cfg.Store.DB.ExecContext(ctx, `UPDATE original_transfers
		SET state = 'pending', cancel_requested = 0, next_attempt_at = 0, updated_at = ?
		WHERE state = 'pending' AND track_id IN (`+placeholders(len(ids))+`)`, args...)
	q.Notify()
}

func findStorage(cfg settings.Settings, id string) (settings.Storage, error) {
	for _, storage := range cfg.Storages {
		if storage.ID == id {
			return storage, nil
		}
	}
	return settings.Storage{}, fmt.Errorf("storage %q not found", id)
}

func stringArgs(values []string) []any {
	out := make([]any, 0, len(values))
	for _, value := range values {
		out = append(out, value)
	}
	return out
}

func uniqueStrings(values []string) []string {
	seen := make(map[string]bool, len(values))
	out := make([]string, 0, len(values))
	for _, value := range values {
		if value == "" || seen[value] {
			continue
		}
		seen[value] = true
		out = append(out, value)
	}
	return out
}

func placeholders(n int) string {
	if n <= 0 {
		return ""
	}
	return strings.TrimSuffix(strings.Repeat("?,", n), ",")
}
