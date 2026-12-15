package web

import (
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"

	"github.com/csdeTR/tinymr/internal/timeline"
)

var segmentNamePattern = regexp.MustCompile(`^(init\.mp4|seg_[0-9]{5,7}\.m4s)$`)

func (s *Server) handleStream(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		methodNotAllowed(w)
		return
	}
	if !s.hasListenAccess(r) {
		writeError(w, http.StatusUnauthorized, "listen_password", "请先输入收听密码。")
		return
	}
	tail := strings.TrimPrefix(r.URL.Path, "/api/stream/")
	mode := strings.TrimSuffix(tail, ".m3u8")
	if (mode != "live" && mode != "cache") || !strings.HasSuffix(tail, ".m3u8") {
		http.NotFound(w, r)
		return
	}
	var fromSeq *int64
	if mode == "cache" {
		if raw := strings.TrimSpace(r.URL.Query().Get("fromSeq")); raw != "" {
			value, err := strconv.ParseInt(raw, 10, 64)
			if err != nil || value < 0 {
				writeError(w, http.StatusBadRequest, "invalid_from_seq", "续播序号无效。")
				return
			}
			fromSeq = &value
		}
	}
	manifest, err := s.engine.HLSFrom(r.Context(), mode, fromSeq)
	if err != nil {
		switch {
		case errors.Is(err, timeline.ErrNoCurrent):
			writeError(w, http.StatusNotFound, "no_current", "当前没有正在播放的曲目。")
		case errors.Is(err, timeline.ErrCacheNotReady):
			writeError(w, http.StatusConflict, "cache_not_ready", "缓存流尚未就绪。")
		case errors.Is(err, timeline.ErrResumeUnavailable):
			writeError(w, http.StatusGone, "resume_unavailable", "续播历史不足，无法从该位置继续。")
		default:
			writeErrorDetail(w, http.StatusInternalServerError, "internal", "生成播放列表失败。", err.Error())
		}
		return
	}
	segments := strings.Count(manifest, "\n/api/segment/")
	if strings.HasPrefix(manifest, "/api/segment/") {
		segments++
	}
	w.Header().Set("X-TMR-Segments", strconv.Itoa(segments))
	w.Header().Set("Content-Type", "application/vnd.apple.mpegurl")
	w.Header().Set("Cache-Control", "no-cache, no-store")
	w.WriteHeader(http.StatusOK)
	if r.Method != http.MethodHead {
		_, _ = w.Write([]byte(manifest))
	}
}

func (s *Server) handleSegment(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		methodNotAllowed(w)
		return
	}
	if !s.hasListenAccess(r) {
		writeError(w, http.StatusUnauthorized, "listen_password", "请先输入收听密码。")
		return
	}
	tail := strings.TrimPrefix(r.URL.Path, "/api/segment/")
	parts := strings.SplitN(tail, "/", 2)
	if len(parts) != 2 || parts[0] == "" || !segmentNamePattern.MatchString(parts[1]) {
		http.NotFound(w, r)
		return
	}
	track, err := s.catalog.Track(r.Context(), parts[0])
	if err != nil {
		http.NotFound(w, r)
		return
	}
	if version := r.URL.Query().Get("v"); version != "" && version != strconv.FormatInt(track.AudioVersion, 10) {
		http.NotFound(w, r)
		return
	}
	libraryRoot := filepath.Join(s.cfg.DataDir, "library")
	full := filepath.Join(libraryRoot, filepath.FromSlash(track.LibraryPath), parts[1])
	cleanRoot := filepath.Clean(libraryRoot) + string(os.PathSeparator)
	if !strings.HasPrefix(filepath.Clean(full), cleanRoot) {
		http.NotFound(w, r)
		return
	}
	file, err := os.Open(full)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil {
		http.NotFound(w, r)
		return
	}
	w.Header().Set("Content-Type", "video/mp4")
	w.Header().Set("Cache-Control", "private, max-age=31536000, immutable")
	http.ServeContent(w, r, parts[1], info.ModTime(), file)
}
