package transfer

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"math/rand"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/csdeTR/tinymr/internal/catalog"
	"github.com/csdeTR/tinymr/internal/remote"
	"github.com/csdeTR/tinymr/internal/settings"
)

var errHandled = errors.New("transfer already handled")

type permanentError struct {
	err error
}

func (e *permanentError) Error() string { return e.err.Error() }
func (e *permanentError) Unwrap() error { return e.err }

func permanent(err error) error {
	if err == nil {
		return nil
	}
	return &permanentError{err: err}
}

func isPermanent(err error) bool {
	var target *permanentError
	return errors.As(err, &target) || remote.IsPermanent(err)
}

func (q *Queue) loop(ctx context.Context) {
	for {
		if ctx.Err() != nil {
			return
		}
		transfer, err := q.claim(ctx)
		if err != nil {
			if ctx.Err() != nil {
				return
			}
			if isBusy(err) {
				time.Sleep(200 * time.Millisecond)
			} else {
				time.Sleep(500 * time.Millisecond)
			}
			continue
		}
		if transfer == nil {
			select {
			case <-ctx.Done():
				return
			case <-q.notify:
			case <-time.After(5 * time.Second):
			}
			continue
		}
		q.execute(ctx, *transfer)
	}
}

func (q *Queue) claim(ctx context.Context) (*Transfer, error) {
	now := time.Now().UnixMilli()
	var transfer Transfer
	var kind, state string
	var cancel int
	err := q.cfg.Store.DB.QueryRowContext(ctx, `UPDATE original_transfers
		SET state = 'running', started_at = ?, next_attempt_at = 0, updated_at = ?
		WHERE id = (
			SELECT id FROM original_transfers
			WHERE state = 'pending' AND cancel_requested = 0 AND next_attempt_at <= ?
			ORDER BY created_at, id LIMIT 1
		)
		RETURNING id, track_id, kind, source_storage, source_key, source_path, source_sha256,
			target_storage, target_key, state, attempts, next_attempt_at, size_bytes, transferred_bytes,
			last_error, cleanup_storage, cleanup_key, cancel_requested, started_at, created_at, updated_at`,
		now, now, now).Scan(&transfer.ID, &transfer.TrackID, &kind,
		&transfer.SourceStorage, &transfer.SourceKey, &transfer.SourcePath, &transfer.SourceSHA256,
		&transfer.TargetStorage, &transfer.TargetKey, &state, &transfer.Attempts, &transfer.NextAttemptAt,
		&transfer.SizeBytes, &transfer.TransferredBytes, &transfer.LastError, &transfer.CleanupStorage,
		&transfer.CleanupKey, &cancel, &transfer.StartedAt, &transfer.CreatedAt, &transfer.UpdatedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	transfer.Kind = Kind(kind)
	transfer.State = State(state)
	transfer.CancelRequested = cancel != 0
	return &transfer, nil
}

func (q *Queue) execute(parent context.Context, transfer Transfer) {
	runCtx, cancel := context.WithCancel(parent)
	q.runMu.Lock()
	q.running[transfer.TrackID] = cancel
	q.runMu.Unlock()
	defer func() {
		q.runMu.Lock()
		delete(q.running, transfer.TrackID)
		q.runMu.Unlock()
		cancel()
	}()
	release, err := q.cfg.Gate.Acquire(runCtx)
	if err != nil {
		q.finish(parent, transfer, err)
		return
	}
	opCtx, cancelOp := remote.WithAttemptDeadline(runCtx, transfer.SizeBytes)
	err = q.transfer(opCtx, transfer)
	cancelOp()
	release()
	q.finish(parent, transfer, err)
	if err == nil && (transfer.Kind == KindMigrate || transfer.Kind == KindMove) && transfer.SourceStorage != "local" {
		q.finalizeRetirement(context.WithoutCancel(parent), transfer.SourceStorage)
	}
}

func (q *Queue) transfer(ctx context.Context, transfer Transfer) error {
	cfg, err := settings.Load(ctx, q.cfg.Store.DB)
	if err != nil {
		return err
	}
	target, err := findStorage(cfg, transfer.TargetStorage)
	if err != nil {
		return permanent(err)
	}
	track, err := q.cfg.Catalog.Track(ctx, transfer.TrackID)
	if err != nil {
		if errors.Is(err, catalog.ErrNotFound) {
			q.deleteTargetObject(ctx, cfg, transfer.TargetStorage, transfer.TargetKey)
			q.deleteRow(ctx, transfer.ID)
			return errHandled
		}
		return err
	}
	if transfer.Kind == KindMove || transfer.Kind == KindMigrate {
		if target.Type == "local" {
			return q.moveToLocal(ctx, cfg, transfer, track)
		}
		if transfer.Kind == KindMove && (transfer.SourceStorage == "" || transfer.SourceStorage == "local") {
			client, err := q.cfg.NewRemote(target)
			if err != nil {
				return permanent(err)
			}
			return q.upload(ctx, client, transfer, track)
		}
	}
	if target.Type == "local" {
		return permanent(errors.New("target storage must be remote"))
	}
	client, err := q.cfg.NewRemote(target)
	if err != nil {
		return permanent(err)
	}
	if track.OriginalStorage == transfer.TargetStorage && track.OriginalKey == transfer.TargetKey && track.RemoteSynced {
		q.cleanupOld(ctx, cfg, transfer)
		q.markDone(ctx, transfer.TrackID)
		q.markDoneRow(ctx, transfer.ID)
		return errHandled
	}
	if transfer.Kind == KindMigrate || transfer.Kind == KindMove {
		return q.migrate(ctx, cfg, client, transfer, track)
	}
	return q.upload(ctx, client, transfer, track)
}

func (q *Queue) moveToLocal(ctx context.Context, cfg settings.Settings, transfer Transfer, track catalog.Track) error {
	source, err := findStorage(cfg, transfer.SourceStorage)
	if err != nil {
		return permanent(err)
	}
	if source.Type == "local" {
		return permanent(errors.New("source storage must be remote"))
	}
	sourceClient, err := q.cfg.NewRemote(source)
	if err != nil {
		return permanent(err)
	}
	body, size, err := sourceClient.Get(ctx, transfer.SourceKey)
	if err != nil {
		if errors.Is(err, remote.ErrNotFound) {
			return permanent(err)
		}
		return err
	}
	defer body.Close()
	tempDir := filepath.Join(q.cfg.DataDir, "tmp", "transfers")
	if err := os.MkdirAll(tempDir, 0o755); err != nil {
		return err
	}
	tempPath := filepath.Join(tempDir, fmt.Sprintf("%d-%d.part", transfer.ID, time.Now().UnixNano()))
	temp, err := os.Create(tempPath)
	if err != nil {
		return err
	}
	reader := &progressReader{
		reader: body,
		total:  size,
		update: func(sent int64) { q.updateProgress(transfer.ID, sent) },
	}
	sourceHash := sha256.New()
	copied, copyErr := io.Copy(io.MultiWriter(temp, sourceHash), reader)
	closeErr := temp.Close()
	if copyErr != nil {
		_ = os.Remove(tempPath)
		return copyErr
	}
	if closeErr != nil {
		_ = os.Remove(tempPath)
		return closeErr
	}
	if size >= 0 && copied != size {
		_ = os.Remove(tempPath)
		return fmt.Errorf("download size mismatch: got %d, want %d", copied, size)
	}
	sourceSHA := hex.EncodeToString(sourceHash.Sum(nil))
	if transfer.SourceSHA256 != "" && transfer.SourceSHA256 != sourceSHA {
		_ = os.Remove(tempPath)
		return permanent(fmt.Errorf("source checksum changed: got %s, want %s", sourceSHA, transfer.SourceSHA256))
	}
	rel := strings.TrimPrefix(filepath.ToSlash(transfer.TargetKey), "/")
	if !strings.HasPrefix(rel, "originals/") {
		_ = os.Remove(tempPath)
		return permanent(errors.New("invalid local original path"))
	}
	dest := filepath.Join(q.cfg.DataDir, filepath.FromSlash(rel))
	if err := os.MkdirAll(filepath.Dir(dest), 0o755); err != nil {
		_ = os.Remove(tempPath)
		return err
	}
	if err := os.Rename(tempPath, dest); err != nil {
		if copyErr := copyFile(tempPath, dest); copyErr != nil {
			_ = os.Remove(tempPath)
			return copyErr
		}
		_ = os.Remove(tempPath)
	}
	now := time.Now().UnixMilli()
	res, err := q.cfg.Store.DB.ExecContext(ctx, `UPDATE tracks SET source_sha256 = ?, original_path = ?, original_key = '',
		original_storage = 'local', remote_synced = 0, remote_state = '', remote_error = '',
		original_size_bytes = ?, original_kept = 1, updated_at = ?
		WHERE id = ? AND original_storage = ? AND original_key = ?`,
		sourceSHA, dest, copied, now, track.ID, transfer.SourceStorage, transfer.SourceKey)
	if err != nil {
		_ = os.Remove(dest)
		return err
	}
	if affected, _ := res.RowsAffected(); affected == 0 {
		_ = os.Remove(dest)
		q.deleteRow(ctx, transfer.ID)
		return errHandled
	}
	if track.OriginalPath != "" && track.OriginalPath != dest {
		_ = os.Remove(track.OriginalPath)
		q.removeOriginalDir(track.ID, track.OriginalPath)
	}
	q.cleanupOld(context.WithoutCancel(ctx), cfg, transfer)
	q.markDoneRow(ctx, transfer.ID)
	return nil
}

func copyFile(from, to string) error {
	in, err := os.Open(from)
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := os.Create(to)
	if err != nil {
		return err
	}
	_, copyErr := io.Copy(out, in)
	closeErr := out.Close()
	if copyErr != nil {
		_ = os.Remove(to)
		return copyErr
	}
	if closeErr != nil {
		_ = os.Remove(to)
		return closeErr
	}
	return nil
}

func (q *Queue) removeOriginalDir(trackID, originalPath string) {
	if dir := catalog.OriginalDir(q.cfg.DataDir, trackID, originalPath); dir != "" {
		_ = os.Remove(dir)
	}
}

func (q *Queue) upload(ctx context.Context, client remote.Client, transfer Transfer, track catalog.Track) error {
	sourcePath := strings.TrimSpace(transfer.SourcePath)
	if sourcePath == "" {
		sourcePath = track.OriginalPath
	}
	if sourcePath == "" {
		return permanent(errors.New("source file is not available"))
	}
	file, err := os.Open(sourcePath)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return permanent(err)
		}
		return err
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil {
		return err
	}
	size := info.Size()
	reader := &progressReader{
		reader: file,
		total:  size,
		update: func(sent int64) { q.updateProgress(transfer.ID, sent) },
	}
	sourceSHA, err := remote.PutVerified(ctx, client, transfer.TargetKey, reader, size, contentTypeFor(transfer.TargetKey))
	if err != nil {
		return err
	}
	if transfer.SourceSHA256 != "" && transfer.SourceSHA256 != sourceSHA {
		q.deleteTargetObject(context.WithoutCancel(ctx), settings.Settings{}, transfer.TargetStorage, transfer.TargetKey)
		return permanent(fmt.Errorf("source checksum changed: got %s, want %s", sourceSHA, transfer.SourceSHA256))
	}
	now := time.Now().UnixMilli()
	res, err := q.cfg.Store.DB.ExecContext(ctx, `UPDATE tracks SET source_sha256 = ?, original_path = '', original_key = ?, original_storage = ?,
		remote_synced = 1, remote_state = 'done', remote_error = '', original_size_bytes = ?, updated_at = ?
		WHERE id = ? AND original_path = ?`,
		sourceSHA, transfer.TargetKey, transfer.TargetStorage, size, now, track.ID, sourcePath)
	if err != nil {
		q.deleteTargetObject(context.WithoutCancel(ctx), settings.Settings{}, transfer.TargetStorage, transfer.TargetKey)
		return err
	}
	if affected, _ := res.RowsAffected(); affected == 0 {
		q.deleteTargetObject(context.WithoutCancel(ctx), settings.Settings{}, transfer.TargetStorage, transfer.TargetKey)
		q.deleteRow(ctx, transfer.ID)
		return errHandled
	}
	_ = os.Remove(sourcePath)
	_ = os.Remove(filepath.Dir(sourcePath))
	q.cleanupOld(ctx, settings.Settings{}, transfer)
	q.markDoneRow(ctx, transfer.ID)
	return nil
}

