package transcode

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"runtime/debug"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/csdeTR/tinymr/internal/catalog"
	"github.com/csdeTR/tinymr/internal/lowmem"
	"github.com/csdeTR/tinymr/internal/settings"
	"github.com/csdeTR/tinymr/internal/store"
	"github.com/csdeTR/tinymr/internal/timeline"
	"github.com/csdeTR/tinymr/internal/transfer"
)

var (
	ErrOriginalUnavailable = errors.New("original file is not available")
	ErrTrackPlaying        = errors.New("track is currently playing")
	ErrAlreadyTranscoding  = errors.New("track is already being transcoded")
	ErrTransferActive      = errors.New("track has an active transfer")
	ErrTrackQueued         = errors.New("track is still in the queue")
	ErrTrackInCacheWindow  = errors.New("track is in the active cache window")
	ErrIncomingUnsafePath  = errors.New("incoming path is not allowed")
	ErrIncomingInUse       = errors.New("incoming file is in use")
	ErrJobActive           = errors.New("track has an active transcode job")
	ErrOriginalChanged     = errors.New("track original file changed during transcoding")
	ErrOriginalTooLarge    = errors.New("original file exceeds size limit")
	ErrRecycleTargetExists = errors.New("recycle target already exists")
)

const (
	StatusPending     = "pending"
	StatusPaused      = "paused"
	StatusProbing     = "probing"
	StatusTranscoding = "transcoding"
	StatusReady       = "ready"
	StatusFailed      = "failed"
)

type Job struct {
	ID           string  `json:"id"`
	SourcePath   string  `json:"sourcePath"`
	OriginalName string  `json:"originalName"`
	Status       string  `json:"status"`
	Progress     float64 `json:"progress"`
	SizeBytes    int64   `json:"sizeBytes"`
	DirID        *int64  `json:"dirId,omitempty"`
	TrackID      string  `json:"trackId,omitempty"`
	Bitrate      int     `json:"bitrate,omitempty"`
	RemoteState  string  `json:"remoteState,omitempty"`
	RemoteError  string  `json:"remoteError,omitempty"`
	QueueNo      int     `json:"queueNo,omitempty"`
	MetadataJSON string  `json:"-"`
	Error        string  `json:"error,omitempty"`
	CreatedAt    int64   `json:"createdAt"`
	UpdatedAt    int64   `json:"updatedAt"`
}

type IncomingFile struct {
	Name      string `json:"name"`
	Path      string `json:"path"`
	SizeBytes int64  `json:"sizeBytes"`
	ModTime   int64  `json:"modTime"`
}

type Service struct {
	cfg        Config
	store      *store.Store
	catalog    *catalog.Catalog
	transfers  *transfer.Queue
	gate       *lowmem.Gate
	notify     chan struct{}
	audioDone  func(string)
	cacheGuard interface {
		TrackInCacheWindow(ctx context.Context, trackID string) (bool, error)
		ReplaceAudioIfOutsideCacheWindow(ctx context.Context, trackID string, replace func() error) error
	}

	mu         sync.Mutex
	running    map[string]*runState
	incomingMu sync.Mutex

	lifeMu        sync.Mutex
	serviceCancel context.CancelFunc
	serviceDone   chan struct{}
}

type runState struct {
	cancel context.CancelFunc
	done   chan struct{}
}

type Config struct {
	DataDir      string
	FFmpeg       string
	FFprobe      string
	LowMemory    bool
	FreeOSMemory bool
}

func New(cfg Config, st *store.Store, cat *catalog.Catalog) *Service {
	return &Service{
		cfg:     cfg,
		store:   st,
		catalog: cat,
		notify:  make(chan struct{}, 1),
		running: make(map[string]*runState),
	}
}

func (s *Service) SetTransferQueue(queue *transfer.Queue) {
	s.transfers = queue
}

func (s *Service) SetResourceGate(gate *lowmem.Gate) {
	s.gate = gate
}

func (s *Service) withResource(ctx context.Context, fn func() error) error {
	if s.gate == nil {
		return fn()
	}
	release, err := s.gate.Acquire(ctx)
	if err != nil {
		return err
	}
	defer release()
	return fn()
}

func probeFileGated(ctx context.Context, s *Service, path string) (probeResult, error) {
	var probe probeResult
	err := s.withResource(ctx, func() error {
		var probeErr error
		probe, probeErr = probeFile(ctx, s.cfg.FFprobe, path)
		return probeErr
	})
	return probe, err
}

func (s *Service) SetAudioReplacedHook(hook func(string)) {
	s.audioDone = hook
}

func (s *Service) SetCacheWindowGuard(guard interface {
	TrackInCacheWindow(ctx context.Context, trackID string) (bool, error)
	ReplaceAudioIfOutsideCacheWindow(ctx context.Context, trackID string, replace func() error) error
}) {
	s.cacheGuard = guard
}

func (s *Service) ActiveJob(ctx context.Context, trackID string) error {
	var count int
	if err := s.store.DB.QueryRowContext(ctx, `SELECT COUNT(*) FROM import_jobs
		WHERE track_id = ? AND status IN (?, ?, ?, ?)`,
		trackID, StatusPending, StatusPaused, StatusProbing, StatusTranscoding).Scan(&count); err != nil {
		return err
	}
	if count > 0 {
		return ErrJobActive
	}
	return nil
}

func (s *Service) Start(ctx context.Context) error {
	s.lifeMu.Lock()
	if s.serviceCancel != nil {
		s.lifeMu.Unlock()
		return nil
	}
	runCtx, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	s.serviceCancel = cancel
	s.serviceDone = done
	s.lifeMu.Unlock()
	s.cleanupStaging(runCtx)
	if err := s.recover(runCtx); err != nil {
		cancel()
		s.lifeMu.Lock()
		s.serviceCancel = nil
		s.serviceDone = nil
		s.lifeMu.Unlock()
		return err
	}
	go func() {
		defer close(done)
		s.loop(runCtx)
	}()
	return nil
}

func (s *Service) Stop() {
	s.lifeMu.Lock()
	cancel := s.serviceCancel
	done := s.serviceDone
	s.serviceCancel = nil
	s.serviceDone = nil
	s.lifeMu.Unlock()
	if cancel != nil {
		cancel()
	}
	if done != nil {
		select {
		case <-done:
		case <-time.After(15 * time.Second):
		}
	}
}

func (s *Service) recover(ctx context.Context) error {
	if _, err := s.store.DB.ExecContext(ctx, `UPDATE import_jobs SET status = ?, progress = 0, error = '', updated_at = ?
		WHERE status IN (?, ?)`, StatusPending, time.Now().UnixMilli(), StatusProbing, StatusTranscoding); err != nil {
		return err
	}
	if err := s.recoverFSJobs(ctx); err != nil {
		return err
	}
	if err := s.recoverIngested(ctx); err != nil {
		return err
	}
	if err := s.recoverLegacyTmp(ctx); err != nil {
		slog.Warn("recover legacy tmp files", "error", err)
	}
	tmp := filepath.Join(s.cfg.DataDir, "tmp")
	entries, err := os.ReadDir(tmp)
	if err == nil {
		for _, entry := range entries {
			if entry.IsDir() && catalogIDLike(entry.Name()) {
				_ = os.RemoveAll(filepath.Join(tmp, entry.Name()))
			}
		}
	}
	var pending int
	if err := s.store.DB.QueryRowContext(ctx, `SELECT COUNT(*) FROM import_jobs WHERE status = ?`, StatusPending).Scan(&pending); err != nil {
		return err
	}
	if pending > 0 {
		s.Notify()
	}
	return nil
}

