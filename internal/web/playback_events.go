package web

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"sync"
	"time"
)

type PlaybackState struct {
	BootID  string `json:"bootId"`
	StopSeq uint64 `json:"stopSeq"`
	Playing bool   `json:"playing"`
}

type playbackHub struct {
	mu      sync.Mutex
	bootID  string
	stopSeq uint64
	nextID  uint64
	subs    map[uint64]chan uint64
	closed  bool
}

func newPlaybackHub() *playbackHub {
	return &playbackHub{
		bootID: newBootID(),
		subs:   make(map[uint64]chan uint64),
	}
}

func newBootID() string {
	var b [8]byte
	if _, err := rand.Read(b[:]); err == nil {
		return hex.EncodeToString(b[:])
	}
	return time.Now().Format("20060102150405.000000000")
}

func (h *playbackHub) State(playing bool) PlaybackState {
	h.mu.Lock()
	defer h.mu.Unlock()
	return PlaybackState{BootID: h.bootID, StopSeq: h.stopSeq, Playing: playing}
}

func (h *playbackHub) NotifyStop() uint64 {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.closed {
		return h.stopSeq
	}
	h.stopSeq++
	for _, ch := range h.subs {
		select {
		case ch <- h.stopSeq:
		default:
		}
	}
	return h.stopSeq
}

const maxPlaybackSubscribers = 64

func (h *playbackHub) Subscribe() (uint64, <-chan uint64, func(), bool) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.closed || len(h.subs) >= maxPlaybackSubscribers {
		return h.stopSeq, nil, nil, false
	}
	h.nextID++
	id := h.nextID
	ch := make(chan uint64, 1)
	h.subs[id] = ch
	cancel := func() {
		h.mu.Lock()
		delete(h.subs, id)
		h.mu.Unlock()
	}
	return h.stopSeq, ch, cancel, true
}

func (h *playbackHub) Close() {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.closed {
		return
	}
	h.closed = true
	for id, ch := range h.subs {
		delete(h.subs, id)
		close(ch)
	}
}

func (s *Server) handleListenEvents(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		methodNotAllowed(w)
		return
	}
	if !s.hasListenAccess(r) {
		writeError(w, http.StatusUnauthorized, "listen_password", "请先输入收听密码。")
		return
	}
	flusher, ok := w.(http.Flusher)
	if !ok {
		writeError(w, http.StatusInternalServerError, "internal", "当前连接不支持事件推送。")
		return
	}
	_, ch, cancel, ok := s.playback.Subscribe()
	if !ok {
		writeError(w, http.StatusServiceUnavailable, "shutting_down", "服务正在关闭。")
		return
	}
	defer cancel()

	header := w.Header()
	header.Set("Content-Type", "text/event-stream; charset=utf-8")
	header.Set("Cache-Control", "no-store")
	header.Set("Connection", "keep-alive")
	header.Set("X-Accel-Buffering", "no")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write([]byte(": connected\n\n"))
	flusher.Flush()

	ticker := time.NewTicker(15 * time.Second)
	defer ticker.Stop()
	var serviceDone <-chan struct{}
	if ctx := s.serviceContext(); ctx != nil {
		serviceDone = ctx.Done()
	}
	for {
		select {
		case <-r.Context().Done():
			return
		case <-serviceDone:
			return
		case seq, open := <-ch:
			if !open {
				return
			}
			payload, _ := json.Marshal(map[string]any{
				"bootId":     s.playback.State(false).BootID,
				"stopSeq":    seq,
				"serverTime": time.Now().UnixMilli(),
			})
			if _, err := w.Write([]byte("event: stop\ndata: " + string(payload) + "\n\n")); err != nil {
				return
			}
			flusher.Flush()
		case <-ticker.C:
			if _, err := w.Write([]byte(": keepalive\n\n")); err != nil {
				return
			}
			flusher.Flush()
		}
	}
}

func (s *Server) serviceContext() context.Context {
	s.lifecycleMu.Lock()
	defer s.lifecycleMu.Unlock()
	return s.rootCtx
}