func (q *Queue) migrate(ctx context.Context, cfg settings.Settings, targetClient remote.Client, transfer Transfer, track catalog.Track) error {
	source, err := findStorage(cfg, transfer.SourceStorage)
	if err != nil {
		return permanent(err)
	}
	if source.Type == "local" {
		return permanent(errors.New("source storage must be remote"))
	}
	sourceClient, err := q.cfg.NewRemote(source)
	if err != nil {
		return permanent(err)
	}
	body, size, err := sourceClient.Get(ctx, transfer.SourceKey)
	if err != nil {
		if errors.Is(err, remote.ErrNotFound) {
			return permanent(err)
		}
		return err
	}
	defer body.Close()
	tempDir := filepath.Join(q.cfg.DataDir, "tmp", "transfers")
	if err := os.MkdirAll(tempDir, 0o755); err != nil {
		return err
	}
	tempPath := filepath.Join(tempDir, fmt.Sprintf("%d-%d.part", transfer.ID, time.Now().UnixNano()))
	temp, err := os.Create(tempPath)
	if err != nil {
		return err
	}
	reader := &progressReader{
		reader: body,
		total:  size,
		update: func(sent int64) { q.updateProgress(transfer.ID, sent) },
	}
	sourceHash := sha256.New()
	copied, copyErr := io.Copy(io.MultiWriter(temp, sourceHash), reader)
	closeErr := temp.Close()
	if copyErr != nil {
		_ = os.Remove(tempPath)
		return copyErr
	}
	if closeErr != nil {
		_ = os.Remove(tempPath)
		return closeErr
	}
	if size >= 0 && copied != size {
		_ = os.Remove(tempPath)
		return fmt.Errorf("download size mismatch: got %d, want %d", copied, size)
	}
	sourceSHA := hex.EncodeToString(sourceHash.Sum(nil))
	if transfer.SourceSHA256 != "" && transfer.SourceSHA256 != sourceSHA {
		_ = os.Remove(tempPath)
		return permanent(fmt.Errorf("source checksum changed: got %s, want %s", sourceSHA, transfer.SourceSHA256))
	}
	file, err := os.Open(tempPath)
	if err != nil {
		_ = os.Remove(tempPath)
		return err
	}
	uploadReader := &progressReader{
		reader: file,
		total:  copied,
		update: func(sent int64) { q.updateProgress(transfer.ID, sent) },
	}
	uploadedSHA, uploadErr := remote.PutVerified(ctx, targetClient, transfer.TargetKey, uploadReader, copied, contentTypeFor(transfer.TargetKey))
	file.Close()
	if uploadErr != nil {
		_ = os.Remove(tempPath)
		return uploadErr
	}
	if uploadedSHA != sourceSHA {
		_ = os.Remove(tempPath)
		q.deleteTargetObject(context.WithoutCancel(ctx), cfg, transfer.TargetStorage, transfer.TargetKey)
		return fmt.Errorf("migration checksum mismatch: got %s, want %s", uploadedSHA, sourceSHA)
	}
	now := time.Now().UnixMilli()
	res, err := q.cfg.Store.DB.ExecContext(ctx, `UPDATE tracks SET source_sha256 = ?, original_path = '', original_key = ?, original_storage = ?,
		remote_synced = 1, remote_state = 'done', remote_error = '', original_size_bytes = ?, updated_at = ?
		WHERE id = ? AND original_storage = ? AND original_key = ?`,
		sourceSHA, transfer.TargetKey, transfer.TargetStorage, copied, now, track.ID, transfer.SourceStorage, transfer.SourceKey)
	_ = os.Remove(tempPath)
	if err != nil {
		q.deleteTargetObject(context.WithoutCancel(ctx), cfg, transfer.TargetStorage, transfer.TargetKey)
		return err
	}
	if affected, _ := res.RowsAffected(); affected == 0 {
		q.deleteTargetObject(context.WithoutCancel(ctx), cfg, transfer.TargetStorage, transfer.TargetKey)
		q.deleteRow(ctx, transfer.ID)
		return errHandled
	}
	if track.OriginalPath != "" {
		_ = os.Remove(track.OriginalPath)
		q.removeOriginalDir(track.ID, track.OriginalPath)
	}
	if transfer.CleanupStorage != "" && transfer.CleanupStorage != transfer.TargetStorage {
		if err := sourceClient.Delete(context.WithoutCancel(ctx), transfer.CleanupKey); err != nil && !errors.Is(err, remote.ErrNotFound) {
			q.recordPendingDelete(context.WithoutCancel(ctx), track.ID, track.Title, transfer.CleanupStorage, transfer.CleanupKey, err.Error())
		}
	}
	q.markDoneRow(ctx, transfer.ID)
	return nil
}