func (s *Service) Notify() {
	select {
	case s.notify <- struct{}{}:
	default:
	}
}

func (s *Service) loop(ctx context.Context) {
	for {
		for {
			job, err := s.nextPending(ctx)
			if err != nil || job == nil {
				break
			}
			s.runJob(ctx, *job)
			if s.cfg.FreeOSMemory {
				debug.FreeOSMemory()
			}
		}
		select {
		case <-ctx.Done():
			return
		case <-s.notify:
		}
	}
}

func (s *Service) runJob(ctx context.Context, job Job) {
	runCtx, cancel := context.WithCancel(ctx)
	state := &runState{cancel: cancel, done: make(chan struct{})}
	s.mu.Lock()
	s.running[job.ID] = state
	s.mu.Unlock()
	defer func() {
		cancel()
		s.mu.Lock()
		delete(s.running, job.ID)
		s.mu.Unlock()
		close(state.done)
	}()
	s.process(runCtx, job)
}

func (s *Service) cancelRunning(id string) {
	s.mu.Lock()
	state := s.running[id]
	s.mu.Unlock()
	if state == nil {
		return
	}
	state.cancel()
	select {
	case <-state.done:
	case <-time.After(15 * time.Second):
	}
}

func (s *Service) Scan(ctx context.Context, dirID *int64) (int, error) {
	s.incomingMu.Lock()
	defer s.incomingMu.Unlock()
	if dirID != nil {
		if _, err := s.catalog.Dir(ctx, *dirID); err != nil {
			return 0, err
		}
	}
	root := filepath.Join(s.cfg.DataDir, "incoming")
	var created int
	err := filepath.WalkDir(root, func(path string, entry os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if entry.IsDir() {
			return nil
		}
		if !IsAudioFile(entry.Name()) || strings.HasSuffix(strings.ToLower(entry.Name()), ".failed") {
			return nil
		}
		var exists int
		if err := s.store.DB.QueryRowContext(ctx, `SELECT COUNT(*) FROM import_jobs
			WHERE source_path = ? AND status IN (?, ?, ?, ?, ?)`, path,
			StatusPending, StatusPaused, StatusProbing, StatusTranscoding, StatusFailed).Scan(&exists); err != nil {
			return err
		}
		if exists > 0 {
			return nil
		}
		info, err := entry.Info()
		if err != nil {
			return err
		}
		now := time.Now().UnixMilli()
		_, err = s.store.DB.ExecContext(ctx, `INSERT INTO import_jobs
			(id, source_path, original_name, status, progress, size_bytes, dir_id, created_at, updated_at)
			VALUES (?, ?, ?, ?, 0, ?, ?, ?, ?)`,
			catalog.NewID(), path, entry.Name(), StatusPending, info.Size(), nullableID(dirID), now, now)
		if err != nil {
			return err
		}
		created++
		return nil
	})
	if err != nil {
		return 0, err
	}
	if created > 0 {
		s.Notify()
	}
	return created, nil
}

func (s *Service) ScanPaths(ctx context.Context, paths []string, dirID *int64) (int, error) {
	s.incomingMu.Lock()
	defer s.incomingMu.Unlock()
	if dirID != nil {
		if _, err := s.catalog.Dir(ctx, *dirID); err != nil {
			return 0, err
		}
	}
	root, err := filepath.Abs(filepath.Join(s.cfg.DataDir, "incoming"))
	if err != nil {
		return 0, err
	}
	created := 0
	for _, rel := range paths {
		path, err := filepath.Abs(filepath.Join(root, filepath.Clean(rel)))
		if err != nil || (path != root && !strings.HasPrefix(path, root+string(os.PathSeparator))) {
			return created, ErrIncomingUnsafePath
		}
		entry, err := os.Stat(path)
		if err != nil {
			return created, err
		}
		if entry.IsDir() || !IsAudioFile(filepath.Base(path)) || strings.HasSuffix(strings.ToLower(path), ".failed") {
			continue
		}
		var exists int
		if err := s.store.DB.QueryRowContext(ctx, `SELECT COUNT(*) FROM import_jobs
			WHERE source_path = ? AND status IN (?, ?, ?, ?, ?)`, path,
			StatusPending, StatusPaused, StatusProbing, StatusTranscoding, StatusFailed).Scan(&exists); err != nil {
			return created, err
		}
		if exists > 0 {
			continue
		}
		now := time.Now().UnixMilli()
		if _, err := s.store.DB.ExecContext(ctx, `INSERT INTO import_jobs
			(id, source_path, original_name, status, progress, size_bytes, dir_id, created_at, updated_at)
			VALUES (?, ?, ?, ?, 0, ?, ?, ?, ?)`,
			catalog.NewID(), path, filepath.Base(path), StatusPending, entry.Size(), nullableID(dirID), now, now); err != nil {
			return created, err
		}
		created++
	}
	if created > 0 {
		s.Notify()
	}
	return created, nil
}

func nullableID(id *int64) any {
	if id == nil {
		return nil
	}
	return *id
}

func (s *Service) IncomingFiles(ctx context.Context) ([]IncomingFile, error) {
	root := filepath.Join(s.cfg.DataDir, "incoming")
	if _, err := os.Stat(root); errors.Is(err, os.ErrNotExist) {
		return []IncomingFile{}, nil
	} else if err != nil {
		return nil, err
	}
	rows, err := s.store.DB.QueryContext(ctx, `SELECT source_path FROM import_jobs
		WHERE status IN (?, ?, ?, ?, ?)`, StatusPending, StatusPaused, StatusProbing, StatusTranscoding, StatusFailed)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	busy := make(map[string]struct{})
	for rows.Next() {
		var source string
		if err := rows.Scan(&source); err != nil {
			return nil, err
		}
		busy[source] = struct{}{}
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}

	files := make([]IncomingFile, 0)
	err = filepath.WalkDir(root, func(path string, entry os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if entry.IsDir() {
			return nil
		}
		if !IsAudioFile(entry.Name()) {
			return nil
		}
		if _, ok := busy[path]; ok {
			return nil
		}
		info, err := entry.Info()
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(root, path)
		if err != nil {
			return err
		}
		files = append(files, IncomingFile{
			Name:      entry.Name(),
			Path:      filepath.ToSlash(rel),
			SizeBytes: info.Size(),
			ModTime:   info.ModTime().UnixMilli(),
		})
		return nil
	})
	if err != nil {
		return nil, err
	}
	sort.Slice(files, func(i, j int) bool { return files[i].Path < files[j].Path })
	return files, nil
}

