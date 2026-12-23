package timeline

import (
	"context"
	"database/sql"
	"errors"
	"log/slog"
	"math/rand"
	"sync"
	"time"

	"github.com/csdeTR/tinymr/internal/catalog"
	"github.com/csdeTR/tinymr/internal/settings"
)

var (
	ErrNoCurrent          = errors.New("no current track")
	ErrQueueEmpty         = errors.New("queue is empty")
	ErrCacheNotReady      = errors.New("cache stream is not ready")
	ErrResumeUnavailable  = errors.New("resume history is unavailable")
	ErrTrackInCacheWindow = errors.New("track is in the active cache window")
)

type ResumeUnavailableError struct {
	WindowFirstSeq int64
}

func (e *ResumeUnavailableError) Error() string {
	return ErrResumeUnavailable.Error()
}

func (e *ResumeUnavailableError) Unwrap() error {
	return ErrResumeUnavailable
}

type Current struct {
	TrackID      string `json:"trackId"`
	Title        string `json:"title"`
	Artist       string `json:"artist"`
	Album        string `json:"album"`
	Playing      bool   `json:"playing"`
	PositionMS   int64  `json:"positionMs"`
	DurationMS   int64  `json:"durationMs"`
	SegmentCount int    `json:"segmentCount"`
}

type QueueItem struct {
	TrackID    string `json:"trackId"`
	Title      string `json:"title"`
	Artist     string `json:"artist"`
	Album      string `json:"album"`
	DurationMS int64  `json:"durationMs"`
}

type Boundary struct {
	Scope    string `json:"scope"`
	Index    int    `json:"index,omitempty"`
	OffsetMS int64  `json:"offsetMs"`
	Loops    int    `json:"loops"`
}

type CachePosition struct {
	TrackID  string `json:"trackId"`
	Title    string `json:"title"`
	Artist   string `json:"artist"`
	Album    string `json:"album"`
	OffsetMS int64  `json:"offsetMs"`
	BehindMS int64  `json:"behindMs"`
	Degraded bool   `json:"degraded,omitempty"`
	seqBase  int64
}

type CacheStatus struct {
	Mode            string         `json:"mode"`
	TotalSeconds    int            `json:"totalSeconds"`
	ElapsedSeconds  int            `json:"elapsedSeconds"`
	Ready           bool           `json:"ready"`
	RemainingSecond int            `json:"remainingSeconds"`
	Position        *CachePosition `json:"position,omitempty"`
}

type Status struct {
	Current      Current     `json:"current"`
	Queue        []QueueItem `json:"queue"`
	Cache        CacheStatus `json:"cache"`
	ShuffleCount int         `json:"shuffleCount"`
}

type HistoryItem struct {
	TrackID    string `json:"trackId"`
	Title      string `json:"title"`
	Artist     string `json:"artist"`
	StartedAt  int64  `json:"startedAt"`
	DurationMS int64  `json:"durationMs"`
}

type currentState struct {
	track        catalog.Track
	title        string
	artist       string
	album        string
	playing      bool
	positionMS   int64
	anchor       time.Time
	mediaSeq     int64
	shuffleCount int
	cacheElapsed int64
}

type timelineItem struct {
	trackID    string
	durationMS int64
	seqBase    int64
	deleted    bool
}

type Engine struct {
	db          *sql.DB
	catalog     *catalog.Catalog
	now         func() time.Time
	mu          sync.Mutex
	current     *currentState
	loaded      bool
	queue       []QueueItem
	timeline    []timelineItem
	cfg         settings.Settings
	cfgLoaded   bool
	lastTick    time.Time
	lastPersist time.Time
	cancel      context.CancelFunc
	done        chan struct{}
}

func New(db *sql.DB, cat *catalog.Catalog) *Engine {
	return &Engine{db: db, catalog: cat, now: time.Now}
}

func (e *Engine) Start(ctx context.Context) error {
	e.mu.Lock()
	if !e.loaded {
		if err := e.loadLocked(ctx); err != nil {
			e.mu.Unlock()
			return err
		}
	}
	if e.cancel != nil {
		e.mu.Unlock()
		return nil
	}
	runCtx, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	e.cancel = cancel
	e.done = done
	e.mu.Unlock()
	go func() {
		defer close(done)
		e.loop(runCtx)
	}()
	return nil
}

func (e *Engine) Shutdown() {
	e.mu.Lock()
	cancel := e.cancel
	done := e.done
	e.cancel = nil
	e.done = nil
	e.mu.Unlock()
	if cancel != nil {
		cancel()
	}
	if done != nil {
		select {
		case <-done:
		case <-time.After(10 * time.Second):
		}
	}
	e.mu.Lock()
	e.loaded = false
	e.current = nil
	e.mu.Unlock()
}

