package web

import (
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"

	"github.com/csdeTR/tinymr/internal/catalog"
	"github.com/csdeTR/tinymr/internal/transcode"
)

func (s *Server) handleUpload(w http.ResponseWriter, r *http.Request) {
	maxBytes := s.cfg.MaxUploadMB << 20
	r.Body = http.MaxBytesReader(w, r.Body, maxBytes)
	reader, err := r.MultipartReader()
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid_multipart", "上传格式无效。")
		return
	}
	incoming := filepath.Join(s.cfg.DataDir, "incoming")
	uploaded := make([]string, 0, 4)
	count := 0
	for {
		part, err := reader.NextPart()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			writeMultipartError(w, err)
			return
		}
		name := part.FileName()
		field := part.FormName()
		if name == "" || (field != "file" && field != "files") {
			_, _ = io.Copy(io.Discard, part)
			_ = part.Close()
			continue
		}
		count++
		if count > 100 {
			_ = part.Close()
			writeError(w, http.StatusBadRequest, "too_many_files", "单次最多上传 100 个文件。")
			return
		}
		if !transcode.IsAudioFile(name) {
			_ = part.Close()
			writeError(w, http.StatusBadRequest, "unsupported_type", "仅支持常见音频格式。")
			return
		}
		tmpPath, _, err := streamFilePart(part, incoming, maxBytes)
		_ = part.Close()
		if err != nil {
			var maxErr *http.MaxBytesError
			if errors.As(err, &maxErr) || errors.Is(err, errPartTooLarge) {
				writeError(w, http.StatusRequestEntityTooLarge, "upload_too_large", "单个文件超过大小限制。")
			} else {
				writeErrorDetail(w, http.StatusInternalServerError, "upload_failed", "保存上传文件失败。", err.Error())
			}
			return
		}
		fileName := safeUploadName(name)
		target := filepath.Join(incoming, fileName)
		if _, err := os.Stat(target); err == nil {
			target = uniqueTarget(incoming, fileName)
			fileName = filepath.Base(target)
		}
		if err := os.Rename(tmpPath, target); err != nil {
			_ = os.Remove(tmpPath)
			writeErrorDetail(w, http.StatusInternalServerError, "upload_failed", "保存上传文件失败。", err.Error())
			return
		}
		uploaded = append(uploaded, fileName)
	}
	if len(uploaded) == 0 {
		writeError(w, http.StatusBadRequest, "no_files", "未收到文件。")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"uploaded": uploaded})
}

func writeMultipartError(w http.ResponseWriter, err error) {
	var maxErr *http.MaxBytesError
	if errors.As(err, &maxErr) {
		writeError(w, http.StatusRequestEntityTooLarge, "upload_too_large", "上传内容超过大小限制。")
		return
	}
	writeErrorDetail(w, http.StatusBadRequest, "invalid_multipart", "上传格式无效。", err.Error())
}

func safeUploadName(input string) string {
	ext := strings.ToLower(filepath.Ext(filepath.Base(input)))
	name := strings.TrimSpace(filepath.Base(input))
	name = strings.Map(func(r rune) rune {
		if r < 0x20 || r == 0x7f || r == '/' || r == '\\' {
			return '_'
		}
		return r
	}, name)
	if name == "" || name == "." || name == ".." {
		name = "audio" + ext
	}
	if len(name) > 180 {
		base := strings.TrimSuffix(name, filepath.Ext(name))
		if len(base) > 150 {
			base = base[:150]
		}
		name = base + filepath.Ext(name)
	}
	return name
}

func uniqueTarget(dir, name string) string {
	ext := filepath.Ext(name)
	base := strings.TrimSuffix(name, ext)
	for i := 0; i < 10; i++ {
		candidate := filepath.Join(dir, fmt.Sprintf("%s-%s%s", base, catalog.NewID()[:8], ext))
		if _, err := os.Stat(candidate); os.IsNotExist(err) {
			return candidate
		}
	}
	return filepath.Join(dir, fmt.Sprintf("%s-%d%s", base, os.Getpid(), ext))
}
