package transcode

import (
	"context"
	"os"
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
