package transcode

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/csdeTR/tinymr/internal/catalog"
	"github.com/csdeTR/tinymr/internal/store"
)

func TestParsePlaylist(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "index.m3u8")
	body := `#EXTM3U
#EXT-X-VERSION:7
#EXT-X-TARGETDURATION:4
#EXT-X-MAP:URI="init.mp4"
#EXTINF:4.000000,
seg_00000.m4s
#EXTINF:2.500000,
seg_00001.m4s
#EXT-X-ENDLIST
`
	if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	segments, err := parsePlaylist(path)
	if err != nil {
		t.Fatal(err)
	}
	if len(segments) != 2 || segments[0].DurationMS != 4000 || segments[1].Name != "seg_00001.m4s" {
		t.Fatalf("unexpected segments: %+v", segments)
	}
}

func TestParsePlaylistRejectsEmpty(t *testing.T) {
	path := filepath.Join(t.TempDir(), "index.m3u8")
	if err := os.WriteFile(path, []byte("#EXTM3U\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := parsePlaylist(path); err == nil {
		t.Fatal("empty playlist accepted")
	}
}

func TestFallbackTitleAndAudioExtension(t *testing.T) {
	if got := fallbackTitle("track.flac.failed"); got != "track" {
		t.Fatalf("fallback title = %q", got)
	}
	if !IsAudioFile("song.FLAC") || !IsAudioFile("x.m4a") {
		t.Fatal("expected audio extensions")
	}
	if IsAudioFile("cover.jpg") || IsAudioFile("failed.wav.failed") {
		t.Fatal("unexpected audio extension")
	}
}

func TestParseAndEffectiveBitrate(t *testing.T) {
	if got := parseBitrateKbps("96000"); got != 96 {
		t.Fatalf("96000 bps = %d", got)
	}
	if got := parseBitrateKbps("N/A"); got != 0 {
		t.Fatalf("N/A = %d", got)
	}
	cases := []struct {
		requested int
		source    int
		want      int
	}{
		{128, 96, 96},
		{320, 128, 128},
		{128, 0, 128},
		{128, 4, 8},
		{0, 0, 128},
	}
	for _, tc := range cases {
		if got := effectiveBitrate(tc.requested, tc.source); got != tc.want {
			t.Fatalf("effectiveBitrate(%d, %d) = %d, want %d", tc.requested, tc.source, got, tc.want)
		}
	}
}

func TestProbeFileFormats(t *testing.T) {
	ffmpeg, err := exec.LookPath("ffmpeg")
	if err != nil {
		t.Skip("ffmpeg not installed")
	}
	ffprobe, err := exec.LookPath("ffprobe")
	if err != nil {
		t.Skip("ffprobe not installed")
	}
	cases := []struct {
		ext   string
		codec string
	}{
		{"flac", "flac"},
		{"ogg", "libvorbis"},
		{"mp3", "libmp3lame"},
	}
	for _, tc := range cases {
		t.Run(tc.ext, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "sample."+tc.ext)
			args := []string{"-hide_banner", "-loglevel", "error", "-f", "lavfi", "-i", "sine=frequency=440:duration=1",
				"-metadata", "title=标题甲", "-metadata", "artist=艺术家乙", "-metadata", "album=专辑丙"}
			if tc.ext == "mp3" || tc.ext == "ogg" {
				args = append(args, "-c:a", tc.codec)
			}
			args = append(args, path)
			if out, err := exec.Command(ffmpeg, args...).CombinedOutput(); err != nil {
				t.Skipf("cannot encode %s: %v %s", tc.ext, err, out)
			}
			got, err := probeFile(context.Background(), ffprobe, path)
			if err != nil {
				t.Fatal(err)
			}
			if got.Title != "标题甲" || got.Artist != "艺术家乙" || got.Album != "专辑丙" || got.DurationMS <= 0 {
				t.Fatalf("unexpected probe result: %+v", got)
			}
		})
	}
}

