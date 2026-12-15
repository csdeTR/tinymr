package web

import (
	"errors"
	"net/http"

	"github.com/csdeTR/tinymr/internal/timeline"
)

func (s *Server) handleQueue(w http.ResponseWriter, r *http.Request, parts []string) {
	ctx := r.Context()
	if len(parts) == 0 {
		switch r.Method {
		case http.MethodGet:
			status, err := s.engine.Status(ctx)
			if err != nil {
				writeErrorDetail(w, http.StatusInternalServerError, "internal", "读取队列失败。", err.Error())
				return
			}
			writeJSON(w, http.StatusOK, status)
		case http.MethodPatch:
			var body struct {
				Items []timeline.QueueItem `json:"items"`
			}
			if !decodeJSON(w, r, &body) {
				return
			}
			if err := s.engine.ReplaceQueue(ctx, body.Items); err != nil {
				writeError(w, http.StatusBadRequest, "invalid_queue", "队列内容无效。")
				return
			}
			writeJSON(w, http.StatusOK, map[string]any{"ok": true})
		default:
			methodNotAllowed(w)
		}
		return
	}
	if len(parts) != 1 {
		writeError(w, http.StatusNotFound, "not_found", "接口不存在。")
		return
	}
	if r.Method != http.MethodPost {
		methodNotAllowed(w)
		return
	}
	switch parts[0] {
	case "append":
		var body struct {
			TrackIDs   []string `json:"trackIds"`
			PlaylistID int64    `json:"playlistId"`
		}
		if !decodeJSON(w, r, &body) {
			return
		}
		var added int
		var err error
		if body.PlaylistID > 0 {
			added, err = s.engine.AppendPlaylist(ctx, body.PlaylistID)
		} else if len(body.TrackIDs) > 0 {
			added, err = s.engine.AppendTracks(ctx, body.TrackIDs)
		} else {
			writeError(w, http.StatusBadRequest, "empty_append", "请选择要追加的音频。")
			return
		}
		if err != nil {
			writeError(w, http.StatusBadRequest, "append_failed", "追加失败，请检查音频是否存在。")
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"added": added})
	case "shuffle":
		if err := s.engine.ShuffleQueue(ctx); err != nil {
			writeErrorDetail(w, http.StatusInternalServerError, "internal", "打乱队列失败。", err.Error())
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"ok": true})
	case "clear":
		if err := s.engine.ClearQueue(ctx); err != nil {
			writeErrorDetail(w, http.StatusInternalServerError, "internal", "清空队列失败。", err.Error())
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"ok": true})
	case "play":
		if err := s.engine.Play(ctx); err != nil {
			queueError(w, err)
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"ok": true})
	case "stop":
		stopped, err := s.engine.StopWithReport(ctx)
		if err != nil {
			queueError(w, err)
			return
		}
		if stopped {
			s.playback.NotifyStop()
		}
		writeJSON(w, http.StatusOK, map[string]any{"ok": true})
	case "reset-shuffle":
		if err := s.engine.ResetShuffleCount(ctx); err != nil {
			writeErrorDetail(w, http.StatusInternalServerError, "internal", "重置打乱进度失败。", err.Error())
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"ok": true})
	default:
		writeError(w, http.StatusNotFound, "not_found", "接口不存在。")
	}
}

func queueError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, timeline.ErrQueueEmpty):
		writeError(w, http.StatusConflict, "queue_empty", "待播队列为空。")
	case errors.Is(err, timeline.ErrNoCurrent):
		writeError(w, http.StatusConflict, "no_current", "当前没有播放中的曲目。")
	default:
		writeErrorDetail(w, http.StatusInternalServerError, "internal", "播放操作失败。", err.Error())
	}
}
