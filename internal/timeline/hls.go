package timeline

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"math"
	"strings"

	"github.com/csdeTR/tinymr/internal/catalog"
	"github.com/csdeTR/tinymr/internal/settings"
)

type hlsEntry struct {
	trackID       string
	version       int64
	segment       catalog.Segment
	discontinuity bool
}

func (e *Engine) HLS(ctx context.Context, mode string) (string, error) {
	return e.HLSFrom(ctx, mode, nil)
}

func (e *Engine) HLSFrom(ctx context.Context, mode string, fromSeq *int64) (string, error) {
	current, queue, _, target, err := e.hlsState(ctx)
	if err != nil {
		return "", err
	}
	var entries []hlsEntry
	var firstSeq int64
	if mode == "cache" {
		if fromSeq != nil {
			entries, firstSeq, err = e.buildResumeEntries(ctx, current, *fromSeq)
			if err != nil {
				return "", err
			}
		} else {
			if target == nil {
				return "", ErrCacheNotReady
			}
			entries, firstSeq, err = e.buildCacheEntries(ctx, current, queue, target)
			if err != nil {
				return "", err
			}
		}
	} else {
		entries, firstSeq = e.buildEntries(ctx, current, queue, 0)
	}
	if len(entries) == 0 {
		return "", ErrNoCurrent
	}
	return renderManifest(entries, firstSeq), nil
}

func (e *Engine) buildEntries(ctx context.Context, current *currentState, queue []QueueItem, windowMS int64) ([]hlsEntry, int64) {
	original := current.track
	curTrack := current.track
	index, _ := segmentIndex(curTrack.Segments, current.positionMS)
	firstSeq := current.mediaSeq + int64(index)
	seq := firstSeq
	remaining := windowMS
	queuePos := 0
	loops := 0
	firstTrack := true
	var entries []hlsEntry

	for len(entries) < 30000 && loops < 1000 {
		segments := curTrack.Segments
		if index >= len(segments) {
			index = len(segments) - 1
		}
		for i := index; i < len(segments); i++ {
			entries = append(entries, hlsEntry{
				trackID:       curTrack.ID,
				version:       curTrack.AudioVersion,
				segment:       segments[i],
				discontinuity: !firstTrack && i == index,
			})
			remaining -= segments[i].DurationMS
			seq++
			if windowMS == 0 && len(entries) >= 3 {
				break
			}
			if windowMS > 0 && remaining <= 0 && len(entries) >= 3 {
				break
			}
		}
		if windowMS == 0 && len(entries) >= 3 {
			break
		}
		if windowMS > 0 && remaining <= 0 && len(entries) >= 3 {
			break
		}

		next, ok := e.nextHLSTrack(ctx, original, queue, &queuePos, &loops)
		if !ok {
			break
		}
		curTrack = next
		index = 0
		firstTrack = false
	}
	return entries, firstSeq
}

func (e *Engine) buildCacheEntries(ctx context.Context, current *currentState, _ []QueueItem, target *CachePosition) ([]hlsEntry, int64, error) {
	targetTrack, err := e.catalog.Track(ctx, target.TrackID)
	if err != nil {
		return nil, 0, ErrCacheNotReady
	}
	targetIndex, _ := segmentIndex(targetTrack.Segments, target.OffsetMS)
	firstSeq := target.seqBase + int64(targetIndex)
	edgeIndex, _ := segmentIndex(current.track.Segments, current.positionMS)
	edgeSeqExclusive := current.mediaSeq + int64(edgeIndex) + 1
	if firstSeq >= edgeSeqExclusive {
		return nil, 0, ErrCacheNotReady
	}

	var entries []hlsEntry
	firstTrack := true
	appendTrack := func(track catalog.Track, startIndex int, baseSeq int64) {
		if startIndex < 0 {
			startIndex = 0
		}
		if startIndex >= len(track.Segments) {
			return
		}
		seq := baseSeq + int64(startIndex)
		for i := startIndex; i < len(track.Segments) && seq < edgeSeqExclusive; i++ {
			entries = append(entries, hlsEntry{
				trackID:       track.ID,
				version:       track.AudioVersion,
				segment:       track.Segments[i],
				discontinuity: !firstTrack && i == startIndex,
			})
			seq++
		}
		firstTrack = false
	}

	appendTrack(targetTrack, targetIndex, target.seqBase)
	rows, err := e.db.QueryContext(ctx, `SELECT track_id, segment_count, seq_base, deleted FROM timeline_items
		WHERE seq_base > ? AND seq_base < ? ORDER BY seq_base ASC LIMIT 5000`, target.seqBase, edgeSeqExclusive)
	if err != nil {
		return nil, 0, err
	}
	defer rows.Close()
	expectedSeq := target.seqBase + int64(len(targetTrack.Segments))
	for rows.Next() {
		var trackID string
		var segmentCount, seqBase int64
		var deleted int
		if err := rows.Scan(&trackID, &segmentCount, &seqBase, &deleted); err != nil {
			return nil, 0, err
		}
		if deleted != 0 || seqBase != expectedSeq {
			return nil, 0, ErrCacheNotReady
		}
		if seqBase >= edgeSeqExclusive {
			break
		}
		track, err := e.catalog.Track(ctx, trackID)
		if err != nil || int64(len(track.Segments)) != segmentCount {
			return nil, 0, ErrCacheNotReady
		}
		appendTrack(track, 0, seqBase)
		expectedSeq = seqBase + segmentCount
	}
	if err := rows.Err(); err != nil {
		return nil, 0, err
	}
	if len(entries) == 0 {
		return nil, 0, ErrCacheNotReady
	}
	return entries, firstSeq, nil
}