func (e *Engine) loop(ctx context.Context) {
	ticker := time.NewTicker(200 * time.Millisecond)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			e.mu.Lock()
			e.persistLocked(ctx)
			e.mu.Unlock()
			return
		case <-ticker.C:
			e.mu.Lock()
			e.advanceLocked(ctx, e.now())
			if e.now().Sub(e.lastPersist) > 3*time.Second {
				e.persistLocked(ctx)
			}
			e.mu.Unlock()
		}
	}
}

func (e *Engine) loadLocked(ctx context.Context) error {
	e.loaded = false
	e.current = nil
	var (
		trackID      sql.NullString
		playing      int
		positionMS   int64
		mediaSeq     int64
		shuffleCount int
		cacheElapsed int64
		title        string
		artist       string
		album        string
	)
	err := e.db.QueryRowContext(ctx, `SELECT track_id, playing, position_ms, media_seq, shuffle_count,
		cache_elapsed_ms, title, artist, album FROM playhead WHERE id = 1`).Scan(
		&trackID, &playing, &positionMS, &mediaSeq, &shuffleCount, &cacheElapsed, &title, &artist, &album)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	if trackID.Valid && trackID.String != "" {
		track, err := e.catalog.Track(ctx, trackID.String)
		if err == nil {
			if title == "" {
				title = track.Title
			}
			if artist == "" {
				artist = track.Artist
			}
			if album == "" {
				album = track.Album
			}
			now := e.now()
			e.current = &currentState{
				track: track, title: title, artist: artist, album: album,
				playing: playing != 0, positionMS: positionMS, anchor: now,
				mediaSeq: mediaSeq, shuffleCount: shuffleCount, cacheElapsed: cacheElapsed,
			}
		}
	}
	if err := e.loadQueueLocked(ctx); err != nil {
		return err
	}
	if err := e.loadTimelineLocked(ctx); err != nil {
		return err
	}
	cfg, err := settings.Load(ctx, e.db)
	if err != nil {
		return err
	}
	e.cfg = cfg
	e.cfgLoaded = true
	e.loaded = true
	e.lastTick = e.now()
	e.lastPersist = e.lastTick
	if e.current != nil {
		e.ensureTimelineLocked(ctx)
	}
	return nil
}

func (e *Engine) loadQueueLocked(ctx context.Context) error {
	rows, err := e.db.QueryContext(ctx, `SELECT q.track_id, q.title, q.artist, q.album, t.duration_ms
		FROM queue_items q JOIN tracks t ON t.id = q.track_id ORDER BY q.position`)
	if err != nil {
		return err
	}
	defer rows.Close()
	queue := make([]QueueItem, 0)
	for rows.Next() {
		var item QueueItem
		if err := rows.Scan(&item.TrackID, &item.Title, &item.Artist, &item.Album, &item.DurationMS); err != nil {
			return err
		}
		queue = append(queue, item)
	}
	if err := rows.Err(); err != nil {
		return err
	}
	e.queue = queue
	return nil
}

func (e *Engine) loadTimelineLocked(ctx context.Context) error {
	rows, err := e.db.QueryContext(ctx, `SELECT track_id, duration_ms, seq_base, deleted
		FROM timeline_items ORDER BY seq_base DESC LIMIT 5000`)
	if err != nil {
		return err
	}
	defer rows.Close()
	items := make([]timelineItem, 0)
	for rows.Next() {
		var item timelineItem
		var deleted int
		if err := rows.Scan(&item.trackID, &item.durationMS, &item.seqBase, &deleted); err != nil {
			return err
		}
		item.deleted = deleted != 0
		items = append(items, item)
	}
	if err := rows.Err(); err != nil {
		return err
	}
	e.timeline = items
	return nil
}

func (e *Engine) ReloadSettings(ctx context.Context) error {
	e.mu.Lock()
	defer e.mu.Unlock()
	cfg, err := settings.Load(ctx, e.db)
	if err != nil {
		return err
	}
	e.cfg = cfg
	e.cfgLoaded = true
	return nil
}

func (e *Engine) settingsLocked(ctx context.Context) (settings.Settings, error) {
	if e.cfgLoaded {
		return e.cfg, nil
	}
	cfg, err := settings.Load(ctx, e.db)
	if err != nil {
		return settings.Settings{}, err
	}
	e.cfg = cfg
	e.cfgLoaded = true
	return cfg, nil
}

func (e *Engine) Reload(ctx context.Context) error {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.loaded = false
	e.current = nil
	return e.loadLocked(ctx)
}

func (e *Engine) RefreshCurrent(ctx context.Context) error {
	e.mu.Lock()
	defer e.mu.Unlock()
	if err := e.ensureLoadedLocked(ctx); err != nil {
		return err
	}
	if e.current == nil {
		return nil
	}
	track, err := e.catalog.Track(ctx, e.current.track.ID)
	if err != nil {
		return err
	}
	e.current.track = track
	return nil
}

func (e *Engine) ensureLoadedLocked(ctx context.Context) error {
	if e.loaded {
		return nil
	}
	return e.loadLocked(ctx)
}

