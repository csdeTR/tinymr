package web

import (
	"bufio"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/csdeTR/tinymr/internal/catalog"
)

func TestPlaybackHubSubscriberCap(t *testing.T) {
	hub := newPlaybackHub()
	var cancels []func()
	for i := 0; i < maxPlaybackSubscribers; i++ {
		_, _, cancel, ok := hub.Subscribe()
		if !ok {
			t.Fatalf("subscribe %d rejected", i)
		}
		cancels = append(cancels, cancel)
	}
	if _, _, _, ok := hub.Subscribe(); ok {
		t.Fatal("subscriber cap not enforced")
	}
	cancels[0]()
	if _, _, cancel, ok := hub.Subscribe(); !ok {
		t.Fatal("subscribe after release rejected")
	} else {
		cancel()
	}
}

func TestPlaybackHubBroadcastAndClose(t *testing.T) {
	hub := newPlaybackHub()
	seq, ch, cancel, ok := hub.Subscribe()
	if !ok || seq != 0 {
		t.Fatalf("subscribe = seq:%d ok:%v", seq, ok)
	}
	if next := hub.NotifyStop(); next != 1 {
		t.Fatalf("notify stop seq = %d", next)
	}
	select {
	case got := <-ch:
		if got != 1 {
			t.Fatalf("broadcast seq = %d", got)
		}
	case <-time.After(time.Second):
		t.Fatal("stop event not delivered")
	}
	cancel()
	hub.NotifyStop()
	hub.Close()
	if _, _, _, ok := hub.Subscribe(); ok {
		t.Fatal("subscribe succeeded after close")
	}
	state := hub.State(true)
	if state.StopSeq != 2 || !state.Playing || state.BootID == "" {
		t.Fatalf("state after close = %+v", state)
	}
}

func TestListenEventsStreamDeliversStop(t *testing.T) {
	srv := newTestServer(t)
	ts := httptest.NewServer(srv.Handler())
	defer ts.Close()
	resp, err := http.Get(ts.URL + "/api/listen/events")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK || !strings.HasPrefix(resp.Header.Get("Content-Type"), "text/event-stream") {
		t.Fatalf("sse response = %d %q", resp.StatusCode, resp.Header.Get("Content-Type"))
	}
	scanner := bufio.NewScanner(resp.Body)
	if !scanner.Scan() || scanner.Text() != ": connected" {
		t.Fatalf("initial sse line = %q err=%v", scanner.Text(), scanner.Err())
	}
	srv.playback.NotifyStop()
	var event, data string
	for scanner.Scan() {
		line := scanner.Text()
		if strings.HasPrefix(line, "event: ") {
			event = strings.TrimPrefix(line, "event: ")
		}
		if strings.HasPrefix(line, "data: ") {
			data = strings.TrimPrefix(line, "data: ")
			break
		}
	}
	if event != "stop" {
		t.Fatalf("sse event = %q err=%v", event, scanner.Err())
	}
	var payload struct {
		BootID  string `json:"bootId"`
		StopSeq uint64 `json:"stopSeq"`
	}
	if err := json.Unmarshal([]byte(data), &payload); err != nil {
		t.Fatal(err)
	}
	if payload.StopSeq != 1 || payload.BootID != srv.playback.State(false).BootID {
		t.Fatalf("sse payload = %+v", payload)
	}
	_ = resp.Body.Close()
	deadline := time.Now().Add(time.Second)
	for {
		srv.playback.mu.Lock()
		subs := len(srv.playback.subs)
		srv.playback.mu.Unlock()
		if subs == 0 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("sse subscriber not released: %d", subs)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func TestStopAdvancesSequenceOnlyWhenCurrentExists(t *testing.T) {
	ctx := context.Background()
	srv := newTestServer(t)
	admin := setupAdmin(t, srv)
	dirID, err := srv.catalog.DefaultDirID(ctx)
	if err != nil {
		t.Fatal(err)
	}
	track := catalog.Track{
		ID: "track-1", DirID: dirID, Title: "One", DurationMS: 60000, Bitrate: 128,
		SampleRate: 48000, Channels: 2, SegmentCount: 1,
		Segments:    []catalog.Segment{{Name: "seg_00000.m4s", DurationMS: 60000}},
		LibraryPath: "default/track-1",
	}
	if err := srv.catalog.CreateTrack(ctx, track); err != nil {
		t.Fatal(err)
	}
	if _, err := srv.engine.AppendTracks(ctx, []string{track.ID}); err != nil {
		t.Fatal(err)
	}
	if err := srv.engine.Play(ctx); err != nil {
		t.Fatal(err)
	}
	if rec := postJSON(t, srv, "/api/admin/queue/stop", map[string]any{}, admin); rec.Code != http.StatusOK {
		t.Fatalf("stop status = %d body=%s", rec.Code, rec.Body.String())
	}
	if state := srv.playback.State(false); state.StopSeq != 1 {
		t.Fatalf("stop seq after first stop = %d", state.StopSeq)
	}
	if rec := postJSON(t, srv, "/api/admin/queue/stop", map[string]any{}, admin); rec.Code != http.StatusOK {
		t.Fatalf("second stop status = %d body=%s", rec.Code, rec.Body.String())
	}
	if state := srv.playback.State(false); state.StopSeq != 1 {
		t.Fatalf("stop seq advanced without current track: %d", state.StopSeq)
	}
	rec := postJSON(t, srv, "/api/admin/queue/reset-shuffle", map[string]any{}, admin)
	if rec.Code != http.StatusOK {
		t.Fatalf("reset shuffle status = %d body=%s", rec.Code, rec.Body.String())
	}
	rec = getJSON(t, srv, "/api/now", nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("now code = %d body=%s", rec.Code, rec.Body.String())
	}
	var status struct {
		Playback PlaybackState `json:"playback"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &status); err != nil {
		t.Fatal(err)
	}
	if status.Playback.StopSeq != 1 || status.Playback.BootID == "" || status.Playback.Playing {
		t.Fatalf("playback status = %+v", status.Playback)
	}
}
