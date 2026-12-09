package library

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/csdeTR/tinymr/internal/catalog"
	"github.com/csdeTR/tinymr/internal/store"
)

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
	if _, _, err := cat.AddPlaylistItems(ctx, pl.ID, []string{track.ID}); err != nil {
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