func (e *Engine) advanceLocked(ctx context.Context, now time.Time) {
	if e.current == nil {
		e.lastTick = now
		return
	}
	if e.current.playing {
		if delta := now.Sub(e.lastTick).Milliseconds(); delta > 0 {
			e.current.cacheElapsed += delta
		}
	}
	e.lastTick = now
	if !e.current.playing {
		return
	}
	position := e.current.positionMS + now.Sub(e.current.anchor).Milliseconds()
	changed := false
	for guard := 0; guard < 1000 && e.current != nil && position >= e.current.track.DurationMS; guard++ {
		overshoot := position - e.current.track.DurationMS
		boundary := now.Add(-time.Duration(overshoot) * time.Millisecond)
		if !e.finishCurrentLocked(ctx, boundary) {
			return
		}
		if e.current == nil {
			return
		}
		position = overshoot
		changed = true
	}
	if e.current != nil {
		e.current.positionMS = position
		e.current.anchor = now
	}
	if changed {
		e.persistLocked(ctx)
	}
}

func (e *Engine) finishCurrentLocked(ctx context.Context, boundary time.Time) bool {
	if e.current == nil {
		return true
	}
	old := e.current
	queue := append([]QueueItem(nil), e.queue...)
	if len(queue) == 0 {
		slog.Error("advance queue", "error", "queue is empty")
		return false
	}
	oldItem := QueueItem{
		TrackID: old.track.ID, Title: old.title, Artist: old.artist, Album: old.album,
		DurationMS: old.track.DurationMS,
	}
	queue = append(queue, oldItem)
	old.shuffleCount++
	cfg, err := e.settingsLocked(ctx)
	if err != nil {
		slog.Error("load shuffle settings", "error", err)
		return false
	}
	if cfg.AutoShuffle && len(queue) > 1 && old.shuffleCount >= shuffleInterval(cfg.ShuffleAfter, len(queue)) {
		rand.Shuffle(len(queue), func(i, j int) { queue[i], queue[j] = queue[j], queue[i] })
		old.shuffleCount = 0
	}
	next := queue[0]
	remaining := queue[1:]
	nextTrack, err := e.catalog.Track(ctx, next.TrackID)
	if err != nil {
		slog.Error("queue track missing", "track", next.TrackID, "error", err)
		return false
	}
	old.mediaSeq += int64(old.track.SegmentCount)
	startedAt := boundary.Add(-time.Duration(old.track.DurationMS) * time.Millisecond).UnixMilli()
	nowMS := e.now().UnixMilli()

	tx, err := e.db.BeginTx(ctx, nil)
	if err != nil {
		slog.Error("advance queue", "error", err)
		return false
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, `INSERT INTO history (track_id, title, artist, started_at, duration_ms)
		VALUES (?, ?, ?, ?, ?)`, old.track.ID, old.title, old.artist, startedAt, old.track.DurationMS); err != nil {
		slog.Error("advance history", "error", err)
		return false
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM history WHERE id NOT IN
		(SELECT id FROM history ORDER BY id DESC LIMIT 200)`); err != nil {
		slog.Error("prune history", "error", err)
		return false
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM queue_items WHERE position =
		(SELECT MIN(position) FROM queue_items)`); err != nil {
		slog.Error("advance queue", "error", err)
		return false
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO queue_items (position, track_id, title, artist, album)
		SELECT COALESCE(MAX(position), -1) + 1, ?, ?, ?, ? FROM queue_items`,
		oldItem.TrackID, oldItem.Title, oldItem.Artist, oldItem.Album); err != nil {
		slog.Error("append queue item", "error", err)
		return false
	}
	if err := insertTimelineTx(ctx, tx, nextTrack, old.mediaSeq, nowMS); err != nil {
		slog.Error("record timeline", "track", nextTrack.ID, "error", err)
		return false
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM timeline_items WHERE id NOT IN
		(SELECT id FROM timeline_items ORDER BY seq_base DESC LIMIT 5000)`); err != nil {
		slog.Error("prune timeline", "error", err)
		return false
	}
	if _, err := tx.ExecContext(ctx, `UPDATE playhead SET track_id = ?, playing = 1, position_ms = 0,
		media_seq = ?, shuffle_count = ?, cache_elapsed_ms = ?, title = ?, artist = ?, album = ?, updated_at = ?
		WHERE id = 1`,
		nextTrack.ID, old.mediaSeq, old.shuffleCount, old.cacheElapsed,
		next.Title, next.Artist, next.Album, nowMS); err != nil {
		slog.Error("persist transition", "error", err)
		return false
	}
	if err := tx.Commit(); err != nil {
		slog.Error("advance transaction", "error", err)
		return false
	}
	e.queue = remaining
	e.current = &currentState{
		track: nextTrack, title: next.Title, artist: next.Artist, album: next.Album,
		playing: true, positionMS: 0, anchor: boundary,
		mediaSeq: old.mediaSeq, shuffleCount: old.shuffleCount, cacheElapsed: old.cacheElapsed,
	}
	e.addTimelineMemory(nextTrack, old.mediaSeq)
	e.lastPersist = e.now()
	return true
}