func (q *Queue) finish(parent context.Context, transfer Transfer, err error) {
	if err == nil || errors.Is(err, errHandled) {
		return
	}
	ctx := context.WithoutCancel(parent)
	now := time.Now().UnixMilli()
	var cancelled int
	_ = q.cfg.Store.DB.QueryRowContext(ctx, `SELECT cancel_requested FROM original_transfers WHERE id = ?`, transfer.ID).Scan(&cancelled)
	if cancelled != 0 || parent.Err() != nil {
		_, _ = q.cfg.Store.DB.ExecContext(ctx, `UPDATE original_transfers SET state = 'pending', cancel_requested = 1, started_at = 0,
			transferred_bytes = 0, last_error = '', updated_at = ? WHERE id = ?`, now, transfer.ID)
		return
	}
	policy := q.retryPolicy(ctx)
	permanentFailure := isPermanent(err)
	if strings.Contains(err.Error(), "size mismatch") {
		permanentFailure = transfer.Attempts >= 1
	}
	if permanentFailure || transfer.Attempts >= policy.maxRetries {
		message := truncateError(err.Error())
		_, _ = q.cfg.Store.DB.ExecContext(ctx, `UPDATE original_transfers SET state = 'failed', last_error = ?,
			started_at = 0, updated_at = ? WHERE id = ?`, message, now, transfer.ID)
		_, _ = q.cfg.Store.DB.ExecContext(ctx, `UPDATE tracks SET remote_state = 'failed', remote_error = ?, updated_at = ?
			WHERE id = ?`, message, now, transfer.TrackID)
		return
	}
	nextRetries := transfer.Attempts + 1
	var delay time.Duration
	if policy.fixed {
		delay = policy.fixedDelay
		if policy.maxTotal > 0 {
			used := time.Duration(transfer.Attempts) * policy.fixedDelay
			if used >= policy.maxTotal {
				delay = 0
			} else if used+delay > policy.maxTotal {
				delay = policy.maxTotal - used
			}
		}
	} else {
		delay = q.backoff(nextRetries)
	}
	next := now + delay.Milliseconds()
	_, _ = q.cfg.Store.DB.ExecContext(ctx, `UPDATE original_transfers SET state = 'pending', attempts = ?, next_attempt_at = ?,
		transferred_bytes = 0, last_error = ?, started_at = 0, updated_at = ? WHERE id = ?`,
		nextRetries, next, truncateError(err.Error()), now, transfer.ID)
	_, _ = q.cfg.Store.DB.ExecContext(ctx, `UPDATE tracks SET remote_state = 'pending', remote_error = '', updated_at = ?
		WHERE id = ?`, now, transfer.TrackID)
	time.AfterFunc(delay, q.Notify)
}