func (s *Service) DeleteIncomingFiles(ctx context.Context, relPaths []string) (int, int, error) {
	s.incomingMu.Lock()
	defer s.incomingMu.Unlock()

	root := filepath.Join(s.cfg.DataDir, "incoming")
	rootAbs, err := filepath.Abs(root)
	if err != nil {
		return 0, 0, err
	}
	rows, err := s.store.DB.QueryContext(ctx, `SELECT source_path FROM import_jobs
		WHERE status IN (?, ?, ?, ?, ?)`, StatusPending, StatusPaused, StatusProbing, StatusTranscoding, StatusFailed)
	if err != nil {
		return 0, 0, err
	}
	busy := make(map[string]bool)
	for rows.Next() {
		var source string
		if err := rows.Scan(&source); err != nil {
			rows.Close()
			return 0, 0, err
		}
		if abs, err := filepath.Abs(source); err == nil {
			busy[filepath.Clean(abs)] = true
		}
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return 0, 0, err
	}
	rows.Close()

	seen := make(map[string]bool)
	var targets []string
	missing := 0
	for _, rel := range relPaths {
		rel = strings.TrimSpace(rel)
		if rel == "" || filepath.IsAbs(rel) || strings.ContainsRune(rel, 0) || strings.Contains(rel, "\\") {
			return 0, 0, ErrIncomingUnsafePath
		}
		clean := filepath.Clean(filepath.FromSlash(rel))
		if clean == "." || clean == ".." || strings.HasPrefix(clean, ".."+string(filepath.Separator)) {
			return 0, 0, ErrIncomingUnsafePath
		}
		target := filepath.Join(root, clean)
		abs, err := filepath.Abs(target)
		if err != nil {
			return 0, 0, ErrIncomingUnsafePath
		}
		relToRoot, err := filepath.Rel(rootAbs, abs)
		if err != nil || relToRoot == ".." || strings.HasPrefix(relToRoot, ".."+string(filepath.Separator)) {
			return 0, 0, ErrIncomingUnsafePath
		}
		if busy[filepath.Clean(abs)] {
			return 0, 0, ErrIncomingInUse
		}
		info, err := os.Lstat(target)
		if errors.Is(err, os.ErrNotExist) {
			missing++
			continue
		}
		if err != nil {
			return 0, 0, err
		}
		if info.Mode()&os.ModeSymlink != 0 || !info.Mode().IsRegular() || !IsAudioFile(info.Name()) {
			return 0, 0, ErrIncomingUnsafePath
		}
		real, err := filepath.EvalSymlinks(target)
		if err != nil {
			return 0, 0, ErrIncomingUnsafePath
		}
		realAbs, err := filepath.Abs(real)
		if err != nil {
			return 0, 0, ErrIncomingUnsafePath
		}
		relReal, err := filepath.Rel(rootAbs, realAbs)
		if err != nil || relReal == ".." || strings.HasPrefix(relReal, ".."+string(filepath.Separator)) {
			return 0, 0, ErrIncomingUnsafePath
		}
		if busy[filepath.Clean(realAbs)] {
			return 0, 0, ErrIncomingInUse
		}
		if seen[abs] {
			continue
		}
		seen[abs] = true
		targets = append(targets, target)
	}

	removed := 0
	for _, target := range targets {
		if err := os.Remove(target); err != nil {
			if errors.Is(err, os.ErrNotExist) {
				missing++
				continue
			}
			return removed, missing, err
		}
		removed++
	}
	return removed, missing, nil
}

func (s *Service) Jobs(ctx context.Context) ([]Job, error) {
	rows, err := s.store.DB.QueryContext(ctx, `SELECT j.id, j.source_path, j.original_name, j.status, j.progress, j.size_bytes,
		j.dir_id, COALESCE(j.track_id, ''), j.bitrate, COALESCE(t.remote_state, ''), COALESCE(t.remote_error, ''),
		j.metadata_json, j.error, j.created_at, j.updated_at
		FROM import_jobs j LEFT JOIN tracks t ON t.id = j.track_id
		ORDER BY
			CASE WHEN j.status IN (?, ?) THEN 0 WHEN j.status = ? THEN 1 WHEN j.status = ? THEN 2 ELSE 3 END,
			CASE WHEN j.status IN (?, ?, ?, ?) THEN j.created_at END ASC,
			CASE WHEN j.status IN (?, ?, ?, ?) THEN j.rowid END ASC,
			CASE WHEN j.status IN (?, ?) THEN j.updated_at END DESC`,
		StatusTranscoding, StatusProbing, StatusPending, StatusPaused,
		StatusTranscoding, StatusProbing, StatusPending, StatusPaused,
		StatusTranscoding, StatusProbing, StatusPending, StatusPaused,
		StatusReady, StatusFailed)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var jobs []Job
	queueNo := 0
	for rows.Next() {
		job, err := scanJob(rows)
		if err != nil {
			return nil, err
		}
		if job.Status == StatusPending || job.Status == StatusPaused || job.Status == StatusProbing || job.Status == StatusTranscoding {
			queueNo++
			job.QueueNo = queueNo
		}
		jobs = append(jobs, job)
	}
	return jobs, rows.Err()
}

func (s *Service) Retry(ctx context.Context, id string) error {
	res, err := s.store.DB.ExecContext(ctx, `UPDATE import_jobs SET status = ?, progress = 0, error = '', updated_at = ?
		WHERE id = ? AND status = ?`, StatusPending, time.Now().UnixMilli(), id, StatusFailed)
	if err != nil {
		return err
	}
	if affected, _ := res.RowsAffected(); affected == 0 {
		return catalog.ErrNotFound
	}
	s.Notify()
	return nil
}

func (s *Service) DeleteJob(ctx context.Context, id string) error {
	res, err := s.store.DB.ExecContext(ctx, `DELETE FROM import_jobs WHERE id = ? AND status IN (?, ?)`, id, StatusReady, StatusFailed)
	if err != nil {
		return err
	}
	if affected, _ := res.RowsAffected(); affected == 0 {
		return catalog.ErrNotFound
	}
	return nil
}

func (s *Service) PauseAll(ctx context.Context, interrupt bool) (int, error) {
	rows, err := s.store.DB.QueryContext(ctx, `SELECT id FROM import_jobs WHERE status IN (?, ?, ?)`,
		StatusPending, StatusProbing, StatusTranscoding)
	if err != nil {
		return 0, err
	}
	var ids []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			rows.Close()
			return 0, err
		}
		ids = append(ids, id)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return 0, err
	}
	return s.Pause(ctx, ids, interrupt)
}

func (s *Service) ResumeAll(ctx context.Context) (int, error) {
	rows, err := s.store.DB.QueryContext(ctx, `SELECT id FROM import_jobs WHERE status = ?`, StatusPaused)
	if err != nil {
		return 0, err
	}
	var ids []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			rows.Close()
			return 0, err
		}
		ids = append(ids, id)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return 0, err
	}
	return s.Resume(ctx, ids)
}

func (s *Service) Pause(ctx context.Context, ids []string, interrupt bool) (int, error) {
	paused := 0
	for _, id := range ids {
		res, err := s.store.DB.ExecContext(ctx, `UPDATE import_jobs SET status = ?, progress = 0, error = '', updated_at = ?
			WHERE id = ? AND status = ?`, StatusPaused, time.Now().UnixMilli(), id, StatusPending)
		if err != nil {
			return paused, err
		}
		if affected, _ := res.RowsAffected(); affected > 0 {
			paused++
			continue
		}
		if !interrupt {
			continue
		}
		s.cancelRunning(id)
		res, err = s.store.DB.ExecContext(ctx, `UPDATE import_jobs SET status = ?, progress = 0, error = '', updated_at = ?
			WHERE id = ? AND status IN (?, ?)`, StatusPaused, time.Now().UnixMilli(), id, StatusProbing, StatusTranscoding)
		if err != nil {
			return paused, err
		}
		if affected, _ := res.RowsAffected(); affected > 0 {
			paused++
			continue
		}
		var status string
		if err := s.store.DB.QueryRowContext(ctx, `SELECT status FROM import_jobs WHERE id = ?`, id).Scan(&status); err == nil && status == StatusPaused {
			paused++
		}
	}
	return paused, nil
}

func (s *Service) Resume(ctx context.Context, ids []string) (int, error) {
	resumed := 0
	for _, id := range ids {
		res, err := s.store.DB.ExecContext(ctx, `UPDATE import_jobs SET status = ?, progress = 0, error = '', updated_at = ?
			WHERE id = ? AND status = ?`, StatusPending, time.Now().UnixMilli(), id, StatusPaused)
		if err != nil {
			return resumed, err
		}
		if affected, _ := res.RowsAffected(); affected > 0 {
			resumed++
		}
	}
	if resumed > 0 {
		s.Notify()
	}
	return resumed, nil
}

