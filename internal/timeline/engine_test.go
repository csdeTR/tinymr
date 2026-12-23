package timeline

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/csdeTR/tinymr/internal/catalog"
	"github.com/csdeTR/tinymr/internal/settings"
	"github.com/csdeTR/tinymr/internal/store"
)

func setupEngine(t *testing.T, cacheMode string, cacheSeconds int) (*Engine, *catalog.Catalog, *store.Store, *time.Time) {
	t.Helper()
	ctx := context.Background()
	st, err := store.Open(ctx, filepath.Join(t.TempDir(), "tinymr.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	cat := catalog.New(st)
	dir, err := cat.CreateDir(ctx, nil, "default")
	if err != nil {
		t.Fatal(err)
	}
	now := time.Unix(1_800_000_000, 0)
	for _, id := range []string{"a", "b", "c"} {
		track := catalog.Track{
			ID: id, DirID: dir.ID, Title: id, DurationMS: 12000, Bitrate: 128,
			SampleRate: 48000, Channels: 2, SegmentCount: 3,
			Segments: []catalog.Segment{
				{Name: "seg_00000.m4s", DurationMS: 4000},
				{Name: "seg_00001.m4s", DurationMS: 4000},
				{Name: "seg_00002.m4s", DurationMS: 4000},
			},
			LibraryPath: "default/" + id, CreatedAt: now.UnixMilli(), UpdatedAt: now.UnixMilli(),
		}
		if err := cat.CreateTrack(ctx, track); err != nil {
			t.Fatal(err)
		}
	}
	cfg := settings.Default()
	cfg.CacheMode = cacheMode
	cfg.CacheSeconds = cacheSeconds
	cfg.AutoShuffle = false
	if err := settings.Save(ctx, st.DB, cfg); err != nil {
		t.Fatal(err)
	}
	e := New(st.DB, cat)
	e.now = func() time.Time { return now }
	return e, cat, st, &now
}

func TestTransitionFailureDoesNotAdvance(t *testing.T) {
	ctx := context.Background()
	e, _, st, clock := setupEngine(t, "deferred", 60)
	if _, err := e.AppendTracks(ctx, []string{"a", "b"}); err != nil {
		t.Fatal(err)
	}
	if err := e.Play(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := st.DB.ExecContext(ctx, `CREATE TRIGGER fail_history BEFORE INSERT ON history BEGIN SELECT RAISE(ABORT, 'fail'); END`); err != nil {
		t.Fatal(err)
	}
	*clock = clock.Add(13 * time.Second)
	status, err := e.Status(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if status.Current.TrackID != "a" || len(status.Queue) != 1 || status.Queue[0].TrackID != "b" {
		t.Fatalf("failed transition advanced state: %+v", status)
	}
	history, err := e.History(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(history) != 0 {
		t.Fatalf("history after failed transition: %+v", history)
	}
	if _, err := st.DB.ExecContext(ctx, `DROP TRIGGER fail_history`); err != nil {
		t.Fatal(err)
	}
	status, err = e.Status(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if status.Current.TrackID != "b" || len(status.Queue) != 1 || status.Queue[0].TrackID != "a" {
		t.Fatalf("retry after failure: %+v", status)
	}
}

func TestPlaybackTransitionsPauseStop(t *testing.T) {
	ctx := context.Background()
	e, _, st, clock := setupEngine(t, "deferred", 60)
	if _, err := e.AppendTracks(ctx, []string{"a", "b"}); err != nil {
		t.Fatal(err)
	}
	if err := e.Play(ctx); err != nil {
		t.Fatal(err)
	}
	status, err := e.Status(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if status.Current.TrackID != "a" || len(status.Queue) != 1 || status.Queue[0].TrackID != "b" {
		t.Fatalf("unexpected initial state: %+v", status)
	}

	*clock = clock.Add(13 * time.Second)
	status, err = e.Status(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if status.Current.TrackID != "b" || status.Current.PositionMS < 900 || status.Current.PositionMS > 1100 {
		t.Fatalf("transition failed: %+v", status.Current)
	}
	if len(status.Queue) != 1 || status.Queue[0].TrackID != "a" {
		t.Fatalf("queue after transition: %+v", status.Queue)
	}
	if status.ShuffleCount != 1 {
		t.Fatalf("shuffle count after transition = %d", status.ShuffleCount)
	}
	history, err := e.History(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(history) != 1 || history[0].TrackID != "a" {
		t.Fatalf("history: %+v", history)
	}

	if err := e.Stop(ctx); err != nil {
		t.Fatal(err)
	}
	status, err = e.Status(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if status.Current.TrackID != "" {
		t.Fatalf("stop left current track: %+v", status.Current)
	}
	if len(status.Queue) != 2 {
		t.Fatalf("stop queue = %+v", status.Queue)
	}

	var playing int
	var trackID *string
	if err := st.DB.QueryRowContext(ctx, `SELECT playing, track_id FROM playhead WHERE id = 1`).Scan(&playing, &trackID); err != nil {
		t.Fatal(err)
	}
	if playing != 0 || trackID != nil {
		t.Fatalf("playhead not cleared: playing=%d track=%v", playing, trackID)
	}
}

func TestCacheReadinessAndHLS(t *testing.T) {
	ctx := context.Background()
	e, _, _, clock := setupEngine(t, "deferred", 60)
	if _, err := e.AppendTracks(ctx, []string{"a", "b", "c"}); err != nil {
		t.Fatal(err)
	}
	if err := e.Play(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := e.HLS(ctx, "cache"); !errors.Is(err, ErrCacheNotReady) {
		t.Fatalf("cache HLS before ready: %v", err)
	}
	live, err := e.HLS(ctx, "live")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(live, "#EXT-X-MAP") || !strings.Contains(live, "/api/segment/a/seg_00000.m4s") {
		t.Fatalf("unexpected live manifest:\n%s", live)
	}

	*clock = clock.Add(61 * time.Second)
	status, err := e.Status(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if !status.Cache.Ready || status.Cache.Position == nil {
		t.Fatalf("cache not ready: %+v", status.Cache)
	}
	cache, err := e.HLS(ctx, "cache")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(cache, "#EXT-X-MAP") || strings.Contains(cache, "#EXT-X-ENDLIST") {
		t.Fatalf("unexpected cache manifest:\n%s", cache)
	}
	if count := strings.Count(cache, "#EXTINF"); count != 16 {
		t.Fatalf("cache manifest segment count = %d, want 16:\n%s", count, cache)
	}
	if !strings.Contains(cache, "#EXT-X-MEDIA-SEQUENCE:0") {
		t.Fatalf("cache manifest media sequence mismatch:\n%s", cache)
	}
	if !strings.HasSuffix(strings.TrimSpace(cache), "/api/segment/c/seg_00000.m4s?v=1") {
		t.Fatalf("cache manifest should end at the live edge:\n%s", cache)
	}
	if count := strings.Count(cache, "#EXT-X-DISCONTINUITY\n"); count != 5 {
		t.Fatalf("cache manifest discontinuity count = %d, want 5:\n%s", count, cache)
	}
}

func TestRefreshCurrentKeepsPlaybackPosition(t *testing.T) {
	ctx := context.Background()
	e, _, st, clock := setupEngine(t, "deferred", 60)
	if _, err := e.AppendTracks(ctx, []string{"a", "b"}); err != nil {
		t.Fatal(err)
	}
	if err := e.Play(ctx); err != nil {
		t.Fatal(err)
	}
	*clock = clock.Add(5 * time.Second)
	before, err := e.Status(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.DB.ExecContext(ctx, `UPDATE tracks SET library_path = 'default/moved' WHERE id = 'a'`); err != nil {
		t.Fatal(err)
	}
	if err := e.RefreshCurrent(ctx); err != nil {
		t.Fatal(err)
	}
	after, err := e.Status(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if before.Current.PositionMS != after.Current.PositionMS {
		t.Fatalf("position moved from %d to %d", before.Current.PositionMS, after.Current.PositionMS)
	}
	if e.current == nil || e.current.track.LibraryPath != "default/moved" {
		t.Fatalf("current snapshot not refreshed: %+v", e.current)
	}
}

func TestShuffleIntervalResetAndQueueChangeToggle(t *testing.T) {
	ctx := context.Background()
	e, _, st, clock := setupEngine(t, "deferred", 60)
	cfg := settings.Default()
	cfg.CacheMode = "deferred"
	cfg.CacheSeconds = 60
	cfg.AutoShuffle = true
	cfg.ShuffleAfter = 2
	cfg.ShuffleResetOnQueueChange = false
	if err := settings.Save(ctx, st.DB, cfg); err != nil {
		t.Fatal(err)
	}
	if err := e.ReloadSettings(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := e.AppendTracks(ctx, []string{"a", "b", "c"}); err != nil {
		t.Fatal(err)
	}
	if err := e.Play(ctx); err != nil {
		t.Fatal(err)
	}
	*clock = clock.Add(13 * time.Second)
	status, err := e.Status(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if status.ShuffleCount != 1 {
		t.Fatalf("shuffle count after first transition = %d", status.ShuffleCount)
	}
	orderBefore := []string{}
	for _, item := range status.Queue {
		orderBefore = append(orderBefore, item.TrackID)
	}
	if err := e.ResetShuffleCount(ctx); err != nil {
		t.Fatal(err)
	}
	status, err = e.Status(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if status.ShuffleCount != 0 || status.Current.TrackID == "" || !status.Current.Playing {
		t.Fatalf("reset shuffle state = count:%d current:%+v", status.ShuffleCount, status.Current)
	}
	if len(status.Queue) != len(orderBefore) {
		t.Fatalf("reset changed queue: %+v", status.Queue)
	}
	for i := range orderBefore {
		if status.Queue[i].TrackID != orderBefore[i] {
			t.Fatalf("reset reordered queue: before=%v after=%+v", orderBefore, status.Queue)
		}
	}
	*clock = clock.Add(13 * time.Second)
	status, err = e.Status(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if status.ShuffleCount != 1 {
		t.Fatalf("shuffle count after reset transition = %d", status.ShuffleCount)
	}
	if _, err := e.AppendTracks(ctx, []string{"a"}); err != nil {
		t.Fatal(err)
	}
	status, err = e.Status(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if status.ShuffleCount != 1 {
		t.Fatalf("queue change reset while disabled: count=%d", status.ShuffleCount)
	}
	cfg.ShuffleResetOnQueueChange = true
	if err := settings.Save(ctx, st.DB, cfg); err != nil {
		t.Fatal(err)
	}
	if err := e.ReloadSettings(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := e.AppendTracks(ctx, []string{"b"}); err != nil {
		t.Fatal(err)
	}
	status, err = e.Status(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if status.ShuffleCount != 0 {
		t.Fatalf("queue change reset while enabled: count=%d", status.ShuffleCount)
	}
	*clock = clock.Add(13 * time.Second)
	status, err = e.Status(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if status.ShuffleCount != 1 {
		t.Fatalf("shuffle count before configured threshold = %d", status.ShuffleCount)
	}
	*clock = clock.Add(13 * time.Second)
	status, err = e.Status(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if status.ShuffleCount != 0 {
		t.Fatalf("shuffle count after configured threshold = %d", status.ShuffleCount)
	}
}

func TestResetShuffleCountEmptyState(t *testing.T) {
	ctx := context.Background()
	e, _, _, _ := setupEngine(t, "deferred", 60)
	if err := e.ResetShuffleCount(ctx); err != nil {
		t.Fatal(err)
	}
	status, err := e.Status(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if status.ShuffleCount != 0 || status.Current.TrackID != "" {
		t.Fatalf("empty reset state = %+v", status)
	}
}

func TestCacheHLSWindowSpansTracks(t *testing.T) {
	ctx := context.Background()
	e, clock := setupDurationEngine(t, "deferred", 60, map[string]int64{"a": 150000, "b": 120000})
	if _, err := e.AppendTracks(ctx, []string{"a", "b"}); err != nil {
		t.Fatal(err)
	}
	if err := e.Play(ctx); err != nil {
		t.Fatal(err)
	}
	*clock = clock.Add(170 * time.Second)
	cache, err := e.HLS(ctx, "cache")
	if err != nil {
		t.Fatal(err)
	}
	if count := strings.Count(cache, "#EXTINF"); count != 17 {
		t.Fatalf("cache manifest segment count = %d, want 17:\n%s", count, cache)
	}
	if !strings.Contains(cache, "#EXT-X-MEDIA-SEQUENCE:27") {
		t.Fatalf("cache manifest media sequence mismatch:\n%s", cache)
	}
	if !strings.Contains(cache, "/api/segment/a/seg_00027.m4s") || !strings.Contains(cache, "/api/segment/b/seg_00005.m4s") {
		t.Fatalf("cache manifest should span a and b:\n%s", cache)
	}
	if count := strings.Count(cache, "#EXT-X-DISCONTINUITY\n"); count != 1 {
		t.Fatalf("cache manifest discontinuity count = %d, want 1:\n%s", count, cache)
	}
}

func TestCacheHLSWindowMatchesLiveEdge(t *testing.T) {
	ctx := context.Background()
	e, clock := setupDurationEngine(t, "deferred", 60, map[string]int64{"a": 150000, "b": 120000})
	if _, err := e.AppendTracks(ctx, []string{"a", "b"}); err != nil {
		t.Fatal(err)
	}
	if err := e.Play(ctx); err != nil {
		t.Fatal(err)
	}
	*clock = clock.Add(170 * time.Second)
	cache, err := e.HLS(ctx, "cache")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasSuffix(strings.TrimSpace(cache), "/api/segment/b/seg_00005.m4s?v=1") {
		t.Fatalf("cache manifest should end at b/seg_00005:\n%s", cache)
	}
	if strings.Contains(cache, "/api/segment/b/seg_00006.m4s") {
		t.Fatalf("cache manifest contains segments beyond the live edge:\n%s", cache)
	}
}

func TestCacheHLSWindowScalesWithCacheSeconds(t *testing.T) {
	ctx := context.Background()
	durations := map[string]int64{"a": 120000, "b": 120000, "c": 120000}
	small, smallClock := setupDurationEngine(t, "deferred", 60, durations)
	if _, err := small.AppendTracks(ctx, []string{"a", "b", "c"}); err != nil {
		t.Fatal(err)
	}
	if err := small.Play(ctx); err != nil {
		t.Fatal(err)
	}
	*smallClock = smallClock.Add(70 * time.Second)
	smallManifest, err := small.HLS(ctx, "cache")
	if err != nil {
		t.Fatal(err)
	}

	large, largeClock := setupDurationEngine(t, "deferred", 120, durations)
	if _, err := large.AppendTracks(ctx, []string{"a", "b", "c"}); err != nil {
		t.Fatal(err)
	}
	if err := large.Play(ctx); err != nil {
		t.Fatal(err)
	}
	*largeClock = largeClock.Add(130 * time.Second)
	largeManifest, err := large.HLS(ctx, "cache")
	if err != nil {
		t.Fatal(err)
	}

	smallCount := strings.Count(smallManifest, "#EXTINF")
	largeCount := strings.Count(largeManifest, "#EXTINF")
	if largeCount <= smallCount || largeCount < smallCount*7/5 {
		t.Fatalf("cache window did not scale: small=%d large=%d", smallCount, largeCount)
	}
}

func TestImmediateCache(t *testing.T) {
	ctx := context.Background()
	e, _, _, _ := setupEngine(t, "immediate", 60)
	if _, err := e.AppendTracks(ctx, []string{"a", "b", "c"}); err != nil {
		t.Fatal(err)
	}
	if err := e.Play(ctx); err != nil {
		t.Fatal(err)
	}
	status, err := e.Status(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if status.Current.TrackID == "" || !status.Cache.Ready {
		t.Fatalf("immediate cache not ready: %+v", status)
	}
	history, err := e.History(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(history) != 0 {
		t.Fatalf("skipping tracks should not write history: %+v", history)
	}
}

func TestEngineShutdownRestart(t *testing.T) {
	ctx := context.Background()
	e, _, _, _ := setupEngine(t, "deferred", 60)

	runCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	if err := e.Start(runCtx); err != nil {
		t.Fatal(err)
	}
	if err := e.Start(runCtx); err != nil {
		t.Fatalf("start should be idempotent: %v", err)
	}
	if _, err := e.AppendTracks(ctx, []string{"a"}); err != nil {
		t.Fatal(err)
	}
	if err := e.Play(ctx); err != nil {
		t.Fatal(err)
	}
	e.Shutdown()
	e.Shutdown()

	runCtx2, cancel2 := context.WithCancel(ctx)
	defer cancel2()
	if err := e.Start(runCtx2); err != nil {
		t.Fatalf("restart: %v", err)
	}
	status, err := e.Status(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if status.Current.TrackID != "a" {
		t.Fatalf("state not reloaded after restart: %+v", status)
	}
	e.Shutdown()
}

func setupDurationEngine(t *testing.T, cacheMode string, cacheSeconds int, durations map[string]int64) (*Engine, *time.Time) {
	t.Helper()
	ctx := context.Background()
	st, err := store.Open(ctx, filepath.Join(t.TempDir(), "tinymr.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	cat := catalog.New(st)
	dir, err := cat.CreateDir(ctx, nil, "default")
	if err != nil {
		t.Fatal(err)
	}
	now := time.Unix(1_800_000_000, 0)
	for _, id := range []string{"a", "b", "c", "d"} {
		duration := durations[id]
		if duration == 0 {
			continue
		}
		var segments []catalog.Segment
		for left := duration; left > 0; {
			part := int64(4000)
			if left < part {
				part = left
			}
			segments = append(segments, catalog.Segment{Name: fmt.Sprintf("seg_%05d.m4s", len(segments)), DurationMS: part})
			left -= part
		}
		track := catalog.Track{
			ID: id, DirID: dir.ID, Title: id, DurationMS: duration, Bitrate: 128,
			SampleRate: 48000, Channels: 2, SegmentCount: len(segments), Segments: segments,
			LibraryPath: "default/" + id, CreatedAt: now.UnixMilli(), UpdatedAt: now.UnixMilli(),
		}
		if err := cat.CreateTrack(ctx, track); err != nil {
			t.Fatal(err)
		}
	}
	cfg := settings.Default()
	cfg.CacheMode = cacheMode
	cfg.CacheSeconds = cacheSeconds
	cfg.AutoShuffle = false
	if err := settings.Save(ctx, st.DB, cfg); err != nil {
		t.Fatal(err)
	}
	e := New(st.DB, cat)
	e.now = func() time.Time { return now }
	return e, &now
}

func TestDeferredCacheMediaDelay(t *testing.T) {
	ctx := context.Background()
	e, clock := setupDurationEngine(t, "deferred", 60, map[string]int64{"a": 150000, "b": 120000})
	if _, err := e.AppendTracks(ctx, []string{"a", "b"}); err != nil {
		t.Fatal(err)
	}
	if err := e.Play(ctx); err != nil {
		t.Fatal(err)
	}
	*clock = clock.Add(70 * time.Second)
	status, err := e.Status(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if status.Current.TrackID != "a" || status.Current.PositionMS < 69000 || status.Current.PositionMS > 71000 {
		t.Fatalf("current = %+v", status.Current)
	}
	if status.Cache.Position == nil || status.Cache.Position.TrackID != "a" || status.Cache.Position.OffsetMS < 9000 || status.Cache.Position.OffsetMS > 11000 {
		t.Fatalf("cache = %+v", status.Cache)
	}

	*clock = clock.Add(110 * time.Second)
	status, err = e.Status(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if status.Current.TrackID != "b" || status.Current.PositionMS < 29000 || status.Current.PositionMS > 31000 {
		t.Fatalf("current after switch = %+v", status.Current)
	}
	if status.Cache.Position == nil || status.Cache.Position.TrackID != "a" || status.Cache.Position.OffsetMS < 119000 || status.Cache.Position.OffsetMS > 121000 {
		t.Fatalf("cache after switch = %+v", status.Cache)
	}
}

func TestImmediateCacheStartsAfterSkippedTrack(t *testing.T) {
	ctx := context.Background()
	e, _ := setupDurationEngine(t, "immediate", 60, map[string]int64{"a": 150000, "b": 120000, "c": 30000})
	if _, err := e.AppendTracks(ctx, []string{"c", "a", "b"}); err != nil {
		t.Fatal(err)
	}
	if err := e.Play(ctx); err != nil {
		t.Fatal(err)
	}
	status, err := e.Status(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if status.Current.TrackID != "a" || status.Current.PositionMS < 29000 || status.Current.PositionMS > 31000 {
		t.Fatalf("immediate current = %+v", status.Current)
	}
	if status.Cache.Position == nil || status.Cache.Position.TrackID != "c" || status.Cache.Position.OffsetMS > 1000 {
		t.Fatalf("immediate cache = %+v", status.Cache)
	}
}