type retryPolicy struct {
	maxRetries int
	fixed      bool
	fixedDelay time.Duration
	maxTotal   time.Duration
}

func (q *Queue) retryPolicy(ctx context.Context) retryPolicy {
	sequential := q.cfg.LowMemory
	if cfg, err := settings.Load(ctx, q.cfg.Store.DB); err == nil && cfg.LowMemory.SequentialImport {
		sequential = true
	}
	if sequential {
		return retryPolicy{
			maxRetries: 5,
			fixed:      true,
			fixedDelay: 5 * time.Second,
			maxTotal:   10 * time.Minute,
		}
	}
	maxRetries := q.cfg.MaxAttempts - 1
	if maxRetries < 0 {
		maxRetries = 0
	}
	return retryPolicy{maxRetries: maxRetries}
}

func (q *Queue) backoff(attempts int) time.Duration {
	if attempts < 1 {
		attempts = 1
	}
	if attempts > 10 {
		attempts = 10
	}
	delay := q.cfg.BackoffBase * time.Duration(1<<(attempts-1))
	if delay > time.Hour {
		delay = time.Hour
	}
	jitter := time.Duration(rand.Int63n(int64(delay/5) + 1))
	if rand.Intn(2) == 0 {
		return delay - jitter
	}
	return delay + jitter
}

