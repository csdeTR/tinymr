package catalog_test

import (
	"context"
	"errors"
	"path/filepath"
	"testing"
	"time"

	"github.com/csdeTR/tinymr/internal/catalog"
	"github.com/csdeTR/tinymr/internal/store"
)

func newCatalog(t *testing.T) (*catalog.Catalog, *store.Store) {
	t.Helper()
	ctx := context.Background()
	st, err := store.Open(ctx, filepath.Join(t.TempDir(), "tinymr.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	return catalog.New(st), st
}

func TestDirsAndTracks(t *testing.T) {
	ctx := context.Background()
	cat, st := newCatalog(t)

	dir, err := cat.CreateDir(ctx, nil, "A")
	if err != nil {
		t.Fatal(err)
	}
	child, err := cat.CreateDir(ctx, &dir.ID, "2024")
	if err != nil {
		t.Fatal(err)
	}
	if child.Path != "A/2024" {
		t.Fatalf("path = %q", child.Path)
	}
	if _, err := cat.CreateDir(ctx, nil, "A"); !errors.Is(err, catalog.ErrExists) {
		t.Fatalf("duplicate dir error = %v", err)
	}
	if _, err := cat.CreateDir(ctx, &child.ID, "bad/name"); err == nil {
		t.Fatal("slash name accepted")
	}

	now := time.Now().UnixMilli()
	track := catalog.Track{
		ID:           "track-1",
		DirID:        dir.ID,
		Title:        "Song",
		Artist:       "Artist",
		Album:        "Album",
		DurationMS:   8000,
		Bitrate:      128,
		SampleRate:   48000,
		Channels:     2,
		Segments:     []catalog.Segment{{Name: "seg_00000.m4s", DurationMS: 4000}, {Name: "seg_00001.m4s", DurationMS: 4000}},
		SegmentCount: 2,
		LibraryPath:  "A/track-1",
		CreatedAt:    now,
		UpdatedAt:    now,
	}
	if err := cat.CreateTrack(ctx, track); err != nil {
		t.Fatal(err)
	}
	got, err := cat.Track(ctx, "track-1")
	if err != nil {
		t.Fatal(err)
	}
	if len(got.Segments) != 2 || got.DurationMS != 8000 {
		t.Fatalf("track round trip failed: %+v", got)
	}

	if err := cat.DeleteDir(ctx, dir.ID); !errors.Is(err, catalog.ErrDirNotEmpty) {
		t.Fatalf("delete non-empty dir error = %v", err)
	}

	if _, err := st.DB.ExecContext(ctx, `INSERT INTO queue_items (position, track_id, title) VALUES (0, 'track-1', 'Song')`); err != nil {
		t.Fatal(err)
	}
	refs, err := cat.Refs(ctx, "track-1")
	if err != nil {
		t.Fatal(err)
	}
	if len(refs.Queue) != 1 {
		t.Fatalf("queue refs = %+v", refs)
	}
	if err := cat.DeleteTrack(ctx, "track-1"); !errors.Is(err, catalog.ErrTrackInUse) {
		t.Fatalf("delete referenced track error = %v", err)
	}
	if _, err := st.DB.ExecContext(ctx, `DELETE FROM queue_items`); err != nil {
		t.Fatal(err)
	}
	if err := cat.DeleteTrack(ctx, "track-1"); err != nil {
		t.Fatal(err)
	}
}

func TestReplaceTrackAudioAdvancesVersion(t *testing.T) {
	ctx := context.Background()
	cat, _ := newCatalog(t)
	dir, err := cat.CreateDir(ctx, nil, "default")
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UnixMilli()
	track := catalog.Track{
		ID: "versioned", DirID: dir.ID, Title: "Song", DurationMS: 8000, Bitrate: 128,
		SampleRate: 48000, Channels: 2, SegmentCount: 2,
		Segments: []catalog.Segment{
			{Name: "seg_00000.m4s", DurationMS: 4000},
			{Name: "seg_00001.m4s", DurationMS: 4000},
		},
		LibraryPath: "default/versioned", CreatedAt: now, UpdatedAt: now,
	}
	if err := cat.CreateTrack(ctx, track); err != nil {
		t.Fatal(err)
	}
	loaded, err := cat.Track(ctx, "versioned")
	if err != nil {
		t.Fatal(err)
	}
	if loaded.AudioVersion != 1 {
		t.Fatalf("initial audio version = %d", loaded.AudioVersion)
	}
	loaded.DurationMS = 4000
	loaded.SegmentCount = 1
	loaded.Segments = []catalog.Segment{{Name: "seg_00000.m4s", DurationMS: 4000}}
	if err := cat.ReplaceTrackAudio(ctx, loaded); err != nil {
		t.Fatal(err)
	}
	loaded, err = cat.Track(ctx, "versioned")
	if err != nil {
		t.Fatal(err)
	}
	if loaded.AudioVersion != 2 {
		t.Fatalf("audio version after replace = %d, want 2", loaded.AudioVersion)
	}
}

func TestPlaylistDuplicateItemsWhenSkipDisabled(t *testing.T) {
	ctx := context.Background()
	cat, _ := newCatalog(t)
	dir, err := cat.CreateDir(ctx, nil, "default")
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UnixMilli()
	for _, id := range []string{"a", "b"} {
		track := catalog.Track{
			ID: id, DirID: dir.ID, Title: id, DurationMS: 4000, Bitrate: 128,
			SampleRate: 48000, Channels: 2, SegmentCount: 1,
			Segments:    []catalog.Segment{{Name: "seg_00000.m4s", DurationMS: 4000}},
			LibraryPath: "default/" + id, CreatedAt: now, UpdatedAt: now,
		}
		if err := cat.CreateTrack(ctx, track); err != nil {
			t.Fatal(err)
		}
	}
	source, err := cat.CreatePlaylist(ctx, "Source")
	if err != nil {
		t.Fatal(err)
	}
	target, err := cat.CreatePlaylist(ctx, "Target")
	if err != nil {
		t.Fatal(err)
	}
	if added, skipped, err := cat.AddPlaylistItems(ctx, target.ID, []string{"a", "b"}, true); err != nil || added != 2 || skipped != 0 {
		t.Fatalf("seed target = %d/%d/%v", added, skipped, err)
	}
	if added, skipped, err := cat.AddPlaylistItems(ctx, source.ID, []string{"a", "a"}, false); err != nil || added != 2 || skipped != 0 {
		t.Fatalf("duplicate add = %d/%d/%v", added, skipped, err)
	}
	if added, skipped, err := cat.AddPlaylistItems(ctx, source.ID, []string{"a"}, true); err != nil || added != 0 || skipped != 1 {
		t.Fatalf("skip add = %d/%d/%v", added, skipped, err)
	}
	_, items, err := cat.Playlist(ctx, source.ID)
	if err != nil {
		t.Fatal(err)
	}
	itemIDs := []int64{items[0].ID, items[1].ID}
	if added, skipped, removed, err := cat.CopyPlaylistItems(ctx, source.ID, target.ID, itemIDs, false, false); err != nil || added != 2 || skipped != 0 || removed != 0 {
		t.Fatalf("duplicate copy = %d/%d/%d/%v", added, skipped, removed, err)
	}
	if added, skipped, removed, err := cat.CopyPlaylistItems(ctx, source.ID, target.ID, itemIDs, false, true); err != nil || added != 0 || skipped != 2 || removed != 0 {
		t.Fatalf("skip copy = %d/%d/%d/%v", added, skipped, removed, err)
	}
}

func TestPlaylistOperations(t *testing.T) {
	ctx := context.Background()
	cat, _ := newCatalog(t)
	dir, err := cat.CreateDir(ctx, nil, "default")
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UnixMilli()
	for _, id := range []string{"a", "b", "c"} {
		track := catalog.Track{
			ID: id, DirID: dir.ID, Title: id, DurationMS: 4000, Bitrate: 128,
			SampleRate: 48000, Channels: 2, SegmentCount: 1,
			Segments:    []catalog.Segment{{Name: "seg_00000.m4s", DurationMS: 4000}},
			LibraryPath: "default/" + id, CreatedAt: now, UpdatedAt: now,
		}
		if err := cat.CreateTrack(ctx, track); err != nil {
			t.Fatal(err)
		}
	}
	playlist, err := cat.CreatePlaylist(ctx, "List")
	if err != nil {
		t.Fatal(err)
	}
	added, skipped, err := cat.AddPlaylistItems(ctx, playlist.ID, []string{"a", "b", "c", "a"}, true)
	if err != nil {
		t.Fatal(err)
	}
	if added != 3 || skipped != 1 {
		t.Fatalf("added=%d skipped=%d", added, skipped)
	}
	_, items, err := cat.Playlist(ctx, playlist.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(items) != 3 {
		t.Fatalf("items=%d", len(items))
	}
	order := []int64{items[2].ID, items[0].ID, items[1].ID}
	if err := cat.ReorderPlaylistItems(ctx, playlist.ID, order); err != nil {
		t.Fatal(err)
	}
	_, items, err = cat.Playlist(ctx, playlist.ID)
	if err != nil {
		t.Fatal(err)
	}
	if items[0].TrackID != "c" || items[1].TrackID != "a" {
		t.Fatalf("unexpected order: %+v", items)
	}
	if err := cat.RemovePlaylistItem(ctx, playlist.ID, items[0].ID); err != nil {
		t.Fatal(err)
	}
	_, items, err = cat.Playlist(ctx, playlist.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(items) != 2 || items[0].Position != 0 || items[1].Position != 1 {
		t.Fatalf("positions not renumbered: %+v", items)
	}
	target, err := cat.CreatePlaylist(ctx, "Target")
	if err != nil {
		t.Fatal(err)
	}
	added, skipped, removed, err := cat.CopyPlaylistItems(ctx, playlist.ID, target.ID, []int64{items[0].ID, items[1].ID}, false, true)
	if err != nil {
		t.Fatal(err)
	}
	if added != 2 || skipped != 0 || removed != 0 {
		t.Fatalf("copy = %d/%d/%d", added, skipped, removed)
	}
	_, targetItems, err := cat.Playlist(ctx, target.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(targetItems) != 2 {
		t.Fatalf("target items = %d", len(targetItems))
	}
	removedCount, err := cat.RemovePlaylistItems(ctx, target.ID, []int64{targetItems[0].ID, targetItems[1].ID})
	if err != nil {
		t.Fatal(err)
	}
	if removedCount != 2 {
		t.Fatalf("removed = %d", removedCount)
	}
	added, skipped, removed, err = cat.CopyPlaylistItems(ctx, playlist.ID, target.ID, []int64{items[0].ID}, true, true)
	if err != nil {
		t.Fatal(err)
	}
	if added != 1 || skipped != 0 || removed != 1 {
		t.Fatalf("move = %d/%d/%d", added, skipped, removed)
	}
	_, sourceItems, err := cat.Playlist(ctx, playlist.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(sourceItems) != 1 {
		t.Fatalf("source items after move = %d", len(sourceItems))
	}
}

func TestTracksPaginationWindow(t *testing.T) {
	ctx := context.Background()
	cat, _ := newCatalog(t)
	dir, err := cat.CreateDir(ctx, nil, "A")
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 3; i++ {
		track := catalog.Track{
			ID: "t" + string(rune('a'+i)), DirID: dir.ID, Title: "T", DurationMS: 1000, Bitrate: 128,
			SampleRate: 48000, Channels: 2, SegmentCount: 1,
			Segments:    []catalog.Segment{{Name: "seg_00000.m4s", DurationMS: 1000}},
			LibraryPath: "A/t", CreatedAt: int64(i + 1), UpdatedAt: 1,
		}
		if err := cat.CreateTrack(ctx, track); err != nil {
			t.Fatal(err)
		}
	}
	tracks, total, err := cat.Tracks(ctx, &dir.ID, "", 2, 1)
	if err != nil {
		t.Fatal(err)
	}
	if total != 3 || len(tracks) != 2 {
		t.Fatalf("tracks = %d, total = %d", len(tracks), total)
	}
}

func TestDeleteSystemDirRejected(t *testing.T) {
	ctx := context.Background()
	cat, st := newCatalog(t)
	dir, err := cat.CreateDir(ctx, nil, "default")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.DB.ExecContext(ctx, `UPDATE dirs SET system = 1 WHERE id = ?`, dir.ID); err != nil {
		t.Fatal(err)
	}
	if err := cat.DeleteDir(ctx, dir.ID); !errors.Is(err, catalog.ErrSystemDir) {
		t.Fatalf("delete system dir = %v", err)
	}
}

func TestAllTracksLiteSkipsSegments(t *testing.T) {
	ctx := context.Background()
	cat, _ := newCatalog(t)
	dir, err := cat.CreateDir(ctx, nil, "lite")
	if err != nil {
		t.Fatal(err)
	}
	track := catalog.Track{
		ID: "lite-1", DirID: dir.ID, Title: "Song", DurationMS: 8000, Bitrate: 128,
		SampleRate: 48000, Channels: 2,
		Segments: []catalog.Segment{
			{Name: "seg_00000.m4s", DurationMS: 4000},
			{Name: "seg_00001.m4s", DurationMS: 4000},
		},
		SegmentCount: 2, LibraryPath: "lite/lite-1", CreatedAt: 1, UpdatedAt: 1,
	}
	if err := cat.CreateTrack(ctx, track); err != nil {
		t.Fatal(err)
	}
	lite, err := cat.AllTracksLite(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(lite) != 1 || lite[0].ID != track.ID || lite[0].SegmentCount != 2 {
		t.Fatalf("lite tracks = %+v", lite)
	}
	if len(lite[0].Segments) != 0 {
		t.Fatalf("lite segments = %+v", lite[0].Segments)
	}
	full, err := cat.Track(ctx, track.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(full.Segments) != 2 {
		t.Fatalf("full segments = %+v", full.Segments)
	}
}