func (s *Service) ClearFinished(ctx context.Context) (int64, error) {
	res, err := s.store.DB.ExecContext(ctx, `DELETE FROM import_jobs WHERE status = ?`, StatusReady)
	if err != nil {
		return 0, err
	}
	affected, _ := res.RowsAffected()
	return affected, nil
}

func checkRecycleTarget(source string) error {
	if !strings.HasSuffix(strings.ToLower(source), ".failed") {
		return nil
	}
	target := source[:len(source)-len(".failed")]
	if _, err := os.Lstat(source); errors.Is(err, os.ErrNotExist) {
		return nil
	} else if err != nil {
		return fmt.Errorf("check recycle source: %w", err)
	}
	if _, err := os.Lstat(target); err == nil {
		return fmt.Errorf("%w: %s", ErrRecycleTargetExists, filepath.Base(target))
	} else if !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("check recycle target: %w", err)
	}
	return nil
}

func (s *Service) DeleteTasks(ctx context.Context, ids []string, mode string) (int, error) {
	if mode != "recycle" && mode != "discard" {
		return 0, errors.New("invalid delete mode")
	}
	if mode == "recycle" {
		for _, id := range ids {
			var source, status, trackID string
			err := s.store.DB.QueryRowContext(ctx, `SELECT source_path, status, COALESCE(track_id, '') FROM import_jobs WHERE id = ?`, id).
				Scan(&source, &status, &trackID)
			if errors.Is(err, sql.ErrNoRows) {
				continue
			}
			if err != nil {
				return 0, err
			}
			if status == StatusProbing || status == StatusTranscoding || status == StatusReady || trackID != "" || source == "" {
				continue
			}
			if err := checkRecycleTarget(source); err != nil {
				return 0, err
			}
		}
	}
	deleted := 0
	for _, id := range ids {
		var source, status, trackID string
		err := s.store.DB.QueryRowContext(ctx, `SELECT source_path, status, COALESCE(track_id, '') FROM import_jobs WHERE id = ?`, id).
			Scan(&source, &status, &trackID)
		if errors.Is(err, sql.ErrNoRows) {
			continue
		}
		if err != nil {
			return deleted, err
		}
		if status == StatusProbing || status == StatusTranscoding {
			s.cancelRunning(id)
			if err := s.store.DB.QueryRowContext(ctx, `SELECT source_path, status, COALESCE(track_id, '') FROM import_jobs WHERE id = ?`, id).
				Scan(&source, &status, &trackID); err != nil && !errors.Is(err, sql.ErrNoRows) {
				return deleted, err
			}
		}
		if status != StatusReady && trackID == "" && source != "" {
			if mode == "recycle" {
				if strings.HasSuffix(strings.ToLower(source), ".failed") {
					if err := checkRecycleTarget(source); err != nil {
						return deleted, err
					}
					target := source[:len(source)-len(".failed")]
					if err := os.Rename(source, target); err != nil && !errors.Is(err, os.ErrNotExist) {
						return deleted, fmt.Errorf("restore source: %w", err)
					}
				}
			} else if err := os.Remove(source); err != nil && !errors.Is(err, os.ErrNotExist) {
				return deleted, fmt.Errorf("remove source: %w", err)
			}
		}
		res, err := s.store.DB.ExecContext(ctx, `DELETE FROM import_jobs WHERE id = ?`, id)
		if err != nil {
			return deleted, err
		}
		if affected, _ := res.RowsAffected(); affected > 0 {
			deleted++
		}
	}
	return deleted, nil
}

func (s *Service) Retranscode(ctx context.Context, trackID string, meta *Metadata) error {
	return s.RetranscodeBitrate(ctx, trackID, meta, 0)
}

func (s *Service) RetranscodeBitrate(ctx context.Context, trackID string, meta *Metadata, bitrate int) error {
	if bitrate != 0 && (bitrate < 64 || bitrate > 320) {
		return errors.New("bitrate must be between 64 and 320")
	}
	track, err := s.catalog.Track(ctx, trackID)
	if err != nil {
		return err
	}
	if !track.OriginalKept {
		return ErrOriginalUnavailable
	}
	if track.OriginalStorage == "" || track.OriginalStorage == "local" {
		if track.OriginalPath == "" {
			return ErrOriginalUnavailable
		}
		if _, err := os.Stat(track.OriginalPath); err != nil {
			return ErrOriginalUnavailable
		}
	} else if track.OriginalKey == "" {
		return ErrOriginalUnavailable
	}
	var current int
	if err := s.store.DB.QueryRowContext(ctx, `SELECT COUNT(*) FROM playhead WHERE id = 1 AND track_id = ?`, trackID).Scan(&current); err != nil {
		return err
	}
	if current > 0 {
		return ErrTrackPlaying
	}
	var queued int
	if err := s.store.DB.QueryRowContext(ctx, `SELECT COUNT(*) FROM queue_items WHERE track_id = ?`, trackID).Scan(&queued); err != nil {
		return err
	}
	if queued > 0 {
		return ErrTrackQueued
	}
	if s.cacheGuard != nil {
		inWindow, err := s.cacheGuard.TrackInCacheWindow(ctx, trackID)
		if err != nil {
			return err
		}
		if inWindow {
			return ErrTrackInCacheWindow
		}
	}
	var running int
	if err := s.store.DB.QueryRowContext(ctx, `SELECT COUNT(*) FROM import_jobs WHERE track_id = ? AND status IN (?, ?, ?, ?)`,
		trackID, StatusPending, StatusPaused, StatusProbing, StatusTranscoding).Scan(&running); err != nil {
		return err
	}
	if running > 0 {
		return ErrAlreadyTranscoding
	}
	if s.transfers != nil {
		active, err := s.transfers.Active(ctx, trackID)
		if err != nil {
			return err
		}
		if active {
			return ErrTransferActive
		}
	}
	size := track.OriginalSizeBytes
	source := track.OriginalPath
	if size == 0 && source != "" {
		if info, err := os.Stat(source); err == nil {
			size = info.Size()
		}
	}
	if source == "" {
		source = track.OriginalKey
	}
	originalName := track.OriginalName
	if originalName == "" {
		originalName = track.Title
	}
	metadataJSON := ""
	if meta != nil {
		encoded, err := json.Marshal(meta)
		if err != nil {
			return err
		}
		metadataJSON = string(encoded)
	}
	now := time.Now().UnixMilli()
	_, err = s.store.DB.ExecContext(ctx, `INSERT INTO import_jobs
		(id, source_path, original_name, status, progress, size_bytes, track_id, bitrate, metadata_json, created_at, updated_at)
		VALUES (?, ?, ?, ?, 0, ?, ?, ?, ?, ?, ?)`,
		catalog.NewID(), source, originalName, StatusPending, size, trackID, bitrate, metadataJSON, now, now)
	if err != nil {
		return err
	}
	s.Notify()
	return nil
}

func (s *Service) RetranscodeDir(ctx context.Context, dirID int64) (int, int, error) {
	return s.RetranscodeDirBitrate(ctx, dirID, 0)
}