func TestTagValueIsCaseInsensitive(t *testing.T) {
	tags := map[string]string{"TITLE": " A ", "Album_Artist": "B"}
	if got := tagValue(tags, "title"); got != "A" {
		t.Fatalf("title = %q", got)
	}
	if got := tagValue(tags, "artist", "album_artist"); got != "B" {
		t.Fatalf("artist = %q", got)
	}
}

func TestDeleteIncomingFiles(t *testing.T) {
	ctx := context.Background()
	dataDir := t.TempDir()
	st, err := store.Open(ctx, filepath.Join(dataDir, "tinymr.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	svc := New(Config{DataDir: dataDir}, st, catalog.New(st))
	incoming := filepath.Join(dataDir, "incoming")
	if err := os.MkdirAll(incoming, 0o755); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"a.mp3", "b.mp3", "active.mp3", "link.mp3"} {
		if err := os.WriteFile(filepath.Join(incoming, name), []byte("x"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Symlink(filepath.Join(incoming, "a.mp3"), filepath.Join(incoming, "sym.mp3")); err != nil {
		t.Fatal(err)
	}
	if _, _, err := svc.DeleteIncomingFiles(ctx, []string{"../a.mp3"}); !errors.Is(err, ErrIncomingUnsafePath) {
		t.Fatalf("traversal error = %v", err)
	}
	if _, _, err := svc.DeleteIncomingFiles(ctx, []string{filepath.Join(incoming, "a.mp3")}); !errors.Is(err, ErrIncomingUnsafePath) {
		t.Fatalf("absolute error = %v", err)
	}
	if _, _, err := svc.DeleteIncomingFiles(ctx, []string{"sym.mp3"}); !errors.Is(err, ErrIncomingUnsafePath) {
		t.Fatalf("symlink error = %v", err)
	}
	if _, err := st.DB.ExecContext(ctx, `INSERT INTO import_jobs
		(id, source_path, original_name, status, created_at, updated_at)
		VALUES ('active', ?, 'active.mp3', 'pending', 0, 0)`, filepath.Join(incoming, "active.mp3")); err != nil {
		t.Fatal(err)
	}
	if _, _, err := svc.DeleteIncomingFiles(ctx, []string{"active.mp3"}); !errors.Is(err, ErrIncomingInUse) {
		t.Fatalf("in-use error = %v", err)
	}
	removed, missing, err := svc.DeleteIncomingFiles(ctx, []string{"missing.mp3"})
	if err != nil || removed != 0 || missing != 1 {
		t.Fatalf("missing = %d/%d/%v", removed, missing, err)
	}
	removed, missing, err = svc.DeleteIncomingFiles(ctx, []string{"a.mp3", "b.mp3"})
	if err != nil || removed != 2 || missing != 0 {
		t.Fatalf("delete = %d/%d/%v", removed, missing, err)
	}
	for _, name := range []string{"a.mp3", "b.mp3"} {
		if _, err := os.Stat(filepath.Join(incoming, name)); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("%s still exists: %v", name, err)
		}
	}
}

func TestFFmpegArgsSingleThread(t *testing.T) {
	dir := filepath.Join("tmp", "job")
	args := ffmpegArgs("source.mp3", dir, 128, true)
	joined := strings.Join(args, " ")
	if !strings.Contains(joined, "-threads 1") {
		t.Fatalf("single-thread args missing -threads 1: %v", args)
	}
	standard := ffmpegArgs("source.mp3", dir, 128, false)
	if strings.Contains(strings.Join(standard, " "), "-threads") {
		t.Fatalf("standard args contain threads: %v", standard)
	}
}

func TestRecoverOriginalCommitJobRollsBack(t *testing.T) {
	ctx := context.Background()
	dataDir := t.TempDir()
	st, err := store.Open(ctx, filepath.Join(dataDir, "tinymr.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	cat := catalog.New(st)
	svc := New(Config{DataDir: dataDir}, st, cat)
	dir, err := cat.CreateDir(ctx, nil, "default")
	if err != nil {
		t.Fatal(err)
	}
	track := catalog.Track{
		ID: "origjob1", DirID: dir.ID, Title: "t", DurationMS: 1000, Bitrate: 128,
		SampleRate: 48000, Channels: 2, SegmentCount: 1,
		Segments:    []catalog.Segment{{Name: "seg_00000.m4s", DurationMS: 1000}},
		LibraryPath: "default/origjob1", OriginalPath: filepath.Join(dataDir, "originals", "origjob1", "old.mp3"),
		CreatedAt: 1, UpdatedAt: 1,
	}
	if err := cat.CreateTrack(ctx, track); err != nil {
		t.Fatal(err)
	}
	from := filepath.Join(dataDir, "tmp", "orig", "staging.mp3")
	to := filepath.Join(dataDir, "originals", "origjob1", "new.mp3")
	if err := os.MkdirAll(filepath.Dir(from), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(to), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(to, []byte("new"), 0o644); err != nil {
		t.Fatal(err)
	}
	payload, _ := json.Marshal(originalsJobPayload{TrackID: track.ID, From: from, To: to, OldPath: track.OriginalPath})
	if _, err := st.CreateFSJob(ctx, fsJobOriginalCommit, "prepared", string(payload)); err != nil {
		t.Fatal(err)
	}
	if err := svc.recoverFSJobs(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(from); err != nil {
		t.Fatalf("staging was not restored: %v", err)
	}
	if _, err := os.Stat(to); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("target still exists: %v", err)
	}
	jobs, err := st.ListFSJobs(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(jobs) != 0 {
		t.Fatalf("jobs after recovery = %+v", jobs)
	}
}

func TestRecoverRetranscodeJobRemovesUncommittedDir(t *testing.T) {
	ctx := context.Background()
	dataDir := t.TempDir()
	st, err := store.Open(ctx, filepath.Join(dataDir, "tinymr.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	cat := catalog.New(st)
	svc := New(Config{DataDir: dataDir}, st, cat)
	dir, err := cat.CreateDir(ctx, nil, "default")
	if err != nil {
		t.Fatal(err)
	}
	track := catalog.Track{
		ID: "rtjob1", DirID: dir.ID, Title: "t", DurationMS: 1000, Bitrate: 128,
		SampleRate: 48000, Channels: 2, SegmentCount: 1,
		Segments:    []catalog.Segment{{Name: "seg_00000.m4s", DurationMS: 1000}},
		LibraryPath: "default/rtjob1", CreatedAt: 1, UpdatedAt: 1,
	}
	if err := cat.CreateTrack(ctx, track); err != nil {
		t.Fatal(err)
	}
	toRel := "default/rtjob1-v2"
	to := filepath.Join(dataDir, "library", filepath.FromSlash(toRel))
	if err := os.MkdirAll(to, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(to, "index.m3u8"), []byte("#EXTM3U\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	canonical := filepath.Join(dataDir, "originals", track.ID, "original-new.mp3")
	if err := os.MkdirAll(filepath.Dir(canonical), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(canonical, []byte("new"), 0o644); err != nil {
		t.Fatal(err)
	}
	payload, _ := json.Marshal(retranscodeJobPayload{
		TrackID: track.ID, From: filepath.Join(dataDir, "tmp", "job"), To: to,
		OldRel: track.LibraryPath, ToRel: toRel, Canonical: canonical,
	})
	if _, err := st.CreateFSJob(ctx, fsJobRetranscode, "prepared", string(payload)); err != nil {
		t.Fatal(err)
	}
	if err := svc.recoverFSJobs(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(to); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("uncommitted retranscode dir still exists: %v", err)
	}
	if _, err := os.Stat(canonical); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("uncommitted canonical original still exists: %v", err)
	}
	jobs, err := st.ListFSJobs(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(jobs) != 0 {
		t.Fatalf("jobs after recovery = %+v", jobs)
	}
}

func TestRecoverKeepsTransferStagingAndUnknownDirs(t *testing.T) {
	ctx := context.Background()
	dataDir := t.TempDir()
	st, err := store.Open(ctx, filepath.Join(dataDir, "tinymr.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	svc := New(Config{DataDir: dataDir}, st, catalog.New(st))
	for _, dir := range []string{"transfers", "orig", "upload-sessions", "junk", "trash"} {
		path := filepath.Join(dataDir, "tmp", dir)
		if err := os.MkdirAll(path, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(path, "x"), []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if err := svc.recover(ctx); err != nil {
		t.Fatal(err)
	}
	for _, dir := range []string{"transfers", "orig", "upload-sessions", "junk", "trash"} {
		if _, err := os.Stat(filepath.Join(dataDir, "tmp", dir, "x")); err != nil {
			t.Fatalf("%s was removed: %v", dir, err)
		}
	}
}

func TestOriginalOpsRejectActiveJob(t *testing.T) {
	ctx := context.Background()
	dataDir := t.TempDir()
	st, err := store.Open(ctx, filepath.Join(dataDir, "tinymr.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	cat := catalog.New(st)
	svc := New(Config{DataDir: dataDir}, st, cat)
	dir, err := cat.CreateDir(ctx, nil, "default")
	if err != nil {
		t.Fatal(err)
	}
	track := catalog.Track{
		ID: "busy", DirID: dir.ID, Title: "Busy", DurationMS: 1000, Bitrate: 128,
		SampleRate: 48000, Channels: 2, SegmentCount: 1,
		Segments:    []catalog.Segment{{Name: "seg_00000.m4s", DurationMS: 1000}},
		LibraryPath: "default/busy", CreatedAt: 1, UpdatedAt: 1,
	}
	if err := cat.CreateTrack(ctx, track); err != nil {
		t.Fatal(err)
	}
	if _, err := st.DB.ExecContext(ctx, `INSERT INTO import_jobs
		(id, source_path, original_name, status, track_id, created_at, updated_at)
		VALUES ('job-active', 'x', 'x.mp3', 'transcoding', ?, 1, 1)`, track.ID); err != nil {
		t.Fatal(err)
	}
	if err := svc.ActiveJob(ctx, track.ID); !errors.Is(err, ErrJobActive) {
		t.Fatalf("active job error = %v", err)
	}
	if _, err := svc.PrepareOriginal(ctx, track.ID, strings.NewReader("x"), "x.mp3"); !errors.Is(err, ErrJobActive) {
		t.Fatalf("prepare error = %v", err)
	}
	if _, err := svc.RemoveOriginal(ctx, track.ID); !errors.Is(err, ErrJobActive) {
		t.Fatalf("remove error = %v", err)
	}
}

func TestRemoveOriginalKeepsUnrelatedParentFiles(t *testing.T) {
	ctx := context.Background()
	dataDir := t.TempDir()
	st, err := store.Open(ctx, filepath.Join(dataDir, "tinymr.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	cat := catalog.New(st)
	svc := New(Config{DataDir: dataDir}, st, cat)
	dir, err := cat.CreateDir(ctx, nil, "default")
	if err != nil {
		t.Fatal(err)
	}
	outside := t.TempDir()
	original := filepath.Join(outside, "original.mp3")
	if err := os.WriteFile(original, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	keep := filepath.Join(outside, "keep.txt")
	if err := os.WriteFile(keep, []byte("keep"), 0o600); err != nil {
		t.Fatal(err)
	}
	track := catalog.Track{
		ID: "outside", DirID: dir.ID, Title: "Outside", DurationMS: 1000, Bitrate: 128,
		SampleRate: 48000, Channels: 2, SegmentCount: 1,
		Segments:    []catalog.Segment{{Name: "seg_00000.m4s", DurationMS: 1000}},
		LibraryPath: "default/outside", OriginalPath: original, OriginalKept: true,
		OriginalStorage: "local", CreatedAt: 1, UpdatedAt: 1,
	}
	if err := cat.CreateTrack(ctx, track); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.RemoveOriginal(ctx, track.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(original); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("original still exists: %v", err)
	}
	if _, err := os.Stat(keep); err != nil {
		t.Fatalf("unrelated parent file was removed: %v", err)
	}
}

func TestDeleteTasksRecycleRejectsExistingTarget(t *testing.T) {
	ctx := context.Background()
	dataDir := t.TempDir()
	st, err := store.Open(ctx, filepath.Join(dataDir, "tinymr.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	svc := New(Config{DataDir: dataDir}, st, catalog.New(st))
	incoming := filepath.Join(dataDir, "incoming")
	if err := os.MkdirAll(incoming, 0o755); err != nil {
		t.Fatal(err)
	}
	current := filepath.Join(incoming, "a.mp3")
	failed := filepath.Join(incoming, "a.mp3.failed")
	if err := os.WriteFile(current, []byte("new"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(failed, []byte("old"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := st.DB.ExecContext(ctx, `INSERT INTO import_jobs
		(id, source_path, original_name, status, progress, size_bytes, created_at, updated_at)
		VALUES ('fail-conflict', ?, 'a.mp3', ?, 0, 1, 1, 1)`, failed, StatusFailed); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.DeleteTasks(ctx, []string{"fail-conflict"}, "recycle"); !errors.Is(err, ErrRecycleTargetExists) {
		t.Fatalf("recycle error = %v", err)
	}
	body, err := os.ReadFile(current)
	if err != nil {
		t.Fatal(err)
	}
	if string(body) != "new" {
		t.Fatalf("existing file overwritten: %q", body)
	}
	if _, err := os.Stat(failed); err != nil {
		t.Fatalf("failed source removed: %v", err)
	}
	var count int
	if err := st.DB.QueryRowContext(ctx, `SELECT COUNT(*) FROM import_jobs WHERE id = 'fail-conflict'`).Scan(&count); err != nil {
		t.Fatal(err)
	}
	if count != 1 {
		t.Fatalf("job removed: %d", count)
	}
}

func TestRetranscodeDirCoversAllPages(t *testing.T) {
	ctx := context.Background()
	dataDir := t.TempDir()
	st, err := store.Open(ctx, filepath.Join(dataDir, "tinymr.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	cat := catalog.New(st)
	svc := New(Config{DataDir: dataDir}, st, cat)
	dir, err := cat.CreateDir(ctx, nil, "A")
	if err != nil {
		t.Fatal(err)
	}
	original := filepath.Join(t.TempDir(), "a.mp3")
	if err := os.WriteFile(original, []byte("0123456789"), 0o644); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 501; i++ {
		id := fmt.Sprintf("t%03d", i)
		track := catalog.Track{
			ID: id, DirID: dir.ID, Title: id, DurationMS: 1000, Bitrate: 128,
			SampleRate: 48000, Channels: 2, SegmentCount: 1,
			Segments:    []catalog.Segment{{Name: "seg_00000.m4s", DurationMS: 1000}},
			LibraryPath: "A/" + id, OriginalPath: original, OriginalName: "a.mp3",
			OriginalKept: true, OriginalStorage: "local", OriginalSizeBytes: 10,
			CreatedAt: int64(i + 1), UpdatedAt: 1,
		}
		if err := cat.CreateTrack(ctx, track); err != nil {
			t.Fatal(err)
		}
	}
	queued, skipped, err := svc.RetranscodeDirBitrate(ctx, dir.ID, 0)
	if err != nil {
		t.Fatal(err)
	}
	if queued != 501 || skipped != 0 {
		t.Fatalf("queued = %d skipped = %d", queued, skipped)
	}
	var jobs int
	if err := st.DB.QueryRowContext(ctx, `SELECT COUNT(*) FROM import_jobs`).Scan(&jobs); err != nil {
		t.Fatal(err)
	}
	if jobs != 501 {
		t.Fatalf("jobs = %d", jobs)
	}
}

func TestScanTargetDirAndTaskControls(t *testing.T) {
	ctx := context.Background()
	dataDir := t.TempDir()
	st, err := store.Open(ctx, filepath.Join(dataDir, "tinymr.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	cat := catalog.New(st)
	svc := New(Config{DataDir: dataDir}, st, cat)
	dir, err := cat.CreateDir(ctx, nil, "目标目录")
	if err != nil {
		t.Fatal(err)
	}
	incoming := filepath.Join(dataDir, "incoming")
	if err := os.MkdirAll(incoming, 0o755); err != nil {
		t.Fatal(err)
	}
	source := filepath.Join(incoming, "a.mp3")
	if err := os.WriteFile(source, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	if created, err := svc.Scan(ctx, &dir.ID); err != nil || created != 1 {
		t.Fatalf("scan = %d, %v", created, err)
	}
	var jobID string
	var jobDir int64
	if err := st.DB.QueryRowContext(ctx, `SELECT id, dir_id FROM import_jobs WHERE source_path = ?`, source).Scan(&jobID, &jobDir); err != nil {
		t.Fatal(err)
	}
	if jobDir != dir.ID {
		t.Fatalf("job dir = %d, want %d", jobDir, dir.ID)
	}
	if paused, err := svc.Pause(ctx, []string{jobID}, true); err != nil || paused != 1 {
		t.Fatalf("pause = %d, %v", paused, err)
	}
	if err := svc.recover(ctx); err != nil {
		t.Fatal(err)
	}
	var status string
	if err := st.DB.QueryRowContext(ctx, `SELECT status FROM import_jobs WHERE id = ?`, jobID).Scan(&status); err != nil {
		t.Fatal(err)
	}
	if status != StatusPaused {
		t.Fatalf("recover changed paused job to %s", status)
	}
	if resumed, err := svc.Resume(ctx, []string{jobID}); err != nil || resumed != 1 {
		t.Fatalf("resume = %d, %v", resumed, err)
	}
	if paused, err := svc.Pause(ctx, []string{jobID}, false); err != nil || paused != 1 {
		t.Fatalf("pause pending = %d, %v", paused, err)
	}
	if deleted, err := svc.DeleteTasks(ctx, []string{jobID}, "recycle"); err != nil || deleted != 1 {
		t.Fatalf("delete recycle = %d, %v", deleted, err)
	}
	if _, err := os.Stat(source); err != nil {
		t.Fatalf("recycled source missing: %v", err)
	}

	failedSource := filepath.Join(incoming, "bad.mp3.failed")
	if err := os.WriteFile(failedSource, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := st.DB.ExecContext(ctx, `INSERT INTO import_jobs
		(id, source_path, original_name, status, progress, size_bytes, created_at, updated_at)
		VALUES ('failed1', ?, 'bad.mp3.failed', ?, 0, 1, 1, 1)`, failedSource, StatusFailed); err != nil {
		t.Fatal(err)
	}
	if deleted, err := svc.DeleteTasks(ctx, []string{"failed1"}, "recycle"); err != nil || deleted != 1 {
		t.Fatalf("delete failed recycle = %d, %v", deleted, err)
	}
	if _, err := os.Stat(filepath.Join(incoming, "bad.mp3")); err != nil {
		t.Fatalf("failed source not restored: %v", err)
	}

	discardSource := filepath.Join(incoming, "b.mp3")
	if err := os.WriteFile(discardSource, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := st.DB.ExecContext(ctx, `INSERT INTO import_jobs
		(id, source_path, original_name, status, progress, size_bytes, created_at, updated_at)
		VALUES ('discard1', ?, 'b.mp3', ?, 0, 1, 1, 1)`, discardSource, StatusPending); err != nil {
		t.Fatal(err)
	}
	if deleted, err := svc.DeleteTasks(ctx, []string{"discard1"}, "discard"); err != nil || deleted != 1 {
		t.Fatalf("delete discard = %d, %v", deleted, err)
	}
	if _, err := os.Stat(discardSource); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("discarded source still exists: %v", err)
	}

	if _, err := st.DB.ExecContext(ctx, `INSERT INTO import_jobs
		(id, source_path, original_name, status, progress, size_bytes, created_at, updated_at)
		VALUES ('ready1', 'x', 'x.mp3', ?, 100, 1, 1, 1)`, StatusReady); err != nil {
		t.Fatal(err)
	}
	if removed, err := svc.ClearFinished(ctx); err != nil || removed != 1 {
		t.Fatalf("clear finished = %d, %v", removed, err)
	}
}

func TestJobsOrderingWithTrackJoin(t *testing.T) {
	ctx := context.Background()
	dataDir := t.TempDir()
	st, err := store.Open(ctx, filepath.Join(dataDir, "tinymr.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	cat := catalog.New(st)
	svc := New(Config{DataDir: dataDir}, st, cat)
	dirID, err := cat.DefaultDirID(ctx)
	if err != nil {
		t.Fatal(err)
	}
	track := catalog.Track{
		ID: "track1", DirID: dirID, Title: "Track", LibraryPath: "default/track1",
		RemoteState: "pending", CreatedAt: 1, UpdatedAt: 1,
	}
	if err := cat.CreateTrack(ctx, track); err != nil {
		t.Fatal(err)
	}
	if _, err := st.DB.ExecContext(ctx, `INSERT INTO import_jobs
		(id, source_path, original_name, status, track_id, created_at, updated_at)
		VALUES ('ready1', 'x', 'x.mp3', ?, 'track1', 1, 1)`, StatusReady); err != nil {
		t.Fatal(err)
	}
	if _, err := st.DB.ExecContext(ctx, `INSERT INTO import_jobs
		(id, source_path, original_name, status, created_at, updated_at)
		VALUES ('pending1', 'y', 'y.mp3', ?, 1, 1)`, StatusPending); err != nil {
		t.Fatal(err)
	}
	jobs, err := svc.Jobs(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(jobs) != 2 || jobs[0].ID != "pending1" || jobs[1].ID != "ready1" {
		t.Fatalf("jobs = %+v", jobs)
	}
	if jobs[1].RemoteState != "pending" {
		t.Fatalf("remote state = %q", jobs[1].RemoteState)
	}
}

func TestOriginalLifecycleLocal(t *testing.T) {
	ffmpeg, err := exec.LookPath("ffmpeg")
	if err != nil {
		t.Skip("ffmpeg not installed")
	}
	ffprobe, err := exec.LookPath("ffprobe")
	if err != nil {
		t.Skip("ffprobe not installed")
	}
	ctx := context.Background()
	dataDir := t.TempDir()
	st, err := store.Open(ctx, filepath.Join(dataDir, "tinymr.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	cat := catalog.New(st)
	svc := New(Config{DataDir: dataDir, FFprobe: ffprobe}, st, cat)
	dir, err := cat.CreateDir(ctx, nil, "A")
	if err != nil {
		t.Fatal(err)
	}
	library := filepath.Join(dataDir, "library", "A", "track-original")
	if err := os.MkdirAll(library, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(library, "index.m3u8"), []byte("#EXTM3U\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := cat.CreateTrack(ctx, catalog.Track{
		ID: "track-original", DirID: dir.ID, Title: "Track", DurationMS: 1000, Bitrate: 128,
		SampleRate: 48000, Channels: 2, SegmentCount: 1,
		Segments:    []catalog.Segment{{Name: "seg_00000.m4s", DurationMS: 1000}},
		LibraryPath: "A/track-original", CreatedAt: 1, UpdatedAt: 1,
	}); err != nil {
		t.Fatal(err)
	}
	source := filepath.Join(t.TempDir(), "source.flac")
	if out, err := exec.Command(ffmpeg, "-hide_banner", "-loglevel", "error", "-f", "lavfi", "-i", "sine=frequency=440:duration=1",
		"-metadata", "title=SourceTitle", "-metadata", "artist=SourceArtist", "-metadata", "album=SourceAlbum", source).CombinedOutput(); err != nil {
		t.Skipf("cannot generate source: %v %s", err, out)
	}
	file, err := os.Open(source)
	if err != nil {
		t.Fatal(err)
	}
	prepared, err := svc.PrepareOriginal(ctx, "track-original", file, "my.flac")
	file.Close()
	if err != nil {
		t.Fatal(err)
	}
	if prepared.SHA256 == "" || prepared.SizeBytes == 0 || prepared.Metadata.Title != "SourceTitle" {
		t.Fatalf("prepared = %+v", prepared)
	}
	updated, err := svc.CommitOriginal(ctx, "track-original", prepared.Token)
	if err != nil {
		t.Fatal(err)
	}
	if !updated.OriginalKept || updated.OriginalPath == "" || updated.OriginalStorage != "local" {
		t.Fatalf("updated = %+v", updated)
	}
	if _, err := os.Stat(updated.OriginalPath); err != nil {
		t.Fatal(err)
	}
	meta, err := svc.OriginalMetadata(ctx, "track-original")
	if err != nil {
		t.Fatal(err)
	}
	if meta.Title != "SourceTitle" || meta.Artist != "SourceArtist" {
		t.Fatalf("metadata = %+v", meta)
	}
	info, err := svc.OriginalInfo(ctx, "track-original")
	if err != nil {
		t.Fatal(err)
	}
	if !info.OriginalKept || !info.LocalExists || info.OriginalSizeBytes == 0 {
		t.Fatalf("info = %+v", info)
	}
	if err := cat.SetRemoteState(ctx, "track-original", "failed", "upload failed"); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.RemoveOriginal(ctx, "track-original"); err != nil {
		t.Fatal(err)
	}
	cleared, err := cat.Track(ctx, "track-original")
	if err != nil {
		t.Fatal(err)
	}
	if cleared.OriginalKept || cleared.OriginalPath != "" || cleared.SourceSHA256 != "" {
		t.Fatalf("cleared track = %+v", cleared)
	}
	if cleared.RemoteState != "" || cleared.RemoteError != "" {
		t.Fatalf("remote state survived original removal: %+v", cleared)
	}
	if _, err := os.Stat(updated.OriginalPath); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("original still exists: %v", err)
	}
}

func TestIncomingFiles(t *testing.T) {
	ctx := context.Background()
	dataDir := t.TempDir()
	st, err := store.Open(ctx, filepath.Join(dataDir, "tinymr.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	svc := New(Config{DataDir: dataDir}, st, nil)

	incoming := filepath.Join(dataDir, "incoming")
	if err := os.MkdirAll(filepath.Join(incoming, "sub"), 0o755); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"a.mp3", "sub/b.flac", "cover.jpg", "broken.wav.failed"} {
		if err := os.WriteFile(filepath.Join(incoming, filepath.FromSlash(name)), []byte("x"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	busy := filepath.Join(incoming, "sub", "b.flac")
	if _, err := st.DB.ExecContext(ctx, `INSERT INTO import_jobs
		(id, source_path, original_name, status, progress, size_bytes, created_at, updated_at)
		VALUES (?, ?, ?, ?, 0, 1, 1, 1)`, "job1", busy, "b.flac", StatusPending); err != nil {
		t.Fatal(err)
	}

	files, err := svc.IncomingFiles(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(files) != 1 || files[0].Path != "a.mp3" || files[0].Name != "a.mp3" {
		t.Fatalf("unexpected incoming files: %+v", files)
	}

	if err := os.RemoveAll(incoming); err != nil {
		t.Fatal(err)
	}
	files, err = svc.IncomingFiles(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if files == nil || len(files) != 0 {
		t.Fatalf("missing incoming dir should return empty slice, got %#v", files)
	}
}