func (e *Engine) startItemLocked(ctx context.Context, item QueueItem, position int64, anchor time.Time, mediaSeq int64, shuffleCount int, cacheElapsed int64) {
	track, err := e.catalog.Track(ctx, item.TrackID)
	if err != nil {
		slog.Error("queue track missing", "track", item.TrackID, "error", err)
		e.current = nil
		return
	}
	title := item.Title
	if title == "" {
		title = track.Title
	}
	artist := item.Artist
	if artist == "" {
		artist = track.Artist
	}
	album := item.Album
	if album == "" {
		album = track.Album
	}
	e.current = &currentState{
		track: track, title: title, artist: artist, album: album,
		playing: true, positionMS: position, anchor: anchor,
		mediaSeq: mediaSeq, shuffleCount: shuffleCount, cacheElapsed: cacheElapsed,
	}
	if err := e.recordTimelineLocked(ctx, track, mediaSeq); err != nil {
		slog.Error("record timeline", "track", track.ID, "error", err)
	}
}

func (e *Engine) recordTimelineLocked(ctx context.Context, track catalog.Track, seqBase int64) error {
	tx, err := e.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err := insertTimelineTx(ctx, tx, track, seqBase, e.now().UnixMilli()); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM timeline_items WHERE id NOT IN
		(SELECT id FROM timeline_items ORDER BY seq_base DESC LIMIT 5000)`); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	e.addTimelineMemory(track, seqBase)
	return nil
}

func insertTimelineTx(ctx context.Context, tx *sql.Tx, track catalog.Track, seqBase, now int64) error {
	var exists int
	if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM timeline_items WHERE track_id = ? AND seq_base = ?`,
		track.ID, seqBase).Scan(&exists); err != nil {
		return err
	}
	if exists > 0 {
		return nil
	}
	_, err := tx.ExecContext(ctx, `INSERT INTO timeline_items
		(track_id, duration_ms, segment_count, seq_base, deleted, created_at)
		VALUES (?, ?, ?, ?, 0, ?)`,
		track.ID, track.DurationMS, track.SegmentCount, seqBase, now)
	return err
}

func (e *Engine) addTimelineMemory(track catalog.Track, seqBase int64) {
	for _, item := range e.timeline {
		if item.trackID == track.ID && item.seqBase == seqBase {
			return
		}
	}
	e.timeline = append(e.timeline, timelineItem{
		trackID: track.ID, durationMS: track.DurationMS, seqBase: seqBase,
	})
	for i := len(e.timeline) - 1; i > 0; i-- {
		if e.timeline[i].seqBase > e.timeline[i-1].seqBase {
			e.timeline[i], e.timeline[i-1] = e.timeline[i-1], e.timeline[i]
			continue
		}
		break
	}
	if len(e.timeline) > 5000 {
		e.timeline = e.timeline[:5000]
	}
}

func (e *Engine) clearTimelineLocked(ctx context.Context) {
	_, _ = e.db.ExecContext(ctx, `DELETE FROM timeline_items`)
	e.timeline = nil
}

func (e *Engine) InvalidateMissingTimeline(ctx context.Context) {
	_, _ = e.db.ExecContext(ctx, `UPDATE timeline_items SET deleted = 1
		WHERE track_id NOT IN (SELECT id FROM tracks)`)
	e.mu.Lock()
	for i := range e.timeline {
		e.timeline[i].deleted = true
	}
	e.mu.Unlock()
}

func (e *Engine) InvalidateTimeline(ctx context.Context, trackIDs []string) {
	if len(trackIDs) == 0 {
		return
	}
	targets := make(map[string]bool, len(trackIDs))
	for _, id := range trackIDs {
		if id == "" {
			continue
		}
		targets[id] = true
		_, _ = e.db.ExecContext(ctx, `UPDATE timeline_items SET deleted = 1 WHERE track_id = ?`, id)
	}
	e.mu.Lock()
	for i := range e.timeline {
		if targets[e.timeline[i].trackID] {
			e.timeline[i].deleted = true
		}
	}
	e.mu.Unlock()
}

func (e *Engine) ensureTimelineLocked(ctx context.Context) {
	if e.current == nil {
		return
	}
	if err := e.recordTimelineLocked(ctx, e.current.track, e.current.mediaSeq); err != nil {
		slog.Error("ensure timeline", "track", e.current.track.ID, "error", err)
	}
}

func (e *Engine) queueLocked(ctx context.Context) ([]QueueItem, error) {
	return append([]QueueItem(nil), e.queue...), nil
}

