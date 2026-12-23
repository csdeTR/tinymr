package transfer

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/csdeTR/tinymr/internal/catalog"
	"github.com/csdeTR/tinymr/internal/remote"
	"github.com/csdeTR/tinymr/internal/settings"
	"github.com/csdeTR/tinymr/internal/store"
)

type fakeRemote struct {
	mu       sync.Mutex
	objects  map[string][]byte
	putErr   error
	puts     int
	truncate int
	putHook  func(context.Context) error
}

func newFakeRemote() *fakeRemote {
	return &fakeRemote{objects: make(map[string][]byte)}
}

func (f *fakeRemote) Test(context.Context) error { return nil }

func (f *fakeRemote) Put(ctx context.Context, key string, body io.Reader, size int64, contentType string) error {
	f.mu.Lock()
	hook := f.putHook
	if f.putErr != nil {
		err := f.putErr
		f.puts++
		f.mu.Unlock()
		return err
	}
	f.mu.Unlock()
	if hook != nil {
		if err := hook(ctx); err != nil {
			return err
		}
	}
	data, err := io.ReadAll(body)
	if err != nil {
		return err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.truncate > 0 && len(data) > f.truncate {
		data = data[:f.truncate]
	}
	f.puts++
	f.objects[key] = data
	return nil
}

func (f *fakeRemote) Get(_ context.Context, key string) (io.ReadCloser, int64, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	data, ok := f.objects[key]
	if !ok {
		return nil, 0, remote.ErrNotFound
	}
	copy := append([]byte(nil), data...)
	return io.NopCloser(bytes.NewReader(copy)), int64(len(copy)), nil
}

func (f *fakeRemote) Stat(_ context.Context, key string) (remote.Object, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	data, ok := f.objects[key]
	if !ok {
		return remote.Object{}, remote.ErrNotFound
	}
	return remote.Object{Key: key, Size: int64(len(data))}, nil
}

func (f *fakeRemote) List(_ context.Context, prefix string) ([]remote.Object, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []remote.Object
	for key, data := range f.objects {
		if strings.HasPrefix(key, prefix) {
			out = append(out, remote.Object{Key: key, Size: int64(len(data))})
		}
	}
	return out, nil
}

func (f *fakeRemote) Delete(_ context.Context, key string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	delete(f.objects, key)
	return nil
}

func (f *fakeRemote) has(key string) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	_, ok := f.objects[key]
	return ok
}

func (f *fakeRemote) putCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.puts
}

type transferEnv struct {
	q       *Queue
	store   *store.Store
	catalog *catalog.Catalog
	dataDir string
	fakes   map[string]*fakeRemote
}

