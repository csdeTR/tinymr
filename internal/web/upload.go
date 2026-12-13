package web

import (
	"fmt"
	"io"
	"mime/multipart"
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
	if err := r.ParseMultipartForm(32 << 20); err != nil {
		writeError(w, http.StatusRequestEntityTooLarge, "upload_too_large", "上传内容超过大小限制。")
		return
	}
	if r.MultipartForm == nil {
		writeError(w, http.StatusBadRequest, "no_files", "未收到文件。")
		return
	}
	files := append([]*multipart.FileHeader{}, r.MultipartForm.File["file"]...)
	files = append(files, r.MultipartForm.File["files"]...)
	if len(files) == 0 {
		writeError(w, http.StatusBadRequest, "no_files", "未收到文件。")
		return
	}
	if len(files) > 100 {
		writeError(w, http.StatusBadRequest, "too_many_files", "单次最多上传 100 个文件。")
		return
	}
	incoming := filepath.Join(s.cfg.DataDir, "incoming")
	uploaded := make([]string, 0, len(files))
	for _, header := range files {
		if !transcode.IsAudioFile(header.Filename) {
			writeError(w, http.StatusBadRequest, "unsupported_type", "仅支持常见音频格式。")
			return
		}
		if header.Size > maxBytes {
			writeError(w, http.StatusRequestEntityTooLarge, "upload_too_large", "单个文件超过大小限制。")
			return
		}
		name := safeUploadName(header.Filename)
		target := filepath.Join(incoming, name)
		if _, err := os.Stat(target); err == nil {
			target = uniqueTarget(incoming, name)
			name = filepath.Base(target)
		}
		if err := saveUpload(header, target); err != nil {
			writeErrorDetail(w, http.StatusInternalServerError, "upload_failed", "保存上传文件失败。", err.Error())
			return
		}
		uploaded = append(uploaded, name)
	}
	writeJSON(w, http.StatusOK, map[string]any{"uploaded": uploaded})
}

func saveUpload(header *multipart.FileHeader, target string) error {
	src, err := header.Open()
	if err != nil {
		return err
	}
	defer src.Close()
	tmp, err := os.CreateTemp(filepath.Dir(target), ".upload-*")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	defer os.Remove(tmpName)
	if _, err := io.Copy(tmp, src); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Chmod(tmpName, 0o644); err != nil {
		return err
	}
	return os.Rename(tmpName, target)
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
