package web

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/csdeTR/tinymr/internal/catalog"
)

func TestSegmentUsesPrivateCacheAndAudioVersion(t *testing.T) {
	srv := newTestServer(t)
	ctx := context.Background()
	dir, err := srv.catalog.CreateDir(ctx, nil, "default")
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UnixMilli()
	track := catalog.Track{
		ID: "seg-track", DirID: dir.ID, Title: "Song", DurationMS: 4000, Bitrate: 128,
		SampleRate: 48000, Channels: 2, SegmentCount: 1,
		Segments:    []catalog.Segment{{Name: "init.mp4", DurationMS: 4000}},
		LibraryPath: "default/seg-track", CreatedAt: now, UpdatedAt: now,
	}
	if err := srv.catalog.CreateTrack(ctx, track); err != nil {
		t.Fatal(err)
	}
	dirPath := filepath.Join(srv.cfg.DataDir, "library", "default", "seg-track")
	if err := os.MkdirAll(dirPath, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dirPath, "init.mp4"), []byte("media"), 0o600); err != nil {
		t.Fatal(err)
	}

	rec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/segment/seg-track/init.mp4?v=1", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("segment status = %d body=%s", rec.Code, rec.Body.String())
	}
	if cache := rec.Header().Get("Cache-Control"); !strings.Contains(cache, "private") || !strings.Contains(cache, "immutable") {
		t.Fatalf("segment cache control = %q", cache)
	}

	rec = httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/segment/seg-track/init.mp4?v=2", nil))
	if rec.Code != http.StatusNotFound {
		t.Fatalf("stale segment status = %d", rec.Code)
	}
}
