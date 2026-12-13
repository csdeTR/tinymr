package web

import (
	"errors"
	"net/http"

	"github.com/csdeTR/tinymr/internal/catalog"
	"github.com/csdeTR/tinymr/internal/transcode"
)

func (s *Server) handleTrackOriginal(w http.ResponseWriter, r *http.Request, trackID string, parts []string) {
	ctx := r.Context()
	if len(parts) == 0 {
		switch r.Method {
		case http.MethodGet:
			info, err := s.transcode.OriginalInfo(ctx, trackID)
			if err != nil {
				s.dataError(w, err)
				return
			}
			writeJSON(w, http.StatusOK, map[string]any{"original": info})
		case http.MethodDelete:
			warning, err := s.transcode.RemoveOriginal(ctx, trackID)
			if err != nil {
				s.dataError(w, err)
				return
			}
			response := map[string]any{"ok": true}
			if warning != "" {
				response["warning"] = warning
			}
			writeJSON(w, http.StatusOK, response)
		default:
			methodNotAllowed(w)
		}
		return
	}
	if len(parts) != 1 {
		writeError(w, http.StatusNotFound, "not_found", "接口不存在。")
		return
	}
	switch parts[0] {
	case "metadata":
		if r.Method != http.MethodGet {
			methodNotAllowed(w)
			return
		}
		meta, err := s.transcode.OriginalMetadata(ctx, trackID)
		if err != nil {
			s.dataError(w, err)
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"metadata": meta})
	case "prepare":
		if r.Method != http.MethodPost {
			methodNotAllowed(w)
			return
		}
		maxBytes := s.cfg.MaxUploadMB << 20
		r.Body = http.MaxBytesReader(w, r.Body, maxBytes)
		if err := r.ParseMultipartForm(32 << 20); err != nil {
			writeError(w, http.StatusRequestEntityTooLarge, "upload_too_large", "上传内容超过大小限制。")
			return
		}
		if r.MultipartForm == nil || len(r.MultipartForm.File["file"]) == 0 {
			writeError(w, http.StatusBadRequest, "no_file", "未收到文件。")
			return
		}
		header := r.MultipartForm.File["file"][0]
		if !transcode.IsAudioFile(header.Filename) {
			writeError(w, http.StatusBadRequest, "unsupported_type", "仅支持常见音频格式。")
			return
		}
		if header.Size > maxBytes {
			writeError(w, http.StatusRequestEntityTooLarge, "upload_too_large", "单个文件超过大小限制。")
			return
		}
		file, err := header.Open()
		if err != nil {
			writeError(w, http.StatusBadRequest, "upload_failed", "读取上传文件失败。")
			return
		}
		defer file.Close()
		prepared, err := s.transcode.PrepareOriginal(ctx, trackID, file, header.Filename)
		if err != nil {
			if errors.Is(err, catalog.ErrNotFound) {
				s.dataError(w, err)
				return
			}
			writeError(w, http.StatusBadRequest, "original_invalid", "原始文件处理失败："+err.Error())
			return
		}
		writeJSON(w, http.StatusOK, prepared)
	case "commit":
		if r.Method != http.MethodPost {
			methodNotAllowed(w)
			return
		}
		var body struct {
			Token string `json:"token"`
		}
		if !decodeJSON(w, r, &body) {
			return
		}
		track, err := s.transcode.CommitOriginal(ctx, trackID, body.Token)
		if err != nil {
			s.dataError(w, err)
			return
		}
		track.Segments = nil
		writeJSON(w, http.StatusOK, map[string]any{"track": track})
	default:
		writeError(w, http.StatusNotFound, "not_found", "接口不存在。")
	}
}