func (s *Service) RetranscodeDirBitrate(ctx context.Context, dirID int64, bitrate int) (int, int, error) {
	queued := 0
	skipped := 0
	offset := 0
	for {
		tracks, total, err := s.catalog.Tracks(ctx, &dirID, "", 500, offset)
		if err != nil {
			return queued, skipped, err
		}
		for _, track := range tracks {
			if !track.OriginalKept {
				continue
			}
			if err := s.RetranscodeBitrate(ctx, track.ID, nil, bitrate); err != nil {
				skipped++
				continue
			}
			queued++
		}
		offset += len(tracks)
		if len(tracks) == 0 || offset >= total {
			break
		}
	}
	return queued, skipped, nil
}

func (s *Service) RetranscodeTracks(ctx context.Context, ids []string, bitrate int) (int, []string, error) {
	queued := 0
	var skipped []string
	for _, id := range ids {
		if err := s.RetranscodeBitrate(ctx, id, nil, bitrate); err != nil {
			skipped = append(skipped, id)
			continue
		}
		queued++
	}
	return queued, skipped, nil
}

func (s *Service) nextPending(ctx context.Context) (*Job, error) {
	row := s.store.DB.QueryRowContext(ctx, `SELECT j.id, j.source_path, j.original_name, j.status, j.progress, j.size_bytes,
		j.dir_id, COALESCE(j.track_id, ''), j.bitrate, COALESCE(t.remote_state, ''), COALESCE(t.remote_error, ''),
		j.metadata_json, j.error, j.created_at, j.updated_at
		FROM import_jobs j LEFT JOIN tracks t ON t.id = j.track_id
		WHERE j.status = ? ORDER BY j.created_at, j.rowid LIMIT 1`, StatusPending)
	job, err := scanJob(row)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &job, nil
}

type scanner interface {
	Scan(dest ...any) error
}

func scanJob(row scanner) (Job, error) {
	var job Job
	var dirID sql.NullInt64
	err := row.Scan(&job.ID, &job.SourcePath, &job.OriginalName, &job.Status, &job.Progress,
		&job.SizeBytes, &dirID, &job.TrackID, &job.Bitrate, &job.RemoteState, &job.RemoteError,
		&job.MetadataJSON, &job.Error, &job.CreatedAt, &job.UpdatedAt)
	if dirID.Valid {
		id := dirID.Int64
		job.DirID = &id
	}
	return job, err
}

func (s *Service) setJob(ctx context.Context, id, status string, progress float64, errMessage string) {
	_, _ = s.store.DB.ExecContext(ctx, `UPDATE import_jobs SET status = ?, progress = ?, error = ?, updated_at = ?
		WHERE id = ?`, status, progress, errMessage, time.Now().UnixMilli(), id)
}

func (s *Service) setJobTrack(ctx context.Context, id, trackID string) {
	_, _ = s.store.DB.ExecContext(ctx, `UPDATE import_jobs SET track_id = ? WHERE id = ?`, trackID, id)
}

func (s *Service) setJobBitrate(ctx context.Context, id string, bitrate int) {
	_, _ = s.store.DB.ExecContext(ctx, `UPDATE import_jobs SET bitrate = ?, updated_at = ? WHERE id = ?`, bitrate, time.Now().UnixMilli(), id)
}

func (s *Service) removeOriginalDir(trackID, originalPath string) {
	if dir := catalog.OriginalDir(s.cfg.DataDir, trackID, originalPath); dir != "" {
		_ = os.RemoveAll(dir)
	}
}

