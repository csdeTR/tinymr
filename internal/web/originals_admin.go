package web

import (
	"errors"
	"net/http"
	"strings"

	"github.com/csdeTR/tinymr/internal/transcode"
	"github.com/csdeTR/tinymr/internal/transfer"
)

func moveSkipCode(err error) string {
	if errors.Is(err, transfer.ErrJobActive) {
		return transfer.SkipTrackBusy
	}
	message := strings.ToLower(err.Error())
	switch {
	case strings.Contains(message, "same"):
		return transfer.SkipAlreadyOnTarget
	case strings.Contains(message, "not available"):
		return transfer.SkipNoOriginal
	default:
		return transfer.SkipQueueError
	}
}

func (s *Server) handleOriginals(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		methodNotAllowed(w)
		return
	}
	action := strings.Trim(strings.TrimPrefix(r.URL.Path, "/api/admin/originals"), "/")
	switch action {
	case "move":
		var body struct {
			TrackIDs      []string `json:"trackIds"`
			TargetStorage string   `json:"targetStorage"`
		}
		if !decodeJSON(w, r, &body) {
			return
		}
		target := strings.TrimSpace(body.TargetStorage)
		if target == "" {
			writeError(w, http.StatusBadRequest, "invalid_target", "请选择目标存储。")
			return
		}
		var queued, skipped int
		reasons := make(map[string]int)
		messages := make([]string, 0)
		for _, id := range body.TrackIDs {
			id = strings.TrimSpace(id)
			if id == "" {
				continue
			}
			ok, err := s.transfers.EnqueueMove(r.Context(), transfer.MoveRequest{TrackID: id, TargetStorage: target})
			if err != nil {
				skipped++
				reasons[moveSkipCode(err)]++
				messages = append(messages, err.Error())
				continue
			}
			if ok {
				queued++
			} else {
				skipped++
				reasons[transfer.SkipAlreadyQueued]++
			}
		}
		writeJSON(w, http.StatusOK, map[string]any{"queued": queued, "skipped": skipped, "skipReasons": reasons, "messages": messages})
	case "remove":
		var body struct {
			TrackIDs []string `json:"trackIds"`
		}
		if !decodeJSON(w, r, &body) {
			return
		}
		removed := 0
		skipped := 0
		reasons := make(map[string]int)
		warnings := make([]string, 0)
		messages := make([]string, 0)
		for _, id := range body.TrackIDs {
			id = strings.TrimSpace(id)
			if id == "" {
				continue
			}
			warning, err := s.transcode.RemoveOriginal(r.Context(), id)
			if err != nil {
				if errors.Is(err, transcode.ErrJobActive) {
					skipped++
					reasons[transfer.SkipTrackBusy]++
				} else {
					messages = append(messages, err.Error())
				}
				continue
			}
			removed++
			if warning != "" {
				warnings = append(warnings, warning)
			}
		}
		writeJSON(w, http.StatusOK, map[string]any{"removed": removed, "skipped": skipped, "skipReasons": reasons, "warnings": warnings, "messages": messages})
	default:
		writeError(w, http.StatusNotFound, "not_found", "接口不存在。")
	}
}
