package timeline

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/csdeTR/tinymr/internal/settings"
)

func TestCacheWindowProtectsFinishedTrackAndRejectsReplace(t *testing.T) {
	ctx := context.Background()
	e, clock := setupDurationEngine(t, "deferred", 60, map[string]int64{"a": 60000, "b": 180000, "c": 30000})
	if _, err := e.AppendTracks(ctx, []string{"a", "b"}); err != nil {
		t.Fatal(err)
	}
	if err := e.Play(ctx); err != nil {
		t.Fatal(err)
	}
	*clock = clock.Add(90 * time.Second)
	for _, tc := range []struct {
		id   string
		want bool
	}{{"a", true}, {"b", true}, {"c", false}} {
		got, err := e.TrackInCacheWindow(ctx, tc.id)
		if err != nil {
			t.Fatal(err)
		}
		if got != tc.want {
			t.Fatalf("track %s in cache window = %v, want %v", tc.id, got, tc.want)
		}
	}
	replaced := false
	err := e.ReplaceAudioIfOutsideCacheWindow(ctx, "a", func() error {
		replaced = true
		return nil
	})
	if !errors.Is(err, ErrTrackInCacheWindow) || replaced {
		t.Fatalf("finished cached track replace err=%v called=%v", err, replaced)
	}
	if err := e.ReplaceAudioIfOutsideCacheWindow(ctx, "c", func() error {
		replaced = true
		return nil
	}); err != nil || !replaced {
		t.Fatalf("outside track replace err=%v called=%v", err, replaced)
	}
	*clock = clock.Add(40 * time.Second)
	if got, err := e.TrackInCacheWindow(ctx, "a"); err != nil || got {
		t.Fatalf("track a after leaving window = %v err=%v", got, err)
	}
}

func TestHLSResumeFromLostPosition(t *testing.T) {
	ctx := context.Background()
	e, clock := setupDurationEngine(t, "deferred", 60, map[string]int64{"a": 150000, "b": 120000})
	if _, err := e.AppendTracks(ctx, []string{"a", "b"}); err != nil {
		t.Fatal(err)
	}
	if err := e.Play(ctx); err != nil {
		t.Fatal(err)
	}
	*clock = clock.Add(170 * time.Second)
	from := int64(5)
	manifest, err := e.HLSFrom(ctx, "cache", &from)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(manifest, "#EXT-X-MEDIA-SEQUENCE:5") {
		t.Fatalf("resume manifest sequence:\n%s", manifest)
	}
	if !strings.Contains(manifest, "/api/segment/a/seg_00005.m4s") || !strings.Contains(manifest, "/api/segment/b/seg_00005.m4s") {
		t.Fatalf("resume manifest did not span history to live edge:\n%s", manifest)
	}
	if !strings.HasSuffix(strings.TrimSpace(manifest), "/api/segment/b/seg_00005.m4s?v=1") {
		t.Fatalf("resume manifest should end at live edge:\n%s", manifest)
	}
	if count := strings.Count(manifest, "#EXT-X-DISCONTINUITY\n"); count != 1 {
		t.Fatalf("resume discontinuity count = %d:\n%s", count, manifest)
	}
	if count := strings.Count(manifest, "#EXTINF"); count != 39 {
		t.Fatalf("resume segment count = %d, want 39", count)
	}
}

func TestHLSResumeUnavailableForDeletedOrFutureHistory(t *testing.T) {
	ctx := context.Background()
	e, clock := setupDurationEngine(t, "deferred", 60, map[string]int64{"a": 150000, "b": 120000})
	if _, err := e.AppendTracks(ctx, []string{"a", "b"}); err != nil {
		t.Fatal(err)
	}
	if err := e.Play(ctx); err != nil {
		t.Fatal(err)
	}
	*clock = clock.Add(170 * time.Second)
	e.InvalidateTimeline(ctx, []string{"a"})
	from := int64(5)
	if _, err := e.HLSFrom(ctx, "cache", &from); !errors.Is(err, ErrResumeUnavailable) {
		t.Fatalf("deleted resume error = %v", err)
	}
	from = int64(10000)
	if _, err := e.HLSFrom(ctx, "cache", &from); !errors.Is(err, ErrResumeUnavailable) {
		t.Fatalf("future resume error = %v", err)
	}
}