func (q *Queue) updateProgress(id, sent int64) {
	_, _ = q.cfg.Store.DB.Exec(`UPDATE original_transfers SET transferred_bytes = ?, updated_at = ?
		WHERE id = ? AND state = 'running'`, sent, time.Now().UnixMilli(), id)
}

func (q *Queue) markDone(ctx context.Context, trackID string) {
	now := time.Now().UnixMilli()
	_, _ = q.cfg.Store.DB.ExecContext(ctx, `UPDATE tracks SET remote_synced = 1, remote_state = 'done',
		remote_error = '', updated_at = ? WHERE id = ?`, now, trackID)
}

func (q *Queue) markDoneRow(ctx context.Context, id int64) {
	now := time.Now().UnixMilli()
	_, _ = q.cfg.Store.DB.ExecContext(ctx, `UPDATE original_transfers
		SET state = 'done', attempts = 0, next_attempt_at = 0, last_error = '',
			cancel_requested = 0, started_at = 0, updated_at = ?
		WHERE id = ?`, now, id)
}

func (q *Queue) cleanupOld(ctx context.Context, cfg settings.Settings, transfer Transfer) {
	if transfer.CleanupStorage == "" || transfer.CleanupKey == "" {
		return
	}
	if transfer.CleanupStorage == transfer.TargetStorage && transfer.CleanupKey == transfer.TargetKey {
		return
	}
	if err := q.deleteRemoteKey(ctx, cfg, transfer.CleanupStorage, transfer.CleanupKey); err != nil && !errors.Is(err, remote.ErrNotFound) {
		var title string
		if track, err := q.cfg.Catalog.Track(ctx, transfer.TrackID); err == nil {
			title = track.Title
		}
		q.recordPendingDelete(ctx, transfer.TrackID, title, transfer.CleanupStorage, transfer.CleanupKey, err.Error())
	}
}