func (e *Engine) writeQueueLocked(ctx context.Context, items []QueueItem) error {
	tx, err := e.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, `DELETE FROM queue_items`); err != nil {
		return err
	}
	for position, item := range items {
		if _, err := tx.ExecContext(ctx, `INSERT INTO queue_items (position, track_id, title, artist, album)
			VALUES (?, ?, ?, ?, ?)`, position, item.TrackID, item.Title, item.Artist, item.Album); err != nil {
			return err
		}
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	e.queue = append([]QueueItem(nil), items...)
	return nil
}

func (e *Engine) persistLocked(ctx context.Context) {
	if !e.loaded {
		return
	}
	now := e.now()
	if e.current == nil {
		_, _ = e.db.ExecContext(ctx, `UPDATE playhead SET track_id = NULL, playing = 0, position_ms = 0,
			media_seq = 0, shuffle_count = 0, cache_elapsed_ms = 0, title = '', artist = '', album = '', updated_at = ?
			WHERE id = 1`, now.UnixMilli())
	} else {
		_, _ = e.db.ExecContext(ctx, `UPDATE playhead SET track_id = ?, playing = ?, position_ms = ?,
			media_seq = ?, shuffle_count = ?, cache_elapsed_ms = ?, title = ?, artist = ?, album = ?, updated_at = ?
			WHERE id = 1`,
			e.current.track.ID, boolInt(e.current.playing), e.current.positionMS, e.current.mediaSeq,
			e.current.shuffleCount, e.current.cacheElapsed, e.current.title, e.current.artist, e.current.album,
			now.UnixMilli())
	}
	e.lastPersist = now
}

type StatusLite struct {
	Current      Current     `json:"current"`
	Cache        CacheStatus `json:"cache"`
	ShuffleCount int         `json:"shuffleCount"`
}

func (e *Engine) statusLiteLocked(ctx context.Context, now time.Time) (StatusLite, error) {
	cfg, err := e.settingsLocked(ctx)
	if err != nil {
		return StatusLite{}, err
	}
	var status StatusLite
	if e.current != nil {
		status.ShuffleCount = e.current.shuffleCount
		position := e.current.positionMS
		if e.current.playing {
			position += now.Sub(e.current.anchor).Milliseconds()
		}
		if position > e.current.track.DurationMS {
			position = e.current.track.DurationMS
		}
		status.Current = Current{
			TrackID: e.current.track.ID, Title: e.current.title, Artist: e.current.artist, Album: e.current.album,
			Playing: e.current.playing, PositionMS: position, DurationMS: e.current.track.DurationMS,
			SegmentCount: e.current.track.SegmentCount,
		}
	}
	target, missingMS, err := e.cacheTargetLocked(ctx, cfg, now)
	if err != nil {
		return StatusLite{}, err
	}
	status.Cache = cacheStatus(cfg, status.Current.PositionMS, target, missingMS, e.current != nil)
	return status, nil
}

func (e *Engine) StatusLite(ctx context.Context) (StatusLite, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if err := e.ensureLoadedLocked(ctx); err != nil {
		return StatusLite{}, err
	}
	now := e.now()
	e.advanceLocked(ctx, now)
	return e.statusLiteLocked(ctx, now)
}

func (e *Engine) statusLocked(ctx context.Context, now time.Time) (Status, error) {
	queue, err := e.queueLocked(ctx)
	if err != nil {
		return Status{}, err
	}
	lite, err := e.statusLiteLocked(ctx, now)
	if err != nil {
		return Status{}, err
	}
	if queue == nil {
		queue = []QueueItem{}
	}
	return Status{Current: lite.Current, Queue: queue, Cache: lite.Cache, ShuffleCount: lite.ShuffleCount}, nil
}

func cacheStatus(cfg settings.Settings, livePos int64, target *CachePosition, missingMS int64, hasCurrent bool) CacheStatus {
	totalMS := int64(cfg.CacheSeconds) * 1000
	out := CacheStatus{Mode: cfg.CacheMode, TotalSeconds: cfg.CacheSeconds, Ready: target != nil}
	if !hasCurrent {
		out.RemainingSecond = cfg.CacheSeconds
		return out
	}
	if target == nil {
		out.RemainingSecond = int((missingMS + 999) / 1000)
		if out.RemainingSecond <= 0 && totalMS > 0 {
			out.RemainingSecond = 1
		}
		elapsed := totalMS - missingMS
		if elapsed < 0 {
			elapsed = 0
		}
		out.ElapsedSeconds = int(elapsed / 1000)
		return out
	}
	out.ElapsedSeconds = int(totalMS / 1000)
	out.Position = target
	if livePos > 0 && target.OffsetMS >= 0 {
		out.Position.BehindMS = totalMS
	}
	return out
}