func TestCacheHistoryCoverage600And3600Seconds(t *testing.T) {
	ctx := context.Background()
	for _, tc := range []struct {
		delay     int
		advance   time.Duration
		durations map[string]int64
	}{
		{600, 700 * time.Second, map[string]int64{"a": 200000, "b": 200000, "c": 200000}},
		{3600, 3700 * time.Second, map[string]int64{"a": 300000, "b": 300000, "c": 300000}},
	} {
		setupDelay := tc.delay
		if setupDelay > 600 {
			setupDelay = 600
		}
		e, clock := setupDurationEngine(t, "deferred", setupDelay, tc.durations)
		if tc.delay > setupDelay {
			cfg, err := settings.Load(ctx, e.db)
			if err != nil {
				t.Fatal(err)
			}
			cfg.CacheExtended = true
			cfg.CacheSeconds = tc.delay
			if err := settings.Save(ctx, e.db, cfg); err != nil {
				t.Fatal(err)
			}
			if err := e.ReloadSettings(ctx); err != nil {
				t.Fatal(err)
			}
		}
		if _, err := e.AppendTracks(ctx, []string{"a", "b", "c"}); err != nil {
			t.Fatal(err)
		}
		if err := e.Play(ctx); err != nil {
			t.Fatal(err)
		}
		*clock = clock.Add(tc.advance)
		status, err := e.Status(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if !status.Cache.Ready || status.Cache.Position == nil {
			t.Fatalf("delay %d cache not ready: %+v", tc.delay, status.Cache)
		}
		manifest, err := e.HLS(ctx, "cache")
		if err != nil {
			t.Fatalf("delay %d cache HLS: %v", tc.delay, err)
		}
		want := tc.delay / 4
		if got := strings.Count(manifest, "#EXTINF"); got < want-5 || got > want+5 {
			t.Fatalf("delay %d cache segments = %d, want about %d", tc.delay, got, want)
		}
	}
}

func TestCacheTargetDegradesPastDeletedHistory(t *testing.T) {
	ctx := context.Background()
	e, clock := setupDurationEngine(t, "deferred", 60, map[string]int64{
		"a": 40000, "b": 40000, "c": 40000, "d": 40000,
	})
	if _, err := e.AppendTracks(ctx, []string{"a", "b", "c", "d"}); err != nil {
		t.Fatal(err)
	}
	if err := e.Play(ctx); err != nil {
		t.Fatal(err)
	}
	*clock = clock.Add(130 * time.Second)
	if _, err := e.Status(ctx); err != nil {
		t.Fatal(err)
	}
	e.InvalidateTimeline(ctx, []string{"b"})
	status, err := e.Status(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if !status.Cache.Ready || status.Cache.Position == nil {
		t.Fatalf("cache not ready after deleted history: %+v", status.Cache)
	}
	if status.Cache.Position.TrackID != "c" || status.Cache.Position.OffsetMS != 0 || !status.Cache.Position.Degraded {
		t.Fatalf("degraded cache target = %+v", status.Cache.Position)
	}
	manifest, err := e.HLS(ctx, "cache")
	if err != nil {
		t.Fatalf("cache HLS after deleted history: %v", err)
	}
	if !strings.Contains(manifest, "#EXT-X-MEDIA-SEQUENCE:20") {
		t.Fatalf("degraded cache first sequence mismatch:\n%s", manifest)
	}
	if count := strings.Count(manifest, "#EXTINF"); count != 13 {
		t.Fatalf("degraded cache segment count = %d, want 13:\n%s", count, manifest)
	}
	if count := strings.Count(manifest, "#EXT-X-DISCONTINUITY\n"); count != 1 {
		t.Fatalf("degraded cache discontinuity count = %d, want 1:\n%s", count, manifest)
	}
	if !strings.HasSuffix(strings.TrimSpace(manifest), "/api/segment/d/seg_00002.m4s?v=1") {
		t.Fatalf("degraded cache did not end at live edge:\n%s", manifest)
	}
}
