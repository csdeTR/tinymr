package transcode

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"testing"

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
