package library

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/csdeTR/tinymr/internal/catalog"
	"github.com/csdeTR/tinymr/internal/remote"
	"github.com/csdeTR/tinymr/internal/settings"
	"github.com/csdeTR/tinymr/internal/store"
)

type fakeRemote struct {
	deleted []string
}

func (f *fakeRemote) Test(context.Context) error { return nil }
func (f *fakeRemote) Put(context.Context, string, io.Reader, int64, string) error {
	return nil
}
func (f *fakeRemote) Get(context.Context, string) (io.ReadCloser, int64, error) {
	return nil, 0, errors.New("not implemented")
}
func (f *fakeRemote) Stat(context.Context, string) (remote.Object, error) {
	return remote.Object{}, errors.New("not implemented")
}
func (f *fakeRemote) List(context.Context, string) ([]remote.Object, error) {
	return nil, nil
}
func (f *fakeRemote) Delete(_ context.Context, key string) error {
	f.deleted = append(f.deleted, key)
	return nil
}
func (f *fakeRemote) Modified() time.Time { return time.Time{} }

func setupLibrary(t *testing.T) (*Manager, *catalog.Catalog, string) {
	t.Helper()
	ctx := context.Background()
	dataDir := t.TempDir()
	st, err := store.Open(ctx, filepath.Join(dataDir, "tinymr.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	cat := catalog.New(st)
	return New(dataDir, st, cat), cat, dataDir
}

func addTrack(t *testing.T, cat *catalog.Catalog, dataDir string, dir catalog.Dir, id string) catalog.Track {
	t.Helper()
	rel := filepath.ToSlash(filepath.Join(dir.Path, id))
	physical := filepath.Join(dataDir, "library", filepath.FromSlash(rel))
	if err := os.MkdirAll(physical, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(physical, "index.m3u8"), []byte("#EXTM3U\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	track := catalog.Track{
		ID: id, DirID: dir.ID, Title: id, DurationMS: 1000, Bitrate: 128,
		SampleRate: 48000, Channels: 2,
		Segments:     []catalog.Segment{{Name: "seg_00000.m4s", DurationMS: 1000}},
		SegmentCount: 1, LibraryPath: rel, CreatedAt: 1, UpdatedAt: 1,
	}
	if err := cat.CreateTrack(context.Background(), track); err != nil {
		t.Fatal(err)
	}
	return track
}

func TestMoveAndMergeDirectories(t *testing.T) {
	ctx := context.Background()
	manager, cat, dataDir := setupLibrary(t)
	a, err := cat.CreateDir(ctx, nil, "A")
	if err != nil {
		t.Fatal(err)
	}
	b, err := cat.CreateDir(ctx, &a.ID, "B")
	if err != nil {
		t.Fatal(err)
	}
	target, err := cat.CreateDir(ctx, nil, "Target")
	if err != nil {
		t.Fatal(err)
	}
	track := addTrack(t, cat, dataDir, b, "track1")

	moved, _, err := manager.MoveDir(ctx, a.ID, "A2", nil)
	if err != nil {
		t.Fatal(err)
	}
	if moved.Path != "A2" {
		t.Fatalf("moved path = %q", moved.Path)
	}
	updated, err := cat.Track(ctx, track.ID)
	if err != nil {
		t.Fatal(err)
	}
	if updated.LibraryPath != "A2/B/track1" {
		t.Fatalf("library path = %q", updated.LibraryPath)
	}
	if _, err := os.Stat(filepath.Join(dataDir, "library", "A2", "B", "track1")); err != nil {
		t.Fatal(err)
	}

	child, err := cat.Dir(ctx, b.ID)
	if err != nil {
		t.Fatal(err)
	}
	if child.Path != "A2/B" {
		t.Fatalf("child path = %q", child.Path)
	}
	if _, _, err := manager.MoveDir(ctx, a.ID, "A2", &child.ID); !errors.Is(err, catalog.ErrDirCycle) {
		t.Fatalf("cycle move error = %v", err)
	}

	count, _, err := manager.DeleteDir(ctx, a.ID, "merge", &target.ID)
	if err != nil {
		t.Fatal(err)
	}
	if count != 1 {
		t.Fatalf("merged tracks = %d", count)
	}
	updated, err = cat.Track(ctx, track.ID)
	if err != nil {
		t.Fatal(err)
	}
	if updated.DirID != target.ID || updated.LibraryPath != "Target/track1" {
		t.Fatalf("merged track = %+v", updated)
	}
	if _, err := os.Stat(filepath.Join(dataDir, "library", "Target", "track1")); err != nil {
		t.Fatal(err)
	}
	if _, err := cat.Dir(ctx, a.ID); !errors.Is(err, catalog.ErrNotFound) {
		t.Fatalf("source dir still exists: %v", err)
	}
}

func TestDirectoryRootParentConstraints(t *testing.T) {
	ctx := context.Background()
	manager, cat, _ := setupLibrary(t)
	defaultID, err := cat.DefaultDirID(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := cat.CreateChildDir(ctx, nil, "bad-root"); !errors.Is(err, catalog.ErrParentRequired) {
		t.Fatalf("root child create error = %v", err)
	}
	missing := int64(99999)
	if _, err := cat.CreateChildDir(ctx, &missing, "bad-parent"); !errors.Is(err, catalog.ErrParentInvalid) {
		t.Fatalf("missing parent create error = %v", err)
	}
	nested, err := cat.CreateChildDir(ctx, &defaultID, "nested")
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := manager.MoveDir(ctx, nested.ID, "nested", nil); !errors.Is(err, catalog.ErrParentRequired) {
		t.Fatalf("nested move to root error = %v", err)
	}
	if _, _, err := manager.MoveDir(ctx, nested.ID, "nested", &missing); !errors.Is(err, catalog.ErrParentInvalid) {
		t.Fatalf("missing parent move error = %v", err)
	}
	legacyRoot, err := cat.CreateDir(ctx, nil, "legacy-root")
	if err != nil {
		t.Fatal(err)
	}
	renamed, _, err := manager.MoveDir(ctx, legacyRoot.ID, "legacy-renamed", nil)
	if err != nil {
		t.Fatalf("legacy root rename: %v", err)
	}
	if renamed.Path != "legacy-renamed" {
		t.Fatalf("legacy root path = %q", renamed.Path)
	}
	if _, _, err := manager.MoveDir(ctx, legacyRoot.ID, "legacy-renamed", &defaultID); err != nil {
		t.Fatalf("legacy root move under default: %v", err)
	}
}

func TestMoveDirRejectsSystemDirParent(t *testing.T) {
	ctx := context.Background()
	manager, cat, _ := setupLibrary(t)
	defaultID, err := cat.DefaultDirID(ctx)
	if err != nil {
		t.Fatal(err)
	}
	parent, err := cat.CreateDir(ctx, nil, "Parent")
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := manager.MoveDir(ctx, defaultID, "default", &parent.ID); !errors.Is(err, catalog.ErrSystemDir) {
		t.Fatalf("system dir move error = %v", err)
	}
	dir, err := cat.Dir(ctx, defaultID)
	if err != nil {
		t.Fatal(err)
	}
	if dir.ParentID != nil {
		t.Fatalf("system dir parent = %v", *dir.ParentID)
	}
}

func TestDeleteDirClearsImportJobs(t *testing.T) {
	ctx := context.Background()
	manager, cat, _ := setupLibrary(t)
	delDir, err := cat.CreateDir(ctx, nil, "DeleteMe")
	if err != nil {
		t.Fatal(err)
	}
	mergeDir, err := cat.CreateDir(ctx, nil, "MergeMe")
	if err != nil {
		t.Fatal(err)
	}
	target, err := cat.CreateDir(ctx, nil, "Target")
	if err != nil {
		t.Fatal(err)
	}
	insertJob := func(status string, dirID int64) string {
		t.Helper()
		id := catalog.NewID()
		if _, err := manager.store.DB.ExecContext(ctx, `INSERT INTO import_jobs
			(id, source_path, original_name, status, dir_id, created_at, updated_at)
			VALUES (?, ?, 'a.mp3', ?, ?, 0, 0)`, id, "/tmp/"+id+".mp3", status, dirID); err != nil {
			t.Fatal(err)
		}
		return id
	}
	pendingDelete := insertJob("pending", delDir.ID)
	readyDelete := insertJob("ready", delDir.ID)
	pendingMerge := insertJob("pending", mergeDir.ID)

	if _, _, err := manager.DeleteDir(ctx, delDir.ID, "delete", nil); err != nil {
		t.Fatalf("delete dir: %v", err)
	}
	if _, _, err := manager.DeleteDir(ctx, mergeDir.ID, "merge", &target.ID); err != nil {
		t.Fatalf("merge dir: %v", err)
	}
	check := func(id, status string, wantDir int64) {
		t.Helper()
		var gotStatus string
		var gotDir int64
		if err := manager.store.DB.QueryRowContext(ctx, `SELECT status, COALESCE(dir_id, 0) FROM import_jobs WHERE id = ?`, id).Scan(&gotStatus, &gotDir); err != nil {
			t.Fatal(err)
		}
		if gotStatus != status || gotDir != wantDir {
			t.Fatalf("%s = %s/%d, want %s/%d", id, gotStatus, gotDir, status, wantDir)
		}
	}
	check(pendingDelete, "failed", 0)
	check(readyDelete, "ready", 0)
	check(pendingMerge, "failed", 0)
}

func TestDeleteTracksClearsReferences(t *testing.T) {
	ctx := context.Background()
	manager, cat, dataDir := setupLibrary(t)
	dir, err := cat.CreateDir(ctx, nil, "A")
	if err != nil {
		t.Fatal(err)
	}
	track := addTrack(t, cat, dataDir, dir, "track1")
	pl, err := cat.CreatePlaylist(ctx, "P")
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := cat.AddPlaylistItems(ctx, pl.ID, []string{track.ID}, true); err != nil {
		t.Fatal(err)
	}
	if _, err := manager.store.DB.ExecContext(ctx, `INSERT INTO queue_items (position, track_id) VALUES (0, ?)`, track.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := manager.store.DB.ExecContext(ctx, `UPDATE playhead SET track_id = ?, playing = 1 WHERE id = 1`, track.ID); err != nil {
		t.Fatal(err)
	}

	deleted, playheadCleared, err := manager.DeleteTracks(ctx, []string{track.ID})
	if err != nil {
		t.Fatal(err)
	}
	if deleted != 1 || !playheadCleared {
		t.Fatalf("deleted = %d playhead = %v", deleted, playheadCleared)
	}
	if _, err := cat.Track(ctx, track.ID); !errors.Is(err, catalog.ErrNotFound) {
		t.Fatalf("track still exists: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dataDir, "library", "A", "track1")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("library files still exist: %v", err)
	}
	var count int
	if err := manager.store.DB.QueryRowContext(ctx, `SELECT COUNT(*) FROM queue_items WHERE track_id = ?`, track.ID).Scan(&count); err != nil {
		t.Fatal(err)
	}
	if count != 0 {
		t.Fatal("queue reference remains")
	}
	items, err := cat.PlaylistItems(ctx, pl.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(items) != 0 {
		t.Fatal("playlist reference remains")
	}
	var current string
	if err := manager.store.DB.QueryRowContext(ctx, `SELECT COALESCE(track_id, '') FROM playhead WHERE id = 1`).Scan(&current); err != nil {
		t.Fatal(err)
	}
	if current != "" {
		t.Fatalf("playhead track = %q", current)
	}
}

func setRemoteSettings(t *testing.T, manager *Manager, keep string, ids ...string) {
	t.Helper()
	cfg := settings.Default()
	for _, id := range ids {
		cfg.Storages = append(cfg.Storages, settings.Storage{ID: id, Type: "s3", Endpoint: "https://example.invalid", Bucket: "bucket"})
	}
	cfg.KeepOriginalStorage = keep
	if err := settings.Save(context.Background(), manager.store.DB, cfg); err != nil {
		t.Fatal(err)
	}
}

func TestDeleteLocalOriginalDoesNotTouchRemoteDefault(t *testing.T) {
	ctx := context.Background()
	manager, cat, dataDir := setupLibrary(t)
	dir, err := cat.CreateDir(ctx, nil, "A")
	if err != nil {
		t.Fatal(err)
	}
	track := addTrack(t, cat, dataDir, dir, "local1")
	track.OriginalKept = true
	track.OriginalStorage = "local"
	track.RemoteSynced = false
	if err := cat.UpdateOriginal(ctx, track); err != nil {
		t.Fatal(err)
	}
	setRemoteSettings(t, manager, "remote", "remote")
	manager.newRemote = func(settings.Storage) (remote.Client, error) {
		t.Fatal("remote client should not be used for a local original")
		return nil, nil
	}
	if _, _, err := manager.DeleteTracks(ctx, []string{track.ID}); err != nil {
		t.Fatal(err)
	}
	var pending int
	if err := manager.store.DB.QueryRowContext(ctx, `SELECT COUNT(*) FROM pending_remote_deletes`).Scan(&pending); err != nil {
		t.Fatal(err)
	}
	if pending != 0 {
		t.Fatalf("pending = %d", pending)
	}
}

func TestDeleteUsesTrackOriginalStorageOnly(t *testing.T) {
	ctx := context.Background()
	manager, cat, dataDir := setupLibrary(t)
	dir, err := cat.CreateDir(ctx, nil, "A")
	if err != nil {
		t.Fatal(err)
	}
	track := addTrack(t, cat, dataDir, dir, "remote1")
	track.OriginalKept = true
	track.OriginalStorage = "remote_a"
	track.OriginalKey = "originals/remote1/source.flac"
	track.RemoteSynced = true
	if err := cat.UpdateOriginal(ctx, track); err != nil {
		t.Fatal(err)
	}
	setRemoteSettings(t, manager, "remote_b", "remote_a", "remote_b")
	fake := &fakeRemote{}
	manager.newRemote = func(st settings.Storage) (remote.Client, error) {
		if st.ID != "remote_a" {
			t.Fatalf("unexpected storage %s", st.ID)
		}
		return fake, nil
	}
	if _, _, err := manager.DeleteTracks(ctx, []string{track.ID}); err != nil {
		t.Fatal(err)
	}
	if len(fake.deleted) != 1 || fake.deleted[0] != track.OriginalKey {
		t.Fatalf("deleted = %+v", fake.deleted)
	}
}

func TestDeleteMissingRemoteStorageRecordsPending(t *testing.T) {
	ctx := context.Background()
	manager, cat, dataDir := setupLibrary(t)
	dir, err := cat.CreateDir(ctx, nil, "A")
	if err != nil {
		t.Fatal(err)
	}
	track := addTrack(t, cat, dataDir, dir, "remote2")
	track.OriginalKept = true
	track.OriginalStorage = "gone"
	track.OriginalKey = "originals/remote2/source.flac"
	track.RemoteSynced = true
	if err := cat.UpdateOriginal(ctx, track); err != nil {
		t.Fatal(err)
	}
	setRemoteSettings(t, manager, "local")
	if _, _, err := manager.DeleteTracks(ctx, []string{track.ID}); err != nil {
		t.Fatal(err)
	}
	var count int
	if err := manager.store.DB.QueryRowContext(ctx, `SELECT COUNT(*) FROM pending_remote_deletes`).Scan(&count); err != nil {
		t.Fatal(err)
	}
	if count != 1 {
		t.Fatalf("pending = %d", count)
	}
}

func TestDeleteDatabaseFailureLeavesRemoteUntouched(t *testing.T) {
	ctx := context.Background()
	manager, cat, dataDir := setupLibrary(t)
	dir, err := cat.CreateDir(ctx, nil, "A")
	if err != nil {
		t.Fatal(err)
	}
	track := addTrack(t, cat, dataDir, dir, "remote-fail")
	track.OriginalKept = true
	track.OriginalStorage = "remote_a"
	track.OriginalKey = "originals/remote-fail/source.flac"
	track.RemoteSynced = true
	if err := cat.UpdateOriginal(ctx, track); err != nil {
		t.Fatal(err)
	}
	setRemoteSettings(t, manager, "remote_a")
	fake := &fakeRemote{}
	manager.newRemote = func(settings.Storage) (remote.Client, error) { return fake, nil }
	if _, err := manager.store.DB.ExecContext(ctx, `CREATE TRIGGER fail_track_delete BEFORE DELETE ON tracks
		BEGIN SELECT RAISE(ABORT, 'forced failure'); END`); err != nil {
		t.Fatal(err)
	}
	if _, _, err := manager.DeleteTracks(ctx, []string{track.ID}); err == nil {
		t.Fatal("expected delete failure")
	}
	if len(fake.deleted) != 0 {
		t.Fatalf("remote delete happened before commit: %+v", fake.deleted)
	}
	if _, err := cat.Track(ctx, track.ID); err != nil {
		t.Fatalf("track missing after rollback: %v", err)
	}
	libraryPath := filepath.Join(dataDir, "library", filepath.FromSlash(track.LibraryPath), "index.m3u8")
	if _, err := os.Stat(libraryPath); err != nil {
		t.Fatalf("library file missing after rollback: %v", err)
	}
}

func TestDeleteSystemDirRejected(t *testing.T) {
	ctx := context.Background()
	manager, cat, _ := setupLibrary(t)
	dir, err := cat.CreateDir(ctx, nil, "default")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := manager.store.DB.ExecContext(ctx, `UPDATE dirs SET system = 1 WHERE id = ?`, dir.ID); err != nil {
		t.Fatal(err)
	}
	if _, _, err := manager.DeleteDir(ctx, dir.ID, "delete", nil); !errors.Is(err, catalog.ErrSystemDir) {
		t.Fatalf("delete system dir = %v", err)
	}
}

func TestRecoverMoveJobRollsBackUncommittedRenames(t *testing.T) {
	ctx := context.Background()
	manager, cat, dataDir := setupLibrary(t)
	dir, err := cat.CreateDir(ctx, nil, "default")
	if err != nil {
		t.Fatal(err)
	}
	track := addTrack(t, cat, dataDir, dir, "recover1")
	from := filepath.Join(dataDir, "library", filepath.FromSlash(track.LibraryPath))
	toRel := "default/moved1"
	to := filepath.Join(dataDir, "library", filepath.FromSlash(toRel))
	if err := os.MkdirAll(filepath.Dir(to), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(from, to); err != nil {
		t.Fatal(err)
	}
	payload, _ := json.Marshal(fsJobPayload{Tracks: []fsJobTrack{{ID: track.ID, From: from, To: to, ToRel: toRel}}})
	if _, err := manager.store.CreateFSJob(ctx, fsJobMoveTracks, "prepared", string(payload)); err != nil {
		t.Fatal(err)
	}
	if err := manager.Recover(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(from, "index.m3u8")); err != nil {
		t.Fatalf("uncommitted move was not rolled back: %v", err)
	}
	if _, err := os.Stat(to); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("destination still exists: %v", err)
	}
	jobs, err := manager.store.ListFSJobs(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(jobs) != 0 {
		t.Fatalf("jobs after recovery = %+v", jobs)
	}
}

func TestRecoverMoveJobKeepsCommittedRename(t *testing.T) {
	ctx := context.Background()
	manager, cat, dataDir := setupLibrary(t)
	dir, err := cat.CreateDir(ctx, nil, "default")
	if err != nil {
		t.Fatal(err)
	}
	track := addTrack(t, cat, dataDir, dir, "recover2")
	from := filepath.Join(dataDir, "library", filepath.FromSlash(track.LibraryPath))
	toRel := "default/moved2"
	to := filepath.Join(dataDir, "library", filepath.FromSlash(toRel))
	if err := os.MkdirAll(filepath.Dir(to), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(from, to); err != nil {
		t.Fatal(err)
	}
	if _, err := manager.store.DB.ExecContext(ctx, `UPDATE tracks SET library_path = ? WHERE id = ?`, toRel, track.ID); err != nil {
		t.Fatal(err)
	}
	payload, _ := json.Marshal(fsJobPayload{Tracks: []fsJobTrack{{ID: track.ID, From: from, To: to, ToRel: toRel}}})
	if _, err := manager.store.CreateFSJob(ctx, fsJobMoveTracks, "prepared", string(payload)); err != nil {
		t.Fatal(err)
	}
	if err := manager.Recover(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(to, "index.m3u8")); err != nil {
		t.Fatalf("committed move was lost: %v", err)
	}
	jobs, err := manager.store.ListFSJobs(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(jobs) != 0 {
		t.Fatalf("jobs after recovery = %+v", jobs)
	}
}

func TestPendingFileDeletesRespectDataDir(t *testing.T) {
	ctx := context.Background()
	manager, _, dataDir := setupLibrary(t)
	inside := filepath.Join(dataDir, "tmp", "delete-me.txt")
	if err := os.MkdirAll(filepath.Dir(inside), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(inside, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	outside := filepath.Join(t.TempDir(), "keep.txt")
	if err := os.WriteFile(outside, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := manager.store.QueueFileDelete(ctx, inside); err != nil {
		t.Fatal(err)
	}
	if err := manager.store.QueueFileDelete(ctx, outside); err != nil {
		t.Fatal(err)
	}
	if err := manager.processPendingFileDeletes(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(inside); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("inside file still exists: %v", err)
	}
	if _, err := os.Stat(outside); err != nil {
		t.Fatalf("outside file was removed: %v", err)
	}
	pending, err := manager.store.PendingFileDeletes(ctx, 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(pending) != 1 || pending[0] != outside {
		t.Fatalf("pending deletes = %v", pending)
	}
}