func (s *Service) process(ctx context.Context, job Job) {
	settingsValue, err := settings.Load(ctx, s.store.DB)
	if err != nil {
		s.fail(ctx, job, err)
		return
	}
	bitrate := settingsValue.Bitrate
	if job.Bitrate > 0 {
		bitrate = job.Bitrate
	}
	s.setJob(ctx, job.ID, StatusProbing, 0, "")

	isRetranscode := job.TrackID != ""
	var existing catalog.Track
	var cleanupInput func()
	inputPath := job.SourcePath
	ingestOriginal := ""
	ingestCommitted := false
	if !isRetranscode {
		ingestOriginal = job.SourcePath
		staged, err := s.stageIngested(ctx, job.ID, job.SourcePath)
		if err != nil {
			s.fail(ctx, job, err)
			return
		}
		job.SourcePath = staged
		inputPath = staged
		defer func() {
			if !ingestCommitted {
				s.restoreIngested(ctx, job.ID, ingestOriginal, staged)
			}
		}()
	}
	if isRetranscode {
		existing, err = s.catalog.Track(ctx, job.TrackID)
		if err != nil {
			s.fail(ctx, job, err)
			return
		}
		var current int
		if err := s.store.DB.QueryRowContext(ctx, `SELECT COUNT(*) FROM playhead WHERE id = 1 AND track_id = ?`, job.TrackID).Scan(&current); err != nil {
			s.fail(ctx, job, err)
			return
		}
		if current > 0 {
			s.fail(ctx, job, ErrTrackPlaying)
			return
		}
		inputPath, cleanupInput, err = s.originalPath(ctx, existing)
		if err != nil {
			s.fail(ctx, job, err)
			return
		}
		defer cleanupInput()
	}
	if _, err := os.Stat(inputPath); err != nil {
		s.fail(ctx, job, errors.New("原始文件不存在"))
		return
	}
	probe := probeResult{}
	if err := s.withResource(ctx, func() error {
		var probeErr error
		probe, probeErr = probeFile(ctx, s.cfg.FFprobe, inputPath)
		return probeErr
	}); err != nil {
		if ctx.Err() != nil {
			s.pauseCanceled(ctx, job)
			return
		}
		s.fail(ctx, job, err)
		return
	}
	bitrate = effectiveBitrate(bitrate, probe.SourceBitrate)
	s.setJobBitrate(ctx, job.ID, bitrate)
	if probe.Title == "" {
		probe.Title = fallbackTitle(job.OriginalName)
	}
	if isRetranscode {
		if job.MetadataJSON != "" {
			var meta Metadata
			if json.Unmarshal([]byte(job.MetadataJSON), &meta) == nil {
				probe.Title = strings.TrimSpace(meta.Title)
				probe.Artist = strings.TrimSpace(meta.Artist)
				probe.Album = strings.TrimSpace(meta.Album)
			}
		}
		if probe.Title == "" {
			probe.Title = existing.Title
		}
	}
	if ctx.Err() != nil {
		s.pauseCanceled(ctx, job)
		return
	}

	trackID := job.TrackID
	if trackID == "" {
		trackID = catalog.NewID()
	}
	var dirID int64
	var libraryRel string
	if isRetranscode {
		dirID = existing.DirID
		dirPath, err := s.catalog.DirPath(ctx, dirID)
		if err != nil {
			s.fail(ctx, job, err)
			return
		}
		nextVersion := existing.AudioVersion + 1
		if nextVersion < 2 {
			nextVersion = 2
		}
		libraryRel = filepath.ToSlash(filepath.Join(dirPath, trackID+"-v"+strconv.FormatInt(nextVersion, 10)))
	} else {
		if job.DirID != nil {
			dirID = *job.DirID
		} else {
			dirID, err = s.catalog.DefaultDirID(ctx)
			if err != nil {
				s.fail(ctx, job, err)
				return
			}
		}
		dirPath, err := s.catalog.DirPath(ctx, dirID)
		if err != nil {
			s.fail(ctx, job, err)
			return
		}
		libraryRel = filepath.ToSlash(filepath.Join(dirPath, trackID))
	}

	tmpRoot := filepath.Join(s.cfg.DataDir, "tmp")
	tmpDir := filepath.Join(tmpRoot, trackID)
	_ = os.RemoveAll(tmpDir)
	if err := os.MkdirAll(tmpDir, 0o755); err != nil {
		s.fail(ctx, job, err)
		return
	}
	defer os.RemoveAll(tmpDir)

	keepOriginal := settingsValue.KeepOriginal || isRetranscode
	originalPath := ""
	sourceSHA := ""
	originalStorage := "local"
	originalKey := ""
	originalName := ""
	originalSize := int64(0)
	remoteSynced := false
	originalKept := false
	if isRetranscode {
		originalPath = existing.OriginalPath
		sourceSHA = existing.SourceSHA256
		originalStorage = existing.OriginalStorage
		originalKey = existing.OriginalKey
		originalName = existing.OriginalName
		originalSize = existing.OriginalSizeBytes
		remoteSynced = existing.RemoteSynced
		originalKept = existing.OriginalKept
	}
	if isRetranscode && originalPath != "" {
		if _, err := os.Stat(originalPath); err != nil {
			originalPath = ""
		}
	}
	uploadTarget := ""
	if isRetranscode {
		if existing.OriginalStorage != "" && existing.OriginalStorage != "local" {
			if _, err := findStorage(settingsValue, existing.OriginalStorage); err != nil {
				originalStorage = "local"
				originalKey = ""
			} else {
				uploadTarget = existing.OriginalStorage
			}
		}
	} else if keepOriginal && settingsValue.KeepOriginalStorage != "local" {
		uploadTarget = settingsValue.KeepOriginalStorage
	}
	if !isRetranscode && keepOriginal {
		ext := filepath.Ext(job.SourcePath)
		originalPath = filepath.Join(s.cfg.DataDir, "originals", trackID, "original"+ext)
		if err := os.MkdirAll(filepath.Dir(originalPath), 0o755); err != nil {
			s.fail(ctx, job, err)
			return
		}
		hash, err := copyWithSHA(job.SourcePath, originalPath)
		if err != nil {
			s.removeOriginalDir(trackID, originalPath)
			if ctx.Err() != nil {
				s.pauseCanceled(ctx, job)
			} else {
				s.fail(ctx, job, err)
			}
			return
		}
		sourceSHA = hash
		originalName = job.OriginalName
		if info, err := os.Stat(originalPath); err == nil {
			originalSize = info.Size()
		}
		originalKept = true
	}
	canonicalCreated := false
	if ctx.Err() != nil {
		if originalPath != "" && (!isRetranscode || canonicalCreated) {
			s.removeOriginalDir(trackID, originalPath)
		}
		s.pauseCanceled(ctx, job)
		return
	}

	s.setJob(ctx, job.ID, StatusTranscoding, 0, "")
	singleThread := s.cfg.LowMemory || settingsValue.LowMemory.FFmpegSingleThread
	err = s.withResource(ctx, func() error {
		return runFFmpeg(ctx, s.cfg.FFmpeg, inputPath, tmpDir, bitrate, probe.DurationMS, func(progress float64) {
			s.setJob(ctx, job.ID, StatusTranscoding, progress, "")
		}, singleThread)
	})
	if err != nil {
		if originalPath != "" && (!isRetranscode || canonicalCreated) {
			s.removeOriginalDir(trackID, originalPath)
		}
		if ctx.Err() != nil {
			s.pauseCanceled(ctx, job)
		} else {
			s.fail(ctx, job, err)
		}
		return
	}
	segments, err := parsePlaylist(filepath.Join(tmpDir, "index.m3u8"))
	if err != nil {
		if originalPath != "" && (!isRetranscode || canonicalCreated) {
			s.removeOriginalDir(trackID, originalPath)
		}
		if ctx.Err() != nil {
			s.pauseCanceled(ctx, job)
		} else {
			s.fail(ctx, job, err)
		}
		return
	}
	if ctx.Err() != nil {
		if originalPath != "" && (!isRetranscode || canonicalCreated) {
			s.removeOriginalDir(trackID, originalPath)
		}
		s.pauseCanceled(ctx, job)
		return
	}
	if isRetranscode && originalKept && originalPath == "" {
		ext := filepath.Ext(existing.OriginalName)
		if ext == "" {
			ext = filepath.Ext(existing.OriginalKey)
		}
		if ext == "" {
			ext = filepath.Ext(inputPath)
		}
		dest := filepath.Join(s.cfg.DataDir, "originals", trackID, "original-"+catalog.NewID()+ext)
		if err := os.MkdirAll(filepath.Dir(dest), 0o755); err != nil {
			s.fail(ctx, job, err)
			return
		}
		hash, err := copyWithSHA(inputPath, dest)
		if err != nil {
			s.removeOriginalDir(trackID, dest)
			s.fail(ctx, job, err)
			return
		}
		if info, err := os.Stat(dest); err == nil {
			originalSize = info.Size()
		}
		originalPath = dest
		sourceSHA = hash
		canonicalCreated = true
	}
	durationMS := int64(0)
	for _, segment := range segments {
		durationMS += segment.DurationMS
	}

	libraryDir := filepath.Join(s.cfg.DataDir, "library", filepath.FromSlash(libraryRel))
	if err := os.MkdirAll(filepath.Dir(libraryDir), 0o755); err != nil {
		if originalPath != "" && (!isRetranscode || canonicalCreated) {
			s.removeOriginalDir(trackID, originalPath)
		}
		s.fail(ctx, job, err)
		return
	}
	var jobID int64
	if isRetranscode {
		oldLibraryDir := filepath.Join(s.cfg.DataDir, "library", filepath.FromSlash(existing.LibraryPath))
		var err error
		jobID, err = s.createFSJob(ctx, fsJobRetranscode, retranscodeJobPayload{
			TrackID: trackID, From: tmpDir, To: libraryDir,
			OldRel: existing.LibraryPath, ToRel: libraryRel, OldPath: oldLibraryDir,
			Canonical: func() string {
				if canonicalCreated {
					return originalPath
				}
				return ""
			}(),
		})
		if err != nil {
			s.fail(ctx, job, err)
			return
		}
	}
	if err := os.Rename(tmpDir, libraryDir); err != nil {
		s.finishFSJob(ctx, jobID)
		if originalPath != "" && (!isRetranscode || canonicalCreated) {
			s.removeOriginalDir(trackID, originalPath)
		}
		s.fail(ctx, job, err)
		return
	}
	if ctx.Err() != nil {
		_ = os.RemoveAll(libraryDir)
		s.finishFSJob(ctx, jobID)
		if originalPath != "" && (!isRetranscode || canonicalCreated) {
			s.removeOriginalDir(trackID, originalPath)
		}
		s.pauseCanceled(ctx, job)
		return
	}
	hlsSize := directorySize(libraryDir)
	remoteState := existing.RemoteState
	if !isRetranscode {
		remoteState = ""
		if uploadTarget != "" {
			remoteState = "pending"
		}
	}

	now := time.Now().UnixMilli()
	track := catalog.Track{
		ID:                trackID,
		DirID:             dirID,
		Title:             existing.Title,
		Artist:            existing.Artist,
		Album:             existing.Album,
		DurationMS:        durationMS,
		Bitrate:           bitrate,
		SampleRate:        48000,
		Channels:          2,
		SourceSHA256:      sourceSHA,
		OriginalPath:      originalPath,
		OriginalKept:      originalKept || originalPath != "",
		OriginalStorage:   originalStorage,
		OriginalKey:       originalKey,
		OriginalName:      originalName,
		OriginalSizeBytes: originalSize,
		RemoteSynced:      remoteSynced,
		RemoteState:       remoteState,
		SizeBytes:         hlsSize,
		Segments:          segments,
		SegmentCount:      len(segments),
		LibraryPath:       libraryRel,
		CreatedAt:         now,
		UpdatedAt:         now,
	}
	if isRetranscode {
		var current int
		playheadErr := s.store.DB.QueryRowContext(ctx, `SELECT COUNT(*) FROM playhead WHERE id = 1 AND track_id = ?`, job.TrackID).Scan(&current)
		latest, err := s.catalog.Track(ctx, job.TrackID)
		if playheadErr != nil || err != nil || current > 0 || latest.OriginalPath != existing.OriginalPath ||
			latest.OriginalStorage != existing.OriginalStorage || latest.SourceSHA256 != existing.SourceSHA256 {
			_ = os.RemoveAll(libraryDir)
			s.finishFSJob(ctx, jobID)
			if canonicalCreated {
				s.removeOriginalDir(trackID, originalPath)
			}
			switch {
			case playheadErr != nil:
				s.fail(ctx, job, playheadErr)
			case err != nil:
				s.fail(ctx, job, err)
			case current > 0:
				s.fail(ctx, job, ErrTrackPlaying)
			default:
				s.fail(ctx, job, ErrOriginalChanged)
			}
			return
		}
		oldLibraryDir := filepath.Join(s.cfg.DataDir, "library", filepath.FromSlash(existing.LibraryPath))
		replace := func() error {
			var deletes []string
			if existing.LibraryPath != libraryRel {
				deletes = append(deletes, oldLibraryDir)
			}
			return s.catalog.ReplaceTrackAudioWithDeletes(ctx, track, deletes)
		}
		var replaceErr error
		if s.cacheGuard != nil {
			replaceErr = s.cacheGuard.ReplaceAudioIfOutsideCacheWindow(ctx, job.TrackID, replace)
			if errors.Is(replaceErr, timeline.ErrTrackInCacheWindow) {
				replaceErr = ErrTrackInCacheWindow
			}
		} else {
			replaceErr = replace()
		}
		if replaceErr != nil {
			_ = os.RemoveAll(libraryDir)
			s.finishFSJob(ctx, jobID)
			if canonicalCreated {
				s.removeOriginalDir(trackID, originalPath)
			}
			s.fail(ctx, job, replaceErr)
			return
		}
		if s.audioDone != nil {
			s.audioDone(job.TrackID)
		}
		s.finishFSJob(ctx, jobID)
	} else {
		track.DirID = dirID
		track.Title = probe.Title
		track.Artist = probe.Artist
		track.Album = probe.Album
		if err := s.catalog.CreateTrack(ctx, track); err != nil {
			_ = os.RemoveAll(libraryDir)
			if originalPath != "" {
				s.removeOriginalDir(trackID, originalPath)
			}
			s.fail(ctx, job, err)
			return
		}
		ingestCommitted = true
		_ = os.Remove(job.SourcePath)
	}

	transferID := int64(0)
	queuedTransfer := false
	switch {
	case uploadTarget == "" || originalPath == "":
		_ = s.catalog.SetRemoteState(ctx, trackID, "", "")
	case s.transfers == nil:
		_ = s.catalog.SetRemoteState(ctx, trackID, "failed", "远端传输队列不可用")
	default:
		req := transfer.UploadRequest{
			TrackID:       trackID,
			TargetStorage: uploadTarget,
			SourcePath:    originalPath,
		}
		if isRetranscode {
			req.TargetKey = existing.OriginalKey
		}
		id, queued, queueErr := s.transfers.EnqueueUploadWithID(ctx, req)
		if queueErr != nil {
			_ = s.catalog.SetRemoteState(ctx, trackID, "failed", truncateError(queueErr))
		} else if !queued {
			_ = s.catalog.SetRemoteState(ctx, trackID, "failed", "该曲目已有传输任务")
		} else {
			transferID = id
			queuedTransfer = true
		}
	}

	s.setJob(ctx, job.ID, StatusReady, 100, "")
	s.setJobTrack(ctx, job.ID, trackID)
	if queuedTransfer && (s.cfg.LowMemory || settingsValue.LowMemory.SequentialImport) {
		slog.Info("import waiting for transfer", "job", job.ID, "track", trackID, "transfer", transferID)
		s.waitTransfer(ctx, trackID, transferID)
	}
}