func (e *Engine) buildResumeEntries(ctx context.Context, current *currentState, fromSeq int64) ([]hlsEntry, int64, error) {
	unavailable := func() ([]hlsEntry, int64, error) {
		return nil, 0, &ResumeUnavailableError{WindowFirstSeq: current.mediaSeq}
	}
	edgeIndex, _ := segmentIndex(current.track.Segments, current.positionMS)
	edgeSeqExclusive := current.mediaSeq + int64(edgeIndex) + 1
	if fromSeq < 0 || fromSeq >= edgeSeqExclusive {
		return unavailable()
	}
	var startTrackID string
	var startSegmentCount, startSeqBase int64
	var startDeleted int
	err := e.db.QueryRowContext(ctx, `SELECT track_id, segment_count, seq_base, deleted FROM timeline_items
		WHERE seq_base <= ? ORDER BY seq_base DESC LIMIT 1`, fromSeq).Scan(
		&startTrackID, &startSegmentCount, &startSeqBase, &startDeleted)
	if errors.Is(err, sql.ErrNoRows) {
		return unavailable()
	}
	if err != nil {
		return nil, 0, err
	}
	startIndex := fromSeq - startSeqBase
	if startDeleted != 0 || startIndex < 0 || startIndex >= startSegmentCount {
		return unavailable()
	}
	rows, err := e.db.QueryContext(ctx, `SELECT track_id, segment_count, seq_base, deleted FROM timeline_items
		WHERE seq_base >= ? AND seq_base < ? ORDER BY seq_base ASC LIMIT 5000`, startSeqBase, edgeSeqExclusive)
	if err != nil {
		return nil, 0, err
	}
	defer rows.Close()
	var entries []hlsEntry
	expectedSeq := startSeqBase
	firstTrack := true
	for rows.Next() {
		var trackID string
		var segmentCount, seqBase int64
		var deleted int
		if err := rows.Scan(&trackID, &segmentCount, &seqBase, &deleted); err != nil {
			return nil, 0, err
		}
		if deleted != 0 || seqBase != expectedSeq || segmentCount <= 0 {
			return unavailable()
		}
		track, err := e.catalog.Track(ctx, trackID)
		if err != nil || int64(len(track.Segments)) != segmentCount {
			return unavailable()
		}
		start := 0
		if firstTrack {
			start = int(startIndex)
		}
		if start >= len(track.Segments) {
			return unavailable()
		}
		for i := start; i < len(track.Segments); i++ {
			seq := seqBase + int64(i)
			if seq >= edgeSeqExclusive {
				break
			}
			if len(entries) >= 30000 {
				return unavailable()
			}
			entries = append(entries, hlsEntry{
				trackID:       track.ID,
				version:       track.AudioVersion,
				segment:       track.Segments[i],
				discontinuity: !firstTrack && i == start,
			})
		}
		firstTrack = false
		expectedSeq = seqBase + segmentCount
		if expectedSeq >= edgeSeqExclusive {
			break
		}
	}
	if err := rows.Err(); err != nil {
		return nil, 0, err
	}
	if len(entries) == 0 || expectedSeq < edgeSeqExclusive {
		return unavailable()
	}
	return entries, fromSeq, nil
}

func (e *Engine) nextHLSTrack(ctx context.Context, original catalog.Track, queue []QueueItem, queuePos *int, loops *int) (catalog.Track, bool) {
	if *queuePos < len(queue) {
		track, err := e.catalog.Track(ctx, queue[*queuePos].TrackID)
		*queuePos++
		if err != nil {
			return catalog.Track{}, false
		}
		return track, true
	}
	*queuePos = 0
	*loops++
	return original, true
}

func segmentIndex(segments []catalog.Segment, positionMS int64) (int, int64) {
	var start int64
	for i, segment := range segments {
		if positionMS < start+segment.DurationMS {
			return i, positionMS - start
		}
		start += segment.DurationMS
	}
	if len(segments) == 0 {
		return 0, 0
	}
	return len(segments) - 1, segments[len(segments)-1].DurationMS
}

func renderManifest(entries []hlsEntry, firstSeq int64) string {
	var maxSeconds float64
	for _, entry := range entries {
		seconds := float64(entry.segment.DurationMS) / 1000
		if seconds > maxSeconds {
			maxSeconds = seconds
		}
	}
	target := int(math.Ceil(maxSeconds))
	if target < 1 {
		target = 1
	}
	var b strings.Builder
	b.WriteString("#EXTM3U\n")
	b.WriteString("#EXT-X-VERSION:7\n")
	fmt.Fprintf(&b, "#EXT-X-TARGETDURATION:%d\n", target)
	fmt.Fprintf(&b, "#EXT-X-MEDIA-SEQUENCE:%d\n", firstSeq)
	b.WriteString("#EXT-X-DISCONTINUITY-SEQUENCE:0\n")
	b.WriteString("#EXT-X-INDEPENDENT-SEGMENTS\n")
	lastTrack := ""
	for _, entry := range entries {
		if entry.discontinuity {
			b.WriteString("#EXT-X-DISCONTINUITY\n")
			lastTrack = ""
		}
		if entry.trackID != lastTrack {
			fmt.Fprintf(&b, "#EXT-X-MAP:URI=\"/api/segment/%s/init.mp4?v=%d\"\n", entry.trackID, entry.version)
			lastTrack = entry.trackID
		}
		fmt.Fprintf(&b, "#EXTINF:%.6f,\n", float64(entry.segment.DurationMS)/1000)
		fmt.Fprintf(&b, "/api/segment/%s/%s?v=%d\n", entry.trackID, entry.segment.Name, entry.version)
	}
	return b.String()
}

func (e *Engine) Settings(ctx context.Context) (settings.Settings, error) {
	return settings.Load(ctx, e.db)
}
