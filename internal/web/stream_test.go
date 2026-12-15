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

func TestCacheStreamStatusClassification(t *testing.T) {
	ctx := context.Background()
	srv := newTestServer(t)

	rec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/stream/cache.m3u8", nil))
	if rec.Code != http.StatusNotFound || !strings.Contains(rec.Body.String(), `"no_current"`) {
		t.Fatalf("empty cache stream status = %d body=%s", rec.Code, rec.Body.String())
	}

	dir, err := srv.catalog.CreateDir(ctx, nil, "default")
	if err != nil {
		t.Fatal(err)
	}
	now := time.UnixMilli(1_800_000_000)
	track := catalog.Track{
		ID: "cache-track", DirID: dir.ID, Title: "Song", DurationMS: 12000, Bitrate: 128,
		SampleRate: 48000, Channels: 2, SegmentCount: 3,
		Segments: []catalog.Segment{
			{Name: "seg_00000.m4s", DurationMS: 4000},
			{Name: "seg_00001.m4s", DurationMS: 4000},
			{Name: "seg_00002.m4s", DurationMS: 4000},
		},
		LibraryPath: "default/cache-track", CreatedAt: now.UnixMilli(), UpdatedAt: now.UnixMilli(),
	}
	if err := srv.catalog.CreateTrack(ctx, track); err != nil {
		t.Fatal(err)
	}
	if _, err := srv.engine.AppendTracks(ctx, []string{"cache-track"}); err != nil {
		t.Fatal(err)
	}
	if err := srv.engine.Play(ctx); err != nil {
		t.Fatal(err)
	}
	rec = httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/stream/cache.m3u8", nil))
	if rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), `"cache_not_ready"`) {
		t.Fatalf("not-ready cache stream status = %d body=%s", rec.Code, rec.Body.String())
	}
	rec = httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/stream/cache.m3u8?fromSeq=10000", nil))
	if rec.Code != http.StatusGone || !strings.Contains(rec.Body.String(), `"resume_unavailable"`) {
		t.Fatalf("future resume status = %d body=%s", rec.Code, rec.Body.String())
	}
	rec = httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/stream/cache.m3u8?fromSeq=bad", nil))
	if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), `"invalid_from_seq"`) {
		t.Fatalf("invalid fromSeq status = %d body=%s", rec.Code, rec.Body.String())
	}
	rec = httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/stream/cache.m3u8?fromSeq=0", nil))
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "#EXT-X-MEDIA-SEQUENCE:0") || rec.Header().Get("X-TMR-Segments") != "1" {
		t.Fatalf("resume from zero status = %d segments=%q body=%s", rec.Code, rec.Header().Get("X-TMR-Segments"), rec.Body.String())
	}
}

func TestQueuePauseRouteRemoved(t *testing.T) {
	srv := newTestServer(t)
	admin := setupAdmin(t, srv)
	rec := postJSON(t, srv, "/api/admin/queue/pause", map[string]any{}, admin)
	if rec.Code != http.StatusNotFound {
		t.Fatalf("queue pause status = %d body=%s", rec.Code, rec.Body.String())
	}
}
