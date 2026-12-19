package web

import (
	"errors"
	"io"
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
		reader, err := r.MultipartReader()
		if err != nil {
			writeError(w, http.StatusBadRequest, "invalid_multipart", "上传格式无效。")
			return
		}
		part, err := nextFilePart(reader)
		if err != nil {
			if errors.Is(err, io.EOF) {
				writeError(w, http.StatusBadRequest, "no_file", "未收到文件。")
			} else {
				writeMultipartError(w, err)
			}
			return
		}
		defer part.Close()
		if !transcode.IsAudioFile(part.FileName()) {
			writeError(w, http.StatusBadRequest, "unsupported_type", "仅支持常见音频格式。")
			return
		}
		prepared, err := s.transcode.PrepareOriginal(ctx, trackID, part, part.FileName(), maxBytes)
		if err != nil {
			if errors.Is(err, catalog.ErrNotFound) {
				s.dataError(w, err)
				return
			}
			var maxErr *http.MaxBytesError
			if errors.As(err, &maxErr) || errors.Is(err, transcode.ErrOriginalTooLarge) {
				writeError(w, http.StatusRequestEntityTooLarge, "upload_too_large", "单个文件超过大小限制。")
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