func (s *Service) waitTransfer(ctx context.Context, trackID string, transferID int64) {
	started := time.Now()
	result, err := s.transfers.WaitAttempt(ctx, transferID)
	if err != nil {
		if ctx.Err() == nil {
			slog.Warn("wait transfer failed", "track", trackID, "transfer", transferID, "error", err)
		}
		return
	}
	elapsed := time.Since(started).Round(time.Millisecond)
	switch result.Outcome {
	case transfer.AttemptSucceeded:
		slog.Info("import transfer finished", "track", trackID, "transfer", transferID, "retries", result.Retries, "elapsed", elapsed)
	case transfer.AttemptPermanent:
		message := result.LastError
		if message == "" {
			message = "远端传输失败"
		}
		_ = s.catalog.SetRemoteState(context.WithoutCancel(ctx), trackID, "failed", truncateError(errors.New(message)))
		slog.Warn("import transfer failed", "track", trackID, "transfer", transferID, "retries", result.Retries, "error", message)
	case transfer.AttemptPaused:
		_ = s.catalog.SetRemoteState(context.WithoutCancel(ctx), trackID, "pending", "等待传输队列恢复")
		slog.Warn("import transfer paused", "track", trackID, "transfer", transferID, "retries", result.Retries)
	default:
		slog.Warn("import transfer missing", "track", trackID, "transfer", transferID, "outcome", result.Outcome)
	}
}

func truncateError(err error) string {
	if err == nil {
		return ""
	}
	message := err.Error()
	if len(message) > 1000 {
		message = message[:1000]
	}
	return message
}

func (s *Service) pauseCanceled(ctx context.Context, job Job) {
	s.setJob(context.WithoutCancel(ctx), job.ID, StatusPaused, 0, "")
}

func (s *Service) fail(ctx context.Context, job Job, cause error) {
	source := job.SourcePath
	if job.TrackID == "" && source != "" && !strings.HasSuffix(strings.ToLower(source), ".failed") {
		target := source + ".failed"
		if err := os.Rename(source, target); err == nil {
			source = target
		}
	}
	message := cause.Error()
	if len(message) > 1000 {
		message = message[:1000]
	}
	_, _ = s.store.DB.ExecContext(ctx, `UPDATE import_jobs SET status = ?, progress = 0, source_path = ?, error = ?, updated_at = ?
		WHERE id = ?`, StatusFailed, source, message, time.Now().UnixMilli(), job.ID)
}

func fallbackTitle(name string) string {
	name = strings.TrimSuffix(name, ".failed")
	name = strings.TrimSuffix(name, filepath.Ext(name))
	if strings.TrimSpace(name) == "" {
		return "未命名音频"
	}
	return name
}

func IsAudioFile(name string) bool {
	switch strings.ToLower(filepath.Ext(name)) {
	case ".mp3", ".flac", ".wav", ".m4a", ".aac", ".ogg", ".opus", ".wma", ".aiff", ".aif", ".alac", ".mp4":
		return true
	default:
		return false
	}
}

type probeOutput struct {
	Format struct {
		Duration string            `json:"duration"`
		BitRate  string            `json:"bit_rate"`
		Tags     map[string]string `json:"tags"`
	} `json:"format"`
	Streams []struct {
		CodecType  string            `json:"codec_type"`
		SampleRate string            `json:"sample_rate"`
		Channels   int               `json:"channels"`
		BitRate    string            `json:"bit_rate"`
		Tags       map[string]string `json:"tags"`
	} `json:"streams"`
}

