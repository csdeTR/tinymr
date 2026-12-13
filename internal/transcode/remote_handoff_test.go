package transcode

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"github.com/csdeTR/tinymr/internal/catalog"
	"github.com/csdeTR/tinymr/internal/remote"
	"github.com/csdeTR/tinymr/internal/settings"
	"github.com/csdeTR/tinymr/internal/store"
	"github.com/csdeTR/tinymr/internal/transfer"
)

func TestRetranscodeRemoteHandsOffUpload(t *testing.T) {
	if _, err := exec.LookPath("ffmpeg"); err != nil {
		t.Skip("ffmpeg not installed")
	}
	if _, err := exec.LookPath("ffprobe"); err != nil {
		t.Skip("ffprobe not installed")
	}
	source := filepath.Join(t.TempDir(), "source.mp3")
	cmd := exec.Command("ffmpeg", "-hide_banner", "-loglevel", "error", "-y",
		"-f", "lavfi", "-i", "sine=frequency=440:duration=2", source)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Skipf("cannot generate source: %v %s", err, out)
	}
	audio, err := os.ReadFile(source)
	if err != nil {
		t.Fatal(err)
	}
	key := "originals/track-remote/original.mp3"
	dav := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet && r.URL.Path == "/dav/"+key {
			w.Header().Set("Content-Length", fmt.Sprint(len(audio)))
			_, _ = w.Write(audio)
			return
		}
		http.NotFound(w, r)
	}))
	defer dav.Close()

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
	cfg.Storages = append(cfg.Storages, settings.Storage{ID: "dav", Name: "DAV", Type: "webdav", URL: dav.URL + "/dav/"})
	if err := settings.Save(ctx, st.DB, cfg); err != nil {
		t.Fatal(err)
	}
	dir, err := cat.CreateDir(ctx, nil, "A")
	if err != nil {
		t.Fatal(err)
	}
	library := filepath.Join(root, "library", "A", "track-remote")
	if err := os.MkdirAll(library, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(library, "index.m3u8"), []byte("#EXTM3U\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := cat.CreateTrack(ctx, catalog.Track{
		ID: "track-remote", DirID: dir.ID, Title: "Remote", DurationMS: 1000, Bitrate: 128,
		SampleRate: 48000, Channels: 2, SegmentCount: 1,
		Segments:    []catalog.Segment{{Name: "seg_00000.m4s", DurationMS: 1000}},
		LibraryPath: "A/track-remote", CreatedAt: 1, UpdatedAt: 1,
		OriginalName: "song.mp3", OriginalStorage: "dav", OriginalKey: key,
		OriginalSizeBytes: int64(len(audio)), OriginalKept: true, RemoteSynced: true,
	}); err != nil {
		t.Fatal(err)
	}
	svc := New(Config{DataDir: root, FFmpeg: "ffmpeg", FFprobe: "ffprobe"}, st, cat)
	queue := transfer.New(transfer.Config{
		DataDir: root, Store: st, Catalog: cat,
		NewRemote: func(settings.Storage) (remote.Client, error) { return nil, errors.New("worker not started") },
	})
	svc.SetTransferQueue(queue)
	if err := svc.Start(ctx); err != nil {
		t.Fatal(err)
	}
	defer svc.Stop()
	if err := svc.Retranscode(ctx, "track-remote", nil); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(20 * time.Second)
	for {
		var status string
		err := st.DB.QueryRowContext(ctx, `SELECT status FROM import_jobs WHERE track_id = ? ORDER BY created_at DESC LIMIT 1`, "track-remote").Scan(&status)
		if err == nil && status == StatusReady {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("retranscode did not finish: status=%q err=%v", status, err)
		}
		time.Sleep(100 * time.Millisecond)
	}
	track, err := cat.Track(ctx, "track-remote")
	if err != nil {
		t.Fatal(err)
	}
	if track.OriginalStorage != "dav" || track.RemoteSynced || track.RemoteState != "pending" {
		t.Fatalf("unexpected remote state: %+v", track)
	}
	if track.OriginalPath == "" {
		t.Fatal("canonical original path is empty")
	}
	if _, err := os.Stat(track.OriginalPath); err != nil {
		t.Fatalf("canonical original missing: %v", err)
	}
	if !filepath.IsAbs(track.OriginalPath) || filepath.Dir(track.OriginalPath) != filepath.Join(root, "originals", "track-remote") {
		t.Fatalf("unexpected original path %s", track.OriginalPath)
	}
	var kind, target, targetKey string
	if err := st.DB.QueryRowContext(ctx, `SELECT kind, target_storage, target_key FROM original_transfers WHERE track_id = ?`, "track-remote").
		Scan(&kind, &target, &targetKey); err != nil {
		t.Fatal(err)
	}
	if kind != "upload" || target != "dav" || targetKey != key {
		t.Fatalf("transfer kind=%s target=%s key=%s", kind, target, targetKey)
	}
}