func (e *Engine) cacheTargetLocked(ctx context.Context, cfg settings.Settings, now time.Time) (*CachePosition, int64, error) {
	if e.current == nil {
		return nil, int64(cfg.CacheSeconds) * 1000, nil
	}
	delay := int64(cfg.CacheSeconds) * 1000
	position := e.current.positionMS
	if e.current.playing {
		position += now.Sub(e.current.anchor).Milliseconds()
	}
	if position > e.current.track.DurationMS {
		position = e.current.track.DurationMS
	}
	if position < 0 {
		position = 0
	}
	if position >= delay {
		return &CachePosition{
			TrackID: e.current.track.ID, Title: e.current.title, Artist: e.current.artist,
			Album: e.current.album, OffsetMS: position - delay, BehindMS: delay, seqBase: e.current.mediaSeq,
		}, 0, nil
	}
	need := delay - position
	var fallbackID string
	var fallbackSeq int64
	fallback := func(needMS int64) (*CachePosition, int64, error) {
		if fallbackID == "" {
			return nil, needMS, nil
		}
		track, err := e.catalog.Track(ctx, fallbackID)
		if err != nil {
			fallbackID = ""
			return nil, needMS, nil
		}
		return &CachePosition{
			TrackID: track.ID, Title: track.Title, Artist: track.Artist, Album: track.Album,
			OffsetMS: 0, BehindMS: delay, Degraded: true, seqBase: fallbackSeq,
		}, needMS, nil
	}
	for _, item := range e.timeline {
		if item.seqBase >= e.current.mediaSeq {
			continue
		}
		if item.deleted {
			return fallback(need)
		}
		if need <= item.durationMS {
			track, err := e.catalog.Track(ctx, item.trackID)
			if err != nil {
				return fallback(need)
			}
			return &CachePosition{
				TrackID: track.ID, Title: track.Title, Artist: track.Artist, Album: track.Album,
				OffsetMS: item.durationMS - need, BehindMS: delay, seqBase: item.seqBase,
			}, 0, nil
		}
		fallbackID = item.trackID
		fallbackSeq = item.seqBase
		need -= item.durationMS
	}
	return nil, need, nil
}

func (e *Engine) cacheWindowTracksLocked(current *currentState, cfg settings.Settings, now time.Time) map[string]bool {
	tracks := make(map[string]bool)
	if current == nil {
		return tracks
	}
	tracks[current.track.ID] = true
	delay := int64(cfg.CacheSeconds) * 1000
	if delay <= 0 {
		return tracks
	}
	position := current.positionMS
	if current.playing {
		position += now.Sub(current.anchor).Milliseconds()
	}
	if position >= delay {
		return tracks
	}
	need := delay - position
	for _, item := range e.timeline {
		if item.seqBase >= current.mediaSeq {
			continue
		}
		tracks[item.trackID] = true
		if need <= item.durationMS {
			break
		}
		need -= item.durationMS
	}
	return tracks
}

func (e *Engine) TrackInCacheWindow(ctx context.Context, trackID string) (bool, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if err := e.ensureLoadedLocked(ctx); err != nil {
		return false, err
	}
	now := e.now()
	e.advanceLocked(ctx, now)
	cfg, err := e.settingsLocked(ctx)
	if err != nil {
		return false, err
	}
	tracks := e.cacheWindowTracksLocked(e.current, cfg, now)
	return tracks[trackID], nil
}

func (e *Engine) ReplaceAudioIfOutsideCacheWindow(ctx context.Context, trackID string, replace func() error) error {
	e.mu.Lock()
	defer e.mu.Unlock()
	if err := e.ensureLoadedLocked(ctx); err != nil {
		return err
	}
	now := e.now()
	e.advanceLocked(ctx, now)
	cfg, err := e.settingsLocked(ctx)
	if err != nil {
		return err
	}
	tracks := e.cacheWindowTracksLocked(e.current, cfg, now)
	if tracks[trackID] {
		return ErrTrackInCacheWindow
	}
	return replace()
}

func (e *Engine) Status(ctx context.Context) (Status, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if err := e.ensureLoadedLocked(ctx); err != nil {
		return Status{}, err
	}
	now := e.now()
	e.advanceLocked(ctx, now)
	return e.statusLocked(ctx, now)
}

func (e *Engine) Now(ctx context.Context) (Current, CacheStatus, error) {
	status, err := e.Status(ctx)
	return status.Current, status.Cache, err
}