type probeResult struct {
	Title         string
	Artist        string
	Album         string
	DurationMS    int64
	SampleRate    int
	Channels      int
	SourceBitrate int
}

func probeFile(ctx context.Context, ffprobe, path string) (probeResult, error) {
	probeCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	cmd := exec.CommandContext(probeCtx, ffprobe, "-v", "error",
		"-show_entries", "format=duration,bit_rate:format_tags:stream=codec_type,sample_rate,channels,bit_rate:stream_tags",
		"-of", "json", path)
	var stderr limitedBuffer
	stderr.limit = 8192
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		return probeResult{}, fmt.Errorf("读取音频元数据失败：%s", strings.TrimSpace(stderr.String()))
	}
	var parsed probeOutput
	if err := json.Unmarshal(out, &parsed); err != nil {
		return probeResult{}, fmt.Errorf("解析音频元数据失败：%w", err)
	}
	seconds, err := strconv.ParseFloat(parsed.Format.Duration, 64)
	if err != nil || seconds <= 0 {
		return probeResult{}, errors.New("音频时长无效")
	}
	result := probeResult{
		Title:         tagValue(parsed.Format.Tags, "title"),
		Artist:        tagValue(parsed.Format.Tags, "artist", "album_artist", "composer"),
		Album:         tagValue(parsed.Format.Tags, "album"),
		DurationMS:    int64(seconds * 1000),
		SourceBitrate: parseBitrateKbps(parsed.Format.BitRate),
	}
	for _, stream := range parsed.Streams {
		if stream.CodecType != "audio" {
			continue
		}
		result.SampleRate, _ = strconv.Atoi(stream.SampleRate)
		result.Channels = stream.Channels
		if source := parseBitrateKbps(stream.BitRate); source > 0 {
			result.SourceBitrate = source
		}
		if result.Title == "" {
			result.Title = tagValue(stream.Tags, "title")
		}
		if result.Artist == "" {
			result.Artist = tagValue(stream.Tags, "artist", "album_artist", "composer")
		}
		if result.Album == "" {
			result.Album = tagValue(stream.Tags, "album")
		}
		break
	}
	return result, nil
}

func parseBitrateKbps(raw string) int {
	bps, err := strconv.ParseInt(strings.TrimSpace(raw), 10, 64)
	if err != nil || bps <= 0 {
		return 0
	}
	return int((bps + 500) / 1000)
}

func effectiveBitrate(requested, source int) int {
	if requested <= 0 {
		requested = 128
	}
	if source > 0 && source < requested {
		requested = source
	}
	if requested < 8 {
		requested = 8
	}
	return requested
}

func tagValue(tags map[string]string, names ...string) string {
	for _, name := range names {
		for key, value := range tags {
			if strings.EqualFold(key, name) {
				if value = strings.TrimSpace(value); value != "" {
					return value
				}
			}
		}
	}
	return ""
}

func ffmpegArgs(source, dir string, bitrate int, singleThread bool) []string {
	args := []string{
		"-hide_banner", "-nostdin", "-y",
		"-i", source,
		"-map", "0:a:0", "-vn",
		"-c:a", "aac", "-b:a", fmt.Sprintf("%dk", bitrate),
		"-ar", "48000", "-ac", "2",
	}
	if singleThread {
		args = append(args, "-threads", "1")
	}
	return append(args,
		"-f", "hls",
		"-hls_time", "4",
		"-hls_playlist_type", "vod",
		"-hls_segment_type", "fmp4",
		"-hls_fmp4_init_filename", "init.mp4",
		"-hls_segment_filename", filepath.Join(dir, "seg_%05d.m4s"),
		"-hls_flags", "independent_segments+temp_file",
		"-hls_list_size", "0",
		"-progress", "pipe:1", "-nostats",
		filepath.Join(dir, "index.m3u8"),
	)
}

func runFFmpeg(ctx context.Context, ffmpeg, source, dir string, bitrate int, durationMS int64, onProgress func(float64), singleThread bool) error {
	args := ffmpegArgs(source, dir, bitrate, singleThread)
	cmd := exec.CommandContext(ctx, ffmpeg, args...)
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return err
	}
	var stderr limitedBuffer
	stderr.limit = 16384
	cmd.Stderr = &stderr
	if err := cmd.Start(); err != nil {
		return err
	}

	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		scanner := bufio.NewScanner(stdout)
		lastUpdate := time.Time{}
		for scanner.Scan() {
			key, value, ok := strings.Cut(scanner.Text(), "=")
			if !ok || (key != "out_time_us" && key != "out_time_ms") {
				continue
			}
			us, err := strconv.ParseInt(value, 10, 64)
			if err != nil || durationMS <= 0 {
				continue
			}
			pct := float64(us) / float64(durationMS*1000) * 100
			if pct < 5 {
				pct = 5
			}
			if pct > 95 {
				pct = 95
			}
			if onProgress != nil && time.Since(lastUpdate) > 700*time.Millisecond {
				onProgress(pct)
				lastUpdate = time.Now()
			}
		}
	}()
	err = cmd.Wait()
	wg.Wait()
	if err != nil {
		msg := strings.TrimSpace(stderr.String())
		if msg == "" {
			msg = err.Error()
		}
		return fmt.Errorf("转码失败：%s", msg)
	}
	return nil
}

func parsePlaylist(path string) ([]catalog.Segment, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("读取转码清单失败：%w", err)
	}
	var segments []catalog.Segment
	var pendingDuration float64
	for _, raw := range strings.Split(string(data), "\n") {
		line := strings.TrimSpace(raw)
		if line == "" {
			continue
		}
		if strings.HasPrefix(line, "#EXTINF:") {
			value := strings.TrimPrefix(line, "#EXTINF:")
			if idx := strings.IndexByte(value, ','); idx >= 0 {
				value = value[:idx]
			}
			pendingDuration, _ = strconv.ParseFloat(value, 64)
			continue
		}
		if strings.HasPrefix(line, "#") {
			continue
		}
		name := filepath.Base(line)
		if name == "init.mp4" || !strings.HasPrefix(name, "seg_") || !strings.HasSuffix(name, ".m4s") {
			continue
		}
		if pendingDuration <= 0 {
			return nil, errors.New("转码清单包含无效时长")
		}
		segments = append(segments, catalog.Segment{
			Name:       name,
			DurationMS: int64(pendingDuration*1000 + 0.5),
		})
		pendingDuration = 0
	}
	if len(segments) == 0 {
		return nil, errors.New("转码未生成音频分片")
	}
	return segments, nil
}

func copyWithSHA(source, target string) (string, error) {
	in, err := os.Open(source)
	if err != nil {
		return "", err
	}
	defer in.Close()
	out, err := os.Create(target)
	if err != nil {
		return "", err
	}
	defer out.Close()
	hash := sha256.New()
	if _, err := io.Copy(io.MultiWriter(out, hash), in); err != nil {
		return "", err
	}
	if err := out.Sync(); err != nil {
		return "", err
	}
	return hex.EncodeToString(hash.Sum(nil)), nil
}

type limitedBuffer struct {
	buf   bytes.Buffer
	limit int
}

func (b *limitedBuffer) Write(p []byte) (int, error) {
	remaining := b.limit - b.buf.Len()
	if remaining <= 0 {
		return len(p), nil
	}
	if len(p) > remaining {
		b.buf.Write(p[:remaining])
	} else {
		b.buf.Write(p)
	}
	return len(p), nil
}

func (b *limitedBuffer) String() string {
	return b.buf.String()
}