func setupTransfer(t *testing.T) *transferEnv {
	t.Helper()
	ctx := context.Background()
	dataDir := t.TempDir()
	st, err := store.Open(ctx, filepath.Join(dataDir, "tinymr.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	cat := catalog.New(st)
	cfg := settings.Default()
	cfg.Storages = append(cfg.Storages,
		settings.Storage{ID: "remotea", Type: "s3", Endpoint: "https://a.example.com", Bucket: "bucket", AccessKey: "key", SecretKey: "secret"},
		settings.Storage{ID: "remoteb", Type: "s3", Endpoint: "https://b.example.com", Bucket: "bucket", AccessKey: "key", SecretKey: "secret"},
	)
	if err := settings.Save(ctx, st.DB, cfg); err != nil {
		t.Fatal(err)
	}
	fakes := map[string]*fakeRemote{"remotea": newFakeRemote(), "remoteb": newFakeRemote()}
	q := New(Config{
		DataDir:     dataDir,
		Store:       st,
		Catalog:     cat,
		Workers:     1,
		MaxAttempts: 3,
		BackoffBase: 10 * time.Millisecond,
		NewRemote: func(storage settings.Storage) (remote.Client, error) {
			fake := fakes[storage.ID]
			if fake == nil {
				return nil, errors.New("no fake")
			}
			return fake, nil
		},
	})
	return &transferEnv{q: q, store: st, catalog: cat, dataDir: dataDir, fakes: fakes}
}

func (e *transferEnv) start(t *testing.T) {
	t.Helper()
	if err := e.q.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(e.q.Stop)
}

func (e *transferEnv) addLocalTrack(t *testing.T, id string) catalog.Track {
	t.Helper()
	ctx := context.Background()
	dirID, err := e.catalog.DefaultDirID(ctx)
	if err != nil {
		t.Fatal(err)
	}
	originalDir := filepath.Join(e.dataDir, "originals", id)
	if err := os.MkdirAll(originalDir, 0o755); err != nil {
		t.Fatal(err)
	}
	originalPath := filepath.Join(originalDir, "original.mp3")
	if err := os.WriteFile(originalPath, []byte("0123456789"), 0o644); err != nil {
		t.Fatal(err)
	}
	track := catalog.Track{
		ID: id, DirID: dirID, Title: id, OriginalName: "song.mp3",
		OriginalPath: originalPath, OriginalKept: true, OriginalStorage: "local",
		OriginalSizeBytes: 10, LibraryPath: "default/" + id, CreatedAt: 1, UpdatedAt: 1,
	}
	if err := e.catalog.CreateTrack(ctx, track); err != nil {
		t.Fatal(err)
	}
	return track
}

func (e *transferEnv) addRemoteTrack(t *testing.T, id, storageID string) catalog.Track {
	t.Helper()
	ctx := context.Background()
	dirID, err := e.catalog.DefaultDirID(ctx)
	if err != nil {
		t.Fatal(err)
	}
	key := "originals/" + id + "/original.mp3"
	e.fakes[storageID].mu.Lock()
	e.fakes[storageID].objects[key] = []byte("0123456789")
	e.fakes[storageID].mu.Unlock()
	track := catalog.Track{
		ID: id, DirID: dirID, Title: id, OriginalName: "song.mp3",
		OriginalKept: true, OriginalStorage: storageID, OriginalKey: key,
		OriginalSizeBytes: 10, RemoteSynced: true, LibraryPath: "default/" + id, CreatedAt: 1, UpdatedAt: 1,
	}
	if err := e.catalog.CreateTrack(ctx, track); err != nil {
		t.Fatal(err)
	}
	return track
}

func waitFor(t *testing.T, timeout time.Duration, check func() bool) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if check() {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("condition was not met before timeout")
}

func TestUploadSuccessClearsLocal(t *testing.T) {
	env := setupTransfer(t)
	env.start(t)
	track := env.addLocalTrack(t, "t1")
	queued, err := env.q.EnqueueUpload(context.Background(), UploadRequest{TrackID: track.ID, TargetStorage: "remotea"})
	if err != nil || !queued {
		t.Fatalf("enqueue = %v, %v", queued, err)
	}
	waitFor(t, 5*time.Second, func() bool {
		loaded, err := env.catalog.Track(context.Background(), track.ID)
		if err != nil || !loaded.RemoteSynced || loaded.OriginalStorage != "remotea" || loaded.OriginalPath != "" {
			return false
		}
		if !env.fakes["remotea"].has("originals/t1/original.mp3") {
			return false
		}
		_, err = os.Stat(track.OriginalPath)
		return errors.Is(err, os.ErrNotExist)
	})
	if !env.fakes["remotea"].has("originals/t1/original.mp3") {
		t.Fatal("remote object missing")
	}
	if _, err := os.Stat(track.OriginalPath); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("local original still exists: %v", err)
	}
	var count int
	var state string
	if err := env.store.DB.QueryRow(`SELECT COUNT(*), COALESCE(MAX(state), '') FROM original_transfers`).Scan(&count, &state); err != nil {
		t.Fatal(err)
	}
	if count != 1 || state != "done" {
		t.Fatalf("transfers count = %d state = %q", count, state)
	}
	summary, err := env.q.StatusAll(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if summary.Done != 1 || len(summary.Items) != 1 || summary.Items[0].State != StateDone {
		t.Fatalf("unexpected summary: %+v", summary)
	}
}

func TestRemoveDoneTransferKeepsTrackState(t *testing.T) {
	env := setupTransfer(t)
	env.start(t)
	track := env.addLocalTrack(t, "t1done")
	if _, err := env.q.EnqueueUpload(context.Background(), UploadRequest{TrackID: track.ID, TargetStorage: "remotea"}); err != nil {
		t.Fatal(err)
	}
	waitFor(t, 5*time.Second, func() bool {
		var state string
		_ = env.store.DB.QueryRow(`SELECT state FROM original_transfers WHERE track_id = ?`, track.ID).Scan(&state)
		return state == "done"
	})
	var id int64
	if err := env.store.DB.QueryRow(`SELECT id FROM original_transfers WHERE track_id = ?`, track.ID).Scan(&id); err != nil {
		t.Fatal(err)
	}
	if _, err := env.q.Remove(context.Background(), []int64{id}); err != nil {
		t.Fatal(err)
	}
	loaded, err := env.catalog.Track(context.Background(), track.ID)
	if err != nil {
		t.Fatal(err)
	}
	if loaded.RemoteState != "done" || !loaded.RemoteSynced {
		t.Fatalf("track state was cleared by history removal: %+v", loaded)
	}
	var count int
	if err := env.store.DB.QueryRow(`SELECT COUNT(*) FROM original_transfers WHERE track_id = ?`, track.ID).Scan(&count); err != nil {
		t.Fatal(err)
	}
	if count != 0 {
		t.Fatalf("done transfer still present: %d", count)
	}
}

func TestClearAllDoneKeepsTrackState(t *testing.T) {
	env := setupTransfer(t)
	env.start(t)
	track := env.addLocalTrack(t, "t1cleardone")
	if _, err := env.q.EnqueueUpload(context.Background(), UploadRequest{TrackID: track.ID, TargetStorage: "remotea"}); err != nil {
		t.Fatal(err)
	}
	waitFor(t, 5*time.Second, func() bool {
		var state string
		_ = env.store.DB.QueryRow(`SELECT state FROM original_transfers WHERE track_id = ?`, track.ID).Scan(&state)
		return state == "done"
	})
	if _, err := env.store.DB.Exec(`INSERT INTO original_transfers
		(track_id, kind, target_storage, target_key, state, created_at, updated_at)
		VALUES ('t1failed', 'migrate', 'remotea', 'originals/t1failed/original.mp3', 'failed', 1, 1)`); err != nil {
		t.Fatal(err)
	}
	removed, err := env.q.ClearAllDone(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if removed != 1 {
		t.Fatalf("removed = %d, want 1", removed)
	}
	loaded, err := env.catalog.Track(context.Background(), track.ID)
	if err != nil {
		t.Fatal(err)
	}
	if loaded.RemoteState != "done" || !loaded.RemoteSynced {
		t.Fatalf("track state was cleared with done history: %+v", loaded)
	}
	var done, failed int
	if err := env.store.DB.QueryRow(`SELECT
		SUM(CASE WHEN state = 'done' THEN 1 ELSE 0 END),
		SUM(CASE WHEN state = 'failed' THEN 1 ELSE 0 END)
		FROM original_transfers`).Scan(&done, &failed); err != nil {
		t.Fatal(err)
	}
	if done != 0 || failed != 1 {
		t.Fatalf("remaining done=%d failed=%d", done, failed)
	}
}

func TestUploadRetriesTransientFailure(t *testing.T) {
	env := setupTransfer(t)
	fake := env.fakes["remotea"]
	fake.putErr = errors.New("temporary network error")
	track := env.addLocalTrack(t, "t2")
	env.start(t)
	if _, err := env.q.EnqueueUpload(context.Background(), UploadRequest{TrackID: track.ID, TargetStorage: "remotea"}); err != nil {
		t.Fatal(err)
	}
	waitFor(t, 5*time.Second, func() bool {
		return fake.putCount() >= 1
	})
	fake.mu.Lock()
	fake.putErr = nil
	fake.mu.Unlock()
	waitFor(t, 5*time.Second, func() bool {
		loaded, err := env.catalog.Track(context.Background(), track.ID)
		return err == nil && loaded.RemoteSynced
	})
}

func TestUploadPermanentFailureKeepsLocal(t *testing.T) {
	env := setupTransfer(t)
	env.fakes["remotea"].putErr = &remote.OpError{Op: "put", Status: 403, Err: errors.New("denied")}
	track := env.addLocalTrack(t, "t3")
	env.start(t)
	if _, err := env.q.EnqueueUpload(context.Background(), UploadRequest{TrackID: track.ID, TargetStorage: "remotea"}); err != nil {
		t.Fatal(err)
	}
	waitFor(t, 5*time.Second, func() bool {
		loaded, err := env.catalog.Track(context.Background(), track.ID)
		return err == nil && loaded.RemoteState == "failed" && !loaded.RemoteSynced
	})
	loaded, err := env.catalog.Track(context.Background(), track.ID)
	if err != nil {
		t.Fatal(err)
	}
	if loaded.RemoteState != "failed" || loaded.RemoteSynced {
		t.Fatalf("unexpected track state: %+v", loaded)
	}
	if _, err := os.Stat(track.OriginalPath); err != nil {
		t.Fatalf("local original missing: %v", err)
	}
}

func TestMigrationMovesObjectAndDeletesSource(t *testing.T) {
	env := setupTransfer(t)
	track := env.addRemoteTrack(t, "t4", "remotea")
	env.start(t)
	if _, err := env.q.EnqueueMigration(context.Background(), MigrationRequest{
		TrackID: track.ID, SourceStorage: "remotea", SourceKey: track.OriginalKey, TargetStorage: "remoteb",
	}); err != nil {
		t.Fatal(err)
	}
	waitFor(t, 5*time.Second, func() bool {
		loaded, err := env.catalog.Track(context.Background(), track.ID)
		return err == nil && loaded.OriginalStorage == "remoteb" && loaded.RemoteSynced && !env.fakes["remotea"].has(track.OriginalKey)
	})
	if !env.fakes["remoteb"].has(track.OriginalKey) {
		t.Fatal("target object missing")
	}
	if env.fakes["remotea"].has(track.OriginalKey) {
		t.Fatal("source object was not deleted")
	}
}

func TestHoldCancelsRunningTransfer(t *testing.T) {
	env := setupTransfer(t)
	blocked := make(chan struct{})
	env.fakes["remotea"].putHook = func(ctx context.Context) error {
		select {
		case <-blocked:
			return nil
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	track := env.addLocalTrack(t, "t5")
	env.start(t)
	if _, err := env.q.EnqueueUpload(context.Background(), UploadRequest{TrackID: track.ID, TargetStorage: "remotea"}); err != nil {
		t.Fatal(err)
	}
	waitFor(t, 5*time.Second, func() bool {
		var state string
		_ = env.store.DB.QueryRow(`SELECT state FROM original_transfers WHERE track_id = ?`, track.ID).Scan(&state)
		return state == "running"
	})
	if err := env.q.Hold(context.Background(), []string{track.ID}); err != nil {
		t.Fatal(err)
	}
	var state string
	var cancel int
	if err := env.store.DB.QueryRow(`SELECT state, cancel_requested FROM original_transfers WHERE track_id = ?`, track.ID).Scan(&state, &cancel); err != nil {
		t.Fatal(err)
	}
	if state != "pending" || cancel != 1 {
		t.Fatalf("state=%s cancel=%d", state, cancel)
	}
	close(blocked)
	env.q.Stop()
	env.q.Release(context.Background(), []string{track.ID})
}

func TestStartupRecoveryResetsRunning(t *testing.T) {
	env := setupTransfer(t)
	now := time.Now().UnixMilli()
	if _, err := env.store.DB.Exec(`INSERT INTO original_transfers
		(track_id, kind, target_storage, target_key, state, attempts, created_at, updated_at)
		VALUES ('t6', 'upload', 'remotea', 'originals/t6/original.mp3', 'running', 3, ?, ?)`, now, now); err != nil {
		t.Fatal(err)
	}
	if err := env.q.recover(context.Background()); err != nil {
		t.Fatal(err)
	}
	var state string
	var attempts int
	if err := env.store.DB.QueryRow(`SELECT state, attempts FROM original_transfers WHERE track_id = 't6'`).Scan(&state, &attempts); err != nil {
		t.Fatal(err)
	}
	if state != "pending" || attempts != 3 {
		t.Fatalf("state=%s attempts=%d", state, attempts)
	}
}

func TestSizeMismatchBecomesPermanentFailure(t *testing.T) {
	env := setupTransfer(t)
	env.fakes["remotea"].truncate = 3
	track := env.addLocalTrack(t, "t7")
	env.start(t)
	if _, err := env.q.EnqueueUpload(context.Background(), UploadRequest{TrackID: track.ID, TargetStorage: "remotea"}); err != nil {
		t.Fatal(err)
	}
	waitFor(t, 5*time.Second, func() bool {
		loaded, err := env.catalog.Track(context.Background(), track.ID)
		return err == nil && loaded.RemoteState == "failed"
	})
	loaded, err := env.catalog.Track(context.Background(), track.ID)
	if err != nil {
		t.Fatal(err)
	}
	if loaded.RemoteState != "failed" {
		t.Fatalf("remote state = %q", loaded.RemoteState)
	}
	if _, err := os.Stat(track.OriginalPath); err != nil {
		t.Fatalf("local original missing: %v", err)
	}
}

func TestDeletedTrackDuringUploadDoesNotResurrect(t *testing.T) {
	env := setupTransfer(t)
	blocked := make(chan struct{})
	env.fakes["remotea"].putHook = func(context.Context) error {
		<-blocked
		return nil
	}
	track := env.addLocalTrack(t, "t8")
	env.start(t)
	if _, err := env.q.EnqueueUpload(context.Background(), UploadRequest{TrackID: track.ID, TargetStorage: "remotea"}); err != nil {
		t.Fatal(err)
	}
	waitFor(t, 5*time.Second, func() bool {
		var state string
		_ = env.store.DB.QueryRow(`SELECT state FROM original_transfers WHERE track_id = ?`, track.ID).Scan(&state)
		return state == "running"
	})
	if _, err := env.store.DB.Exec(`DELETE FROM tracks WHERE id = ?`, track.ID); err != nil {
		t.Fatal(err)
	}
	close(blocked)
	waitFor(t, 5*time.Second, func() bool {
		var count int
		_ = env.store.DB.QueryRow(`SELECT COUNT(*) FROM original_transfers WHERE track_id = ?`, track.ID).Scan(&count)
		return count == 0
	})
	if env.fakes["remotea"].has("originals/t8/original.mp3") {
		t.Fatal("uploaded object was not cleaned up")
	}
}

func TestRetirementRemovesStorageWhenIdle(t *testing.T) {
	env := setupTransfer(t)
	ctx := context.Background()
	if err := env.q.RetireStorage(ctx, "remotea", "remoteb"); err != nil {
		t.Fatal(err)
	}
	env.q.finalizeRetirement(ctx, "remotea")
	cfg, err := settings.Load(ctx, env.store.DB)
	if err != nil {
		t.Fatal(err)
	}
	for _, storage := range cfg.Storages {
		if storage.ID == "remotea" {
			t.Fatalf("retired storage still present: %+v", cfg.Storages)
		}
	}
	var count int
	if err := env.store.DB.QueryRowContext(ctx, `SELECT COUNT(*) FROM storage_retirements`).Scan(&count); err != nil {
		t.Fatal(err)
	}
	if count != 0 {
		t.Fatalf("retirement row remains: %d", count)
	}
}

func TestRetirementWaitsForPendingDeletes(t *testing.T) {
	env := setupTransfer(t)
	ctx := context.Background()
	if _, err := env.store.DB.ExecContext(ctx, `INSERT INTO pending_remote_deletes
		(track_id, title, storage_id, object_key, last_error, created_at, updated_at)
		VALUES ('t1', 'Title', 'remotea', 'originals/t1/original.mp3', 'failed', 1, 1)`); err != nil {
		t.Fatal(err)
	}
	if err := env.q.RetireStorage(ctx, "remotea", "remoteb"); err != nil {
		t.Fatal(err)
	}
	env.q.finalizeRetirement(ctx, "remotea")
	cfg, err := settings.Load(ctx, env.store.DB)
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, storage := range cfg.Storages {
		if storage.ID == "remotea" {
			found = true
		}
	}
	if !found {
		t.Fatal("storage removed while pending deletes remain")
	}
	if _, err := env.store.DB.ExecContext(ctx, `DELETE FROM pending_remote_deletes`); err != nil {
		t.Fatal(err)
	}
	env.q.finalizeRetirement(ctx, "remotea")
	cfg, err = settings.Load(ctx, env.store.DB)
	if err != nil {
		t.Fatal(err)
	}
	for _, storage := range cfg.Storages {
		if storage.ID == "remotea" {
			t.Fatal("storage not removed after pending deletes cleared")
		}
	}
}

func TestRetirementWaitsForReferencedTracks(t *testing.T) {
	env := setupTransfer(t)
	ctx := context.Background()
	env.addRemoteTrack(t, "retire1", "remotea")
	if err := env.q.RetireStorage(ctx, "remotea", "remoteb"); err != nil {
		t.Fatal(err)
	}
	env.q.finalizeRetirement(ctx, "remotea")
	cfg, err := settings.Load(ctx, env.store.DB)
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, storage := range cfg.Storages {
		if storage.ID == "remotea" {
			found = true
		}
	}
	if !found {
		t.Fatal("storage removed while track still references it")
	}
	if _, err := env.store.DB.ExecContext(ctx, `UPDATE tracks SET original_storage = 'remoteb', original_key = 'originals/retire1/original.mp3' WHERE id = 'retire1'`); err != nil {
		t.Fatal(err)
	}
	env.q.finalizeRetirement(ctx, "remotea")
	cfg, err = settings.Load(ctx, env.store.DB)
	if err != nil {
		t.Fatal(err)
	}
	for _, storage := range cfg.Storages {
		if storage.ID == "remotea" {
			t.Fatal("storage not removed after references cleared")
		}
	}
}

func TestMoveLocalToRemote(t *testing.T) {
	env := setupTransfer(t)
	track := env.addLocalTrack(t, "moveup")
	env.start(t)
	if _, err := env.q.EnqueueMove(context.Background(), MoveRequest{TrackID: track.ID, TargetStorage: "remotea"}); err != nil {
		t.Fatal(err)
	}
	waitFor(t, 5*time.Second, func() bool {
		loaded, err := env.catalog.Track(context.Background(), track.ID)
		if err != nil || loaded.OriginalStorage != "remotea" || !loaded.RemoteSynced || loaded.OriginalPath != "" {
			return false
		}
		if !env.fakes["remotea"].has("originals/moveup/original.mp3") {
			return false
		}
		_, err = os.Stat(track.OriginalPath)
		return errors.Is(err, os.ErrNotExist)
	})
	if !env.fakes["remotea"].has("originals/moveup/original.mp3") {
		t.Fatal("target object missing")
	}
	if _, err := os.Stat(track.OriginalPath); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("local original still exists: %v", err)
	}
}

func TestMoveRemoteToLocal(t *testing.T) {
	env := setupTransfer(t)
	track := env.addRemoteTrack(t, "movedown", "remotea")
	env.start(t)
	if _, err := env.q.EnqueueMove(context.Background(), MoveRequest{TrackID: track.ID, TargetStorage: "local"}); err != nil {
		t.Fatal(err)
	}
	waitFor(t, 5*time.Second, func() bool {
		loaded, err := env.catalog.Track(context.Background(), track.ID)
		if err != nil || loaded.OriginalStorage != "local" || loaded.OriginalPath == "" || loaded.RemoteSynced {
			return false
		}
		return !env.fakes["remotea"].has(track.OriginalKey)
	})
	loaded, err := env.catalog.Track(context.Background(), track.ID)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(loaded.OriginalPath); err != nil {
		t.Fatalf("local original missing: %v", err)
	}
	if env.fakes["remotea"].has(track.OriginalKey) {
		t.Fatal("remote source was not deleted")
	}
}

func TestMoveRejectedWhileTranscodeActive(t *testing.T) {
	env := setupTransfer(t)
	ctx := context.Background()
	track := env.addLocalTrack(t, "busy")
	if _, err := env.store.DB.ExecContext(ctx, `INSERT INTO import_jobs
		(id, source_path, original_name, status, track_id, created_at, updated_at)
		VALUES ('job-busy', 'x', 'x.mp3', 'pending', ?, 1, 1)`, track.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := env.q.EnqueueMove(ctx, MoveRequest{TrackID: track.ID, TargetStorage: "remotea"}); !errors.Is(err, ErrJobActive) {
		t.Fatalf("enqueue move error = %v", err)
	}
	result, err := env.q.EnqueueMoveAll(ctx, "local", "remotea")
	if err != nil {
		t.Fatal(err)
	}
	if result.SkipReasons[SkipTrackBusy] != 1 || result.Queued != 0 {
		t.Fatalf("unexpected move all result: %+v", result)
	}
}

func TestMoveSameStorageRejected(t *testing.T) {
	env := setupTransfer(t)
	track := env.addLocalTrack(t, "same")
	if _, err := env.q.EnqueueMove(context.Background(), MoveRequest{TrackID: track.ID, TargetStorage: "local"}); err == nil {
		t.Fatal("expected same storage error")
	}
	active, err := env.q.Active(context.Background(), track.ID)
	if err != nil || active {
		t.Fatalf("active=%v err=%v", active, err)
	}
}