func (e *Engine) History(ctx context.Context) ([]HistoryItem, error) {
	rows, err := e.db.QueryContext(ctx, `SELECT track_id, title, artist, started_at, duration_ms
		FROM history ORDER BY id DESC LIMIT 200`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var items []HistoryItem
	for rows.Next() {
		var item HistoryItem
		if err := rows.Scan(&item.TrackID, &item.Title, &item.Artist, &item.StartedAt, &item.DurationMS); err != nil {
			return nil, err
		}
		items = append(items, item)
	}
	if items == nil {
		items = []HistoryItem{}
	}
	return items, rows.Err()
}

func (e *Engine) AppendTracks(ctx context.Context, trackIDs []string) (int, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if err := e.ensureLoadedLocked(ctx); err != nil {
		return 0, err
	}
	e.advanceLocked(ctx, e.now())
	queue, err := e.queueLocked(ctx)
	if err != nil {
		return 0, err
	}
	added := 0
	for _, id := range trackIDs {
		track, err := e.catalog.Track(ctx, id)
		if err != nil {
			return added, err
		}
		queue = append(queue, QueueItem{TrackID: track.ID, Title: track.Title, Artist: track.Artist, Album: track.Album, DurationMS: track.DurationMS})
		added++
	}
	if added > 0 {
		if err := e.writeQueueLocked(ctx, queue); err != nil {
			return 0, err
		}
		e.resetShuffleForQueueChangeLocked(ctx)
	}
	return added, nil
}

func (e *Engine) AppendPlaylist(ctx context.Context, playlistID int64) (int, error) {
	_, items, err := e.catalog.Playlist(ctx, playlistID)
	if err != nil {
		return 0, err
	}
	return e.appendPlaylistItems(ctx, items)
}

func (e *Engine) appendPlaylistItems(ctx context.Context, items []catalog.PlaylistItem) (int, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if err := e.ensureLoadedLocked(ctx); err != nil {
		return 0, err
	}
	e.advanceLocked(ctx, e.now())
	queue, err := e.queueLocked(ctx)
	if err != nil {
		return 0, err
	}
	for _, item := range items {
		title := item.AliasTitle
		if title == "" {
			title = item.Title
		}
		artist := item.AliasArtist
		if artist == "" {
			artist = item.Artist
		}
		album := item.AliasAlbum
		if album == "" {
			album = item.Album
		}
		queue = append(queue, QueueItem{TrackID: item.TrackID, Title: title, Artist: artist, Album: album, DurationMS: item.DurationMS})
	}
	if err := e.writeQueueLocked(ctx, queue); err != nil {
		return 0, err
	}
	e.resetShuffleForQueueChangeLocked(ctx)
	return len(items), nil
}

func (e *Engine) ReplaceQueue(ctx context.Context, items []QueueItem) error {
	e.mu.Lock()
	defer e.mu.Unlock()
	if err := e.ensureLoadedLocked(ctx); err != nil {
		return err
	}
	e.advanceLocked(ctx, e.now())
	for i := range items {
		track, err := e.catalog.Track(ctx, items[i].TrackID)
		if err != nil {
			return err
		}
		items[i].DurationMS = track.DurationMS
		if items[i].Title == "" {
			items[i].Title = track.Title
		}
		if items[i].Artist == "" {
			items[i].Artist = track.Artist
		}
		if items[i].Album == "" {
			items[i].Album = track.Album
		}
	}
	if err := e.writeQueueLocked(ctx, items); err != nil {
		return err
	}
	e.resetShuffleForQueueChangeLocked(ctx)
	return nil
}

func (e *Engine) ShuffleQueue(ctx context.Context) error {
	e.mu.Lock()
	defer e.mu.Unlock()
	if err := e.ensureLoadedLocked(ctx); err != nil {
		return err
	}
	e.advanceLocked(ctx, e.now())
	queue, err := e.queueLocked(ctx)
	if err != nil {
		return err
	}
	rand.Shuffle(len(queue), func(i, j int) { queue[i], queue[j] = queue[j], queue[i] })
	if err := e.writeQueueLocked(ctx, queue); err != nil {
		return err
	}
	e.resetShuffleLocked(ctx)
	return nil
}

func (e *Engine) ClearQueue(ctx context.Context) error {
	e.mu.Lock()
	defer e.mu.Unlock()
	if err := e.ensureLoadedLocked(ctx); err != nil {
		return err
	}
	e.advanceLocked(ctx, e.now())
	if err := e.writeQueueLocked(ctx, nil); err != nil {
		return err
	}
	e.resetShuffleLocked(ctx)
	return nil
}

func (e *Engine) resetShuffleLocked(ctx context.Context) {
	if e.current != nil {
		e.current.shuffleCount = 0
	}
	e.persistLocked(ctx)
}

func (e *Engine) resetShuffleForQueueChangeLocked(ctx context.Context) {
	cfg, err := e.settingsLocked(ctx)
	if err != nil {
		slog.Error("load shuffle settings", "error", err)
		e.resetShuffleLocked(ctx)
		return
	}
	if cfg.ShuffleResetOnQueueChange {
		e.resetShuffleLocked(ctx)
	}
}

func shuffleInterval(configured, queueLen int) int {
	if configured > 0 {
		return configured
	}
	return queueLen
}

func (e *Engine) ResetShuffleCount(ctx context.Context) error {
	e.mu.Lock()
	defer e.mu.Unlock()
	if err := e.ensureLoadedLocked(ctx); err != nil {
		return err
	}
	e.advanceLocked(ctx, e.now())
	if e.current != nil {
		e.current.shuffleCount = 0
	}
	e.persistLocked(ctx)
	return nil
}

func (e *Engine) Play(ctx context.Context) error {
	e.mu.Lock()
	defer e.mu.Unlock()
	if err := e.ensureLoadedLocked(ctx); err != nil {
		return err
	}
	now := e.now()
	e.advanceLocked(ctx, now)
	if e.current != nil {
		if e.current.playing {
			return nil
		}
		if e.current.positionMS >= e.current.track.DurationMS {
			e.current.playing = true
			e.current.anchor = now
			e.lastTick = now
			e.advanceLocked(ctx, now)
			if e.current == nil || e.current.playing {
				e.persistLocked(ctx)
				return nil
			}
		}
		e.current.playing = true
		e.current.anchor = now
		e.lastTick = now
		e.persistLocked(ctx)
		return nil
	}
	queue, err := e.queueLocked(ctx)
	if err != nil {
		return err
	}
	if len(queue) == 0 {
		return ErrQueueEmpty
	}
	next := queue[0]
	if err := e.writeQueueLocked(ctx, queue[1:]); err != nil {
		return err
	}
	e.clearTimelineLocked(ctx)
	e.startItemLocked(ctx, next, 0, now, 0, 0, 0)
	if e.current == nil {
		return ErrNoCurrent
	}
	e.lastTick = now
	cfg, err := e.settingsLocked(ctx)
	if err != nil {
		return err
	}
	if cfg.CacheMode == "immediate" {
		if err := e.fastForwardLocked(ctx, int64(cfg.CacheSeconds)*1000, now); err != nil {
			return err
		}
		e.current.cacheElapsed = int64(cfg.CacheSeconds) * 1000
	}
	e.persistLocked(ctx)
	return nil
}

func (e *Engine) Stop(ctx context.Context) error {
	_, err := e.StopWithReport(ctx)
	return err
}

func (e *Engine) StopWithReport(ctx context.Context) (bool, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if err := e.ensureLoadedLocked(ctx); err != nil {
		return false, err
	}
	now := e.now()
	e.advanceLocked(ctx, now)
	stopped := e.current != nil
	if stopped {
		queue, err := e.queueLocked(ctx)
		if err != nil {
			return false, err
		}
		queue = append(queue, QueueItem{
			TrackID: e.current.track.ID, Title: e.current.title, Artist: e.current.artist, Album: e.current.album,
			DurationMS: e.current.track.DurationMS,
		})
		if err := e.writeQueueLocked(ctx, queue); err != nil {
			return false, err
		}
	}
	e.current = nil
	e.clearTimelineLocked(ctx)
	e.lastTick = now
	e.persistLocked(ctx)
	return stopped, nil
}

func (e *Engine) fastForwardLocked(ctx context.Context, mediaMS int64, now time.Time) error {
	remaining := mediaMS
	for guard := 0; guard < 5000 && remaining > 0; guard++ {
		if e.current == nil {
			break
		}
		left := e.current.track.DurationMS - e.current.positionMS
		if remaining < left {
			e.current.positionMS += remaining
			e.current.anchor = now
			return nil
		}
		remaining -= left
		queue, err := e.queueLocked(ctx)
		if err != nil {
			return err
		}
		queue = append(queue, QueueItem{
			TrackID: e.current.track.ID, Title: e.current.title, Artist: e.current.artist, Album: e.current.album,
			DurationMS: e.current.track.DurationMS,
		})
		next := queue[0]
		e.current.mediaSeq += int64(e.current.track.SegmentCount)
		if err := e.writeQueueLocked(ctx, queue[1:]); err != nil {
			return err
		}
		seq := e.current.mediaSeq
		e.startItemLocked(ctx, next, 0, now, seq, 0, 0)
		if e.current == nil {
			return ErrNoCurrent
		}
	}
	e.current.anchor = now
	e.current.shuffleCount = 0
	return nil
}

func (e *Engine) hlsState(ctx context.Context) (*currentState, []QueueItem, settings.Settings, *CachePosition, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if err := e.ensureLoadedLocked(ctx); err != nil {
		return nil, nil, settings.Settings{}, nil, err
	}
	now := e.now()
	e.advanceLocked(ctx, now)
	if e.current == nil {
		return nil, nil, settings.Settings{}, nil, ErrNoCurrent
	}
	cfg, err := e.settingsLocked(ctx)
	if err != nil {
		return nil, nil, settings.Settings{}, nil, err
	}
	snapshot := *e.current
	snapshot.positionMS = snapshot.positionMS + now.Sub(snapshot.anchor).Milliseconds()
	if snapshot.positionMS > snapshot.track.DurationMS {
		snapshot.positionMS = snapshot.track.DurationMS
	}
	queue, err := e.queueLocked(ctx)
	if err != nil {
		return nil, nil, settings.Settings{}, nil, err
	}
	target, _, err := e.cacheTargetLocked(ctx, cfg, now)
	if err != nil {
		return nil, nil, settings.Settings{}, nil, err
	}
	return &snapshot, queue, cfg, target, nil
}

func boolInt(value bool) int {
	if value {
		return 1
	}
	return 0
}
