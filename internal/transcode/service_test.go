package transcode

import (
	"os"
	"path/filepath"
	"testing"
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
