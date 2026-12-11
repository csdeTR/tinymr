package transcode

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"github.com/csdeTR/tinymr/internal/catalog"
	"github.com/csdeTR/tinymr/internal/settings"
	"github.com/csdeTR/tinymr/internal/store"
)

func TestImportAndRetranscodeWithFFmpeg(t *testing.T) {
	if _, err := exec.LookPath("ffmpeg"); err != nil {
		t.Skip("ffmpeg not installed")
	}
	if _, err := exec.LookPath("ffprobe"); err != nil {
		t.Skip("ffprobe not installed")
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	root := t.TempDir()
	for _, dir := range []string{"incoming", "library", "originals", "tmp"} {
		if err := os.MkdirAll(filepath.Join(root, dir), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	st, err := store.Open(ctx, filepath.Join(root, "tinymr.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	cat := catalog.New(st)
	cfg := settings.Default()
	cfg.KeepOriginal = true
	if err := settings.Save(ctx, st.DB, cfg); err != nil {
		t.Fatal(err)
	}

	source := filepath.Join(root, "incoming", "sample.wav")
	cmd := exec.Command("ffmpeg", "-hide_banner", "-loglevel", "error", "-y",
		"-f", "lavfi", "-i", "sine=frequency=440:duration=3", "-ar", "44100", "-ac", "1", source)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("generate audio: %v %s", err, out)
	}

	svc := New(Config{DataDir: root, FFmpeg: "ffmpeg", FFprobe: "ffprobe"}, st, cat)
	if err := svc.Start(ctx); err != nil {
		t.Fatal(err)
	}
	created, err := svc.Scan(ctx, nil)
	if err != nil || created != 1 {
		t.Fatalf("scan created=%d err=%v", created, err)
	}
	job := waitJob(t, ctx, st, "sample.wav")
	if job.Status != StatusReady || job.TrackID == "" {
		t.Fatalf("job not ready: %+v", job)
	}
	track, err := cat.Track(ctx, job.TrackID)
	if err != nil {
		t.Fatal(err)
	}
	if !track.OriginalKept || track.OriginalPath == "" {
		t.Fatalf("original not kept: %+v", track)
	}
	if _, err := os.Stat(track.OriginalPath); err != nil {
		t.Fatal(err)
	}
	if track.SegmentCount == 0 || track.DurationMS < 2500 {
		t.Fatalf("unexpected track audio: %+v", track)
	}
	if _, err := os.Stat(source); !os.IsNotExist(err) {
		t.Fatalf("source should be removed after import: %v", err)
	}

	if err := svc.Retranscode(ctx, track.ID, nil); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(20 * time.Second)
	for {
		var status string
		err := st.DB.QueryRowContext(ctx, `SELECT status FROM import_jobs WHERE track_id = ? AND id <> ? ORDER BY created_at DESC LIMIT 1`,
			track.ID, job.ID).Scan(&status)
		if err == nil && status == StatusReady {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("retranscode did not finish, last status %q err %v", status, err)
		}
		time.Sleep(100 * time.Millisecond)
	}
	again, err := cat.Track(ctx, track.ID)
	if err != nil {
		t.Fatal(err)
	}
	if again.SegmentCount == 0 || again.OriginalPath != track.OriginalPath {
		t.Fatalf("retranscode changed track unexpectedly: %+v", again)
	}
}

func TestImportCapsBitrateToSource(t *testing.T) {
	if _, err := exec.LookPath("ffmpeg"); err != nil {
		t.Skip("ffmpeg not installed")
	}
	if _, err := exec.LookPath("ffprobe"); err != nil {
		t.Skip("ffprobe not installed")
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	root := t.TempDir()
	for _, dir := range []string{"incoming", "library", "originals", "tmp"} {
		if err := os.MkdirAll(filepath.Join(root, dir), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	st, err := store.Open(ctx, filepath.Join(root, "tinymr.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	cat := catalog.New(st)
	cfg := settings.Default()
	if err := settings.Save(ctx, st.DB, cfg); err != nil {
		t.Fatal(err)
	}

	source := filepath.Join(root, "incoming", "low.m4a")
	cmd := exec.Command("ffmpeg", "-hide_banner", "-loglevel", "error", "-y",
		"-f", "lavfi", "-i", "sine=frequency=440:duration=2", "-ar", "44100", "-ac", "1",
		"-c:a", "aac", "-b:a", "64k", source)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("generate audio: %v %s", err, out)
	}
	probe, err := probeFile(ctx, "ffprobe", source)
	if err != nil {
		t.Fatal(err)
	}
	expected := effectiveBitrate(cfg.Bitrate, probe.SourceBitrate)
	if expected >= cfg.Bitrate {
		t.Fatalf("source bitrate not detected: %+v", probe)
	}

	svc := New(Config{DataDir: root, FFmpeg: "ffmpeg", FFprobe: "ffprobe"}, st, cat)
	if err := svc.Start(ctx); err != nil {
		t.Fatal(err)
	}
	if created, err := svc.Scan(ctx, nil); err != nil || created != 1 {
		t.Fatalf("scan created=%d err=%v", created, err)
	}
	job := waitJob(t, ctx, st, "low.m4a")
	if job.Status != StatusReady || job.TrackID == "" {
		t.Fatalf("job not ready: %+v", job)
	}
	var jobBitrate int
	if err := st.DB.QueryRowContext(ctx, `SELECT bitrate FROM import_jobs WHERE id = ?`, job.ID).Scan(&jobBitrate); err != nil {
		t.Fatal(err)
	}
	if jobBitrate != expected {
		t.Fatalf("job bitrate = %d, want %d", jobBitrate, expected)
	}
	track, err := cat.Track(ctx, job.TrackID)
	if err != nil {
		t.Fatal(err)
	}
	if track.Bitrate != expected {
		t.Fatalf("track bitrate = %d, want %d", track.Bitrate, expected)
	}
}

func waitJob(t *testing.T, ctx context.Context, st *store.Store, name string) Job {
	t.Helper()
	deadline := time.Now().Add(20 * time.Second)
	for {
		var job Job
		var trackID *string
		err := st.DB.QueryRowContext(ctx, `SELECT id, source_path, original_name, status, progress, size_bytes, track_id, error, created_at, updated_at
			FROM import_jobs WHERE original_name = ? ORDER BY created_at DESC LIMIT 1`, name).Scan(
			&job.ID, &job.SourcePath, &job.OriginalName, &job.Status, &job.Progress,
			&job.SizeBytes, &trackID, &job.Error, &job.CreatedAt, &job.UpdatedAt)
		if err == nil {
			if trackID != nil {
				job.TrackID = *trackID
			}
			if job.Status == StatusReady || job.Status == StatusFailed {
				return job
			}
		}
		if time.Now().After(deadline) {
			t.Fatalf("job %s timeout: %v", name, err)
		}
		time.Sleep(100 * time.Millisecond)
	}
}