func (q *Queue) deleteTargetObject(ctx context.Context, cfg settings.Settings, storageID, key string) {
	_ = q.deleteRemoteKey(ctx, cfg, storageID, key)
}

func (q *Queue) deleteRemoteKey(ctx context.Context, cfg settings.Settings, storageID, key string) error {
	if storageID == "" || storageID == "local" || key == "" {
		return nil
	}
	if len(cfg.Storages) == 0 {
		loaded, err := settings.Load(ctx, q.cfg.Store.DB)
		if err != nil {
			return err
		}
		cfg = loaded
	}
	storage, err := findStorage(cfg, storageID)
	if err != nil {
		return err
	}
	client, err := q.cfg.NewRemote(storage)
	if err != nil {
		return err
	}
	opCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
	defer cancel()
	return client.Delete(opCtx, key)
}

func (q *Queue) recordPendingDelete(ctx context.Context, trackID, title, storageID, key, message string) {
	if storageID == "" || storageID == "local" || key == "" {
		return
	}
	now := time.Now().UnixMilli()
	_, _ = q.cfg.Store.DB.ExecContext(ctx, `INSERT INTO pending_remote_deletes
		(track_id, title, storage_id, object_key, last_error, created_at, updated_at)
		VALUES (?, ?, ?, ?, ?, ?, ?)`, trackID, title, storageID, key, truncateError(message), now, now)
}

func (q *Queue) deleteRow(ctx context.Context, id int64) {
	_, _ = q.cfg.Store.DB.ExecContext(ctx, `DELETE FROM original_transfers WHERE id = ?`, id)
}

type progressReader struct {
	reader io.Reader
	total  int64
	sent   int64
	last   time.Time
	update func(int64)
}

func (p *progressReader) Read(buf []byte) (int, error) {
	n, err := p.reader.Read(buf)
	if n > 0 {
		p.sent += int64(n)
		if p.update != nil && time.Since(p.last) >= 500*time.Millisecond {
			p.update(p.sent)
			p.last = time.Now()
		}
	}
	return n, err
}

func truncateError(message string) string {
	if len(message) > 1000 {
		return message[:1000]
	}
	return message
}

func isBusy(err error) bool {
	if err == nil {
		return false
	}
	message := strings.ToLower(err.Error())
	return strings.Contains(message, "database is locked") || strings.Contains(message, "sqlite_busy")
}
