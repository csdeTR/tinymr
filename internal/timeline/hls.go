package timeline

import (
	"context"
	"fmt"
	"math"
	"strings"

	"github.com/csdeTR/tinymr/internal/catalog"
	"github.com/csdeTR/tinymr/internal/settings"
)

type hlsEntry struct {
	trackID       string
	segment       catalog.Segment
	discontinuity bool
}

func (e *Engine) HLS(ctx context.Context, mode string) (string, error) {
	current, queue, cfg, err := e.currentForHLS(ctx)
	if err != nil {
		return "", err
	}
	cache := cacheStatus(cfg, current)
	if mode == "cache" && !cache.Ready {
		return "", ErrCacheNotReady
	}
	windowMS := int64(0)
	if mode == "cache" {
		windowMS = int64(cfg.CacheSeconds) * 1000
	}
	entries, firstSeq := e.buildEntries(ctx, current, queue, windowMS)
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
			fmt.Fprintf(&b, "#EXT-X-MAP:URI=\"/api/segment/%s/init.mp4\"\n", entry.trackID)
			lastTrack = entry.trackID
		}
		fmt.Fprintf(&b, "#EXTINF:%.6f,\n", float64(entry.segment.DurationMS)/1000)
		fmt.Fprintf(&b, "/api/segment/%s/%s\n", entry.trackID, entry.segment.Name)
	}
	return b.String()
}

func (e *Engine) Settings(ctx context.Context) (settings.Settings, error) {
	return settings.Load(ctx, e.db)
}
