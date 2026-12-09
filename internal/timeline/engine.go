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
	ErrNoCurrent     = errors.New("no current track")
	ErrQueueEmpty    = errors.New("queue is empty")
	ErrCacheNotReady = errors.New("cache stream is not ready")
)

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

type CacheStatus struct {
	Mode            string    `json:"mode"`
	TotalSeconds    int       `json:"totalSeconds"`
	ElapsedSeconds  int       `json:"elapsedSeconds"`
	Ready           bool      `json:"ready"`
	RemainingSecond int       `json:"remainingSeconds"`
	Prefetch        *Boundary `json:"prefetch,omitempty"`
}

type Status struct {
	Current Current     `json:"current"`
	Queue   []QueueItem `json:"queue"`
	Cache   CacheStatus `json:"cache"`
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

type Engine struct {
	db          *sql.DB
	catalog     *catalog.Catalog
	now         func() time.Time
	mu          sync.Mutex
	current     *currentState
	loaded      bool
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
	e.loaded = true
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
	e.lastTick = e.now()
	e.lastPersist = e.lastTick
	return nil
}

func (e *Engine) Reload(ctx context.Context) error {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.loaded = false
	e.current = nil
	return e.loadLocked(ctx)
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
		e.finishCurrentLocked(ctx, boundary)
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

func (e *Engine) finishCurrentLocked(ctx context.Context, boundary time.Time) {
	if e.current == nil {
		return
	}
	old := e.current
	queue, err := e.queueLocked(ctx)
	if err != nil {
		slog.Error("load queue", "error", err)
		return
	}
	queue = append(queue, QueueItem{
		TrackID: old.track.ID, Title: old.title, Artist: old.artist, Album: old.album,
		DurationMS: old.track.DurationMS,
	})
	startedAt := boundary.Add(-time.Duration(old.track.DurationMS) * time.Millisecond).UnixMilli()
	if _, err := e.db.ExecContext(ctx, `INSERT INTO history (track_id, title, artist, started_at, duration_ms)
		VALUES (?, ?, ?, ?, ?)`, old.track.ID, old.title, old.artist, startedAt, old.track.DurationMS); err == nil {
		_, _ = e.db.ExecContext(ctx, `DELETE FROM history WHERE id NOT IN
			(SELECT id FROM history ORDER BY id DESC LIMIT 200)`)
	}
	old.shuffleCount++
	cfg, _ := settings.Load(ctx, e.db)
	if cfg.AutoShuffle && len(queue) > 1 && old.shuffleCount >= len(queue) {
		rand.Shuffle(len(queue), func(i, j int) { queue[i], queue[j] = queue[j], queue[i] })
		old.shuffleCount = 0
	}
	old.mediaSeq += int64(old.track.SegmentCount)
	next := queue[0]
	remaining := queue[1:]
	if err := e.writeQueueLocked(ctx, remaining); err != nil {
		slog.Error("advance queue", "error", err)
		return
	}
	e.startItemLocked(ctx, next, 0, boundary, old.mediaSeq, old.shuffleCount, old.cacheElapsed)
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
}

func (e *Engine) queueLocked(ctx context.Context) ([]QueueItem, error) {
	rows, err := e.db.QueryContext(ctx, `SELECT q.track_id, q.title, q.artist, q.album, t.duration_ms
		FROM queue_items q JOIN tracks t ON t.id = q.track_id ORDER BY q.position`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var items []QueueItem
	for rows.Next() {
		var item QueueItem
		if err := rows.Scan(&item.TrackID, &item.Title, &item.Artist, &item.Album, &item.DurationMS); err != nil {
			return nil, err
		}
		items = append(items, item)
	}
	return items, rows.Err()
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
	return tx.Commit()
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

func (e *Engine) statusLocked(ctx context.Context, now time.Time) (Status, error) {
	queue, err := e.queueLocked(ctx)
	if err != nil {
		return Status{}, err
	}
	cfg, err := settings.Load(ctx, e.db)
	if err != nil {
		return Status{}, err
	}
	status := Status{Queue: queue, Cache: cacheStatus(cfg, e.current)}
	if e.current != nil {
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
		if status.Cache.Ready {
			status.Cache.Prefetch = prefetchBoundary(position, e.current.track.DurationMS, queue, int64(cfg.CacheSeconds)*1000)
		}
	}
	if status.Queue == nil {
		status.Queue = []QueueItem{}
	}
	return status, nil
}

func cacheStatus(cfg settings.Settings, current *currentState) CacheStatus {
	totalMS := int64(cfg.CacheSeconds) * 1000
	out := CacheStatus{Mode: cfg.CacheMode, TotalSeconds: cfg.CacheSeconds}
	if current == nil {
		return out
	}
	elapsed := current.cacheElapsed
	if elapsed > totalMS {
		elapsed = totalMS
	}
	out.ElapsedSeconds = int(elapsed / 1000)
	out.Ready = current.cacheElapsed >= totalMS
	if !out.Ready {
		remaining := (totalMS - elapsed + 999) / 1000
		out.RemainingSecond = int(remaining)
	}
	return out
}

func prefetchBoundary(position, currentDuration int64, queue []QueueItem, cacheMS int64) *Boundary {
	cycle := currentDuration
	for _, item := range queue {
		cycle += item.DurationMS
	}
	if cycle <= 0 {
		return nil
	}
	target := position + cacheMS
	loops := 0
	for target >= cycle && loops < 1000 {
		target -= cycle
		loops++
	}
	if target < currentDuration {
		return &Boundary{Scope: "current", OffsetMS: target, Loops: loops}
	}
	target -= currentDuration
	for i, item := range queue {
		if target < item.DurationMS {
			return &Boundary{Scope: "queue", Index: i + 1, OffsetMS: target, Loops: loops}
		}
		target -= item.DurationMS
	}
	return &Boundary{Scope: "current", OffsetMS: target, Loops: loops}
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
		e.resetShuffleLocked(ctx)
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
	e.resetShuffleLocked(ctx)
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
	e.resetShuffleLocked(ctx)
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
	e.startItemLocked(ctx, next, 0, now, 0, 0, 0)
	if e.current == nil {
		return ErrNoCurrent
	}
	e.lastTick = now
	cfg, err := settings.Load(ctx, e.db)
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

func (e *Engine) Pause(ctx context.Context) error {
	e.mu.Lock()
	defer e.mu.Unlock()
	if err := e.ensureLoadedLocked(ctx); err != nil {
		return err
	}
	now := e.now()
	e.advanceLocked(ctx, now)
	if e.current == nil {
		return ErrNoCurrent
	}
	if e.current.playing {
		position := e.current.positionMS + now.Sub(e.current.anchor).Milliseconds()
		if position > e.current.track.DurationMS {
			position = e.current.track.DurationMS
		}
		e.current.positionMS = position
		e.current.playing = false
		e.current.anchor = now
	}
	e.lastTick = now
	e.persistLocked(ctx)
	return nil
}

func (e *Engine) Stop(ctx context.Context) error {
	e.mu.Lock()
	defer e.mu.Unlock()
	if err := e.ensureLoadedLocked(ctx); err != nil {
		return err
	}
	now := e.now()
	e.advanceLocked(ctx, now)
	if e.current != nil {
		queue, err := e.queueLocked(ctx)
		if err != nil {
			return err
		}
		queue = append(queue, QueueItem{
			TrackID: e.current.track.ID, Title: e.current.title, Artist: e.current.artist, Album: e.current.album,
			DurationMS: e.current.track.DurationMS,
		})
		if err := e.writeQueueLocked(ctx, queue); err != nil {
			return err
		}
	}
	e.current = nil
	e.lastTick = now
	e.persistLocked(ctx)
	return nil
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

func (e *Engine) currentForHLS(ctx context.Context) (*currentState, []QueueItem, settings.Settings, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if err := e.ensureLoadedLocked(ctx); err != nil {
		return nil, nil, settings.Settings{}, err
	}
	now := e.now()
	e.advanceLocked(ctx, now)
	if e.current == nil {
		return nil, nil, settings.Settings{}, ErrNoCurrent
	}
	cfg, err := settings.Load(ctx, e.db)
	if err != nil {
		return nil, nil, settings.Settings{}, err
	}
	snapshot := *e.current
	snapshot.positionMS = snapshot.positionMS + now.Sub(snapshot.anchor).Milliseconds()
	if snapshot.positionMS > snapshot.track.DurationMS {
		snapshot.positionMS = snapshot.track.DurationMS
	}
	queue, err := e.queueLocked(ctx)
	if err != nil {
		return nil, nil, settings.Settings{}, err
	}
	return &snapshot, queue, cfg, nil
}

func boolInt(value bool) int {
	if value {
		return 1
	}
	return 0
}
