package web

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/csdeTR/tinymr/internal/settings"
	"github.com/csdeTR/tinymr/internal/store"
	"github.com/csdeTR/tinymr/internal/transcode"
)

const (
	uploadChunkDefault = int64(4 << 20)
	uploadChunkMin     = int64(1 << 20)
	uploadChunkMax     = int64(8 << 20)
	uploadSessionTTL   = 30 * time.Minute
	uploadSessionQuota = int64(4 << 30)
	uploadSessionsStd  = 4
	uploadSessionsLow  = 1
)

type createUploadSessionRequest struct {
	FileName    string `json:"fileName"`
	SizeBytes   int64  `json:"sizeBytes"`
	ChunkSize   int64  `json:"chunkSize"`
	Fingerprint string `json:"fingerprint"`
	SHA256      string `json:"sha256"`
}

func (s *Server) handleUploadRoute(w http.ResponseWriter, r *http.Request, parts []string) {
	if len(parts) == 0 {
		if r.Method != http.MethodPost {
			methodNotAllowed(w)
			return
		}
		s.handleUpload(w, r)
		return
	}
	if parts[0] != "session" {
		writeError(w, http.StatusNotFound, "not_found", "接口不存在。")
		return
	}
	s.handleUploadSession(w, r, parts[1:])
}

func (s *Server) handleUploadSession(w http.ResponseWriter, r *http.Request, parts []string) {
	switch len(parts) {
	case 0:
		if r.Method != http.MethodPost {
			methodNotAllowed(w)
			return
		}
		s.createUploadSession(w, r)
	case 1:
		switch r.Method {
		case http.MethodGet:
			s.getUploadSession(w, r, parts[0])
		case http.MethodDelete:
			s.deleteUploadSession(w, r, parts[0])
		default:
			methodNotAllowed(w)
		}
	case 2:
		switch parts[1] {
		case "chunk":
			if r.Method != http.MethodPut {
				methodNotAllowed(w)
				return
			}
			s.putUploadChunk(w, r, parts[0])
		case "complete":
			if r.Method != http.MethodPost {
				methodNotAllowed(w)
				return
			}
			s.completeUploadSession(w, r, parts[0])
		default:
			writeError(w, http.StatusNotFound, "not_found", "接口不存在。")
		}
	default:
		writeError(w, http.StatusNotFound, "not_found", "接口不存在。")
	}
}

func (s *Server) createUploadSession(w http.ResponseWriter, r *http.Request) {
	var body createUploadSessionRequest
	if !decodeJSON(w, r, &body) {
		return
	}
	name := safeUploadName(body.FileName)
	if name == "" || !transcode.IsAudioFile(name) {
		writeError(w, http.StatusBadRequest, "unsupported_type", "仅支持常见音频格式。")
		return
	}
	if body.SizeBytes <= 0 || body.SizeBytes > s.cfg.MaxUploadMB<<20 {
		writeError(w, http.StatusRequestEntityTooLarge, "upload_too_large", "文件超过大小限制。")
		return
	}
	chunkSize := body.ChunkSize
	if chunkSize == 0 {
		chunkSize = uploadChunkDefault
	}
	if chunkSize < uploadChunkMin || chunkSize > uploadChunkMax || chunkSize%(1<<20) != 0 {
		writeError(w, http.StatusBadRequest, "invalid_upload_session", "分片大小无效。")
		return
	}
	fingerprint := strings.TrimSpace(body.Fingerprint)
	if fingerprint == "" {
		fingerprint = fmt.Sprintf("%s:%d", name, body.SizeBytes)
	}
	if len(fingerprint) > 512 {
		writeError(w, http.StatusBadRequest, "invalid_upload_session", "文件指纹过长。")
		return
	}
	sha := strings.ToLower(strings.TrimSpace(body.SHA256))
	if sha != "" {
		if len(sha) != 64 {
			writeError(w, http.StatusBadRequest, "invalid_upload_session", "SHA256 格式无效。")
			return
		}
		if _, err := hex.DecodeString(sha); err != nil {
			writeError(w, http.StatusBadRequest, "invalid_upload_session", "SHA256 格式无效。")
			return
		}
	}
	ctx := r.Context()
	if existing, err := s.store.UploadSessionByFingerprint(ctx, fingerprint); err == nil {
		if existing.ExpiresAt > time.Now().UnixMilli() && existing.SizeBytes == body.SizeBytes && existing.ChunkSize == chunkSize {
			_ = s.store.TouchUploadSession(ctx, existing.ID, time.Now().UnixMilli(), time.Now().Add(uploadSessionTTL).UnixMilli())
			s.writeUploadSession(w, existing)
			return
		}
		s.removeUploadSession(existing.ID)
	} else if !errors.Is(err, store.ErrUploadSessionNotFound) {
		writeErrorDetail(w, http.StatusInternalServerError, "internal", "读取上传会话失败。", err.Error())
		return
	}
	cfg, err := settings.Load(ctx, s.store.DB)
	if err != nil {
		writeErrorDetail(w, http.StatusInternalServerError, "internal", "读取设置失败。", err.Error())
		return
	}
	limit := uploadSessionsStd
	if cfg.EffectiveLowMemory(s.lowMemory).SerialUploads {
		limit = uploadSessionsLow
	}
	usageBytes, usageCount, err := s.store.UploadSessionUsage(ctx)
	if err != nil {
		writeErrorDetail(w, http.StatusInternalServerError, "internal", "读取上传配额失败。", err.Error())
		return
	}
	if usageCount >= limit {
		writeError(w, http.StatusTooManyRequests, "too_many_upload_sessions", "同时存在的上传会话过多，请稍后重试。")
		return
	}
	if usageBytes+body.SizeBytes > uploadSessionQuota {
		writeError(w, http.StatusTooManyRequests, "upload_quota_exceeded", "上传暂存空间配额不足。")
		return
	}
	id, err := newUploadSessionID()
	if err != nil {
		writeErrorDetail(w, http.StatusInternalServerError, "internal", "创建上传会话失败。", err.Error())
		return
	}
	dir := s.uploadSessionDir()
	if err := os.MkdirAll(dir, 0o755); err != nil {
		writeErrorDetail(w, http.StatusInternalServerError, "internal", "创建上传目录失败。", err.Error())
		return
	}
	file, err := os.OpenFile(s.uploadSessionPath(id), os.O_CREATE|os.O_EXCL|os.O_RDWR, 0o644)
	if err != nil {
		writeErrorDetail(w, http.StatusInternalServerError, "internal", "创建上传文件失败。", err.Error())
		return
	}
	if err := file.Truncate(body.SizeBytes); err != nil {
		_ = file.Close()
		_ = os.Remove(s.uploadSessionPath(id))
		writeErrorDetail(w, http.StatusInternalServerError, "internal", "初始化上传文件失败。", err.Error())
		return
	}
	_ = file.Close()
	totalChunks := int((body.SizeBytes + chunkSize - 1) / chunkSize)
	now := time.Now().UnixMilli()
	session := store.UploadSession{
		ID:             id,
		Fingerprint:    fingerprint,
		FileName:       name,
		SizeBytes:      body.SizeBytes,
		ChunkSize:      chunkSize,
		TotalChunks:    totalChunks,
		ReceivedBitmap: make([]byte, (totalChunks+7)/8),
		ExpectedSHA256: sha,
		State:          "open",
		CreatedAt:      now,
		UpdatedAt:      now,
		ExpiresAt:      time.Now().Add(uploadSessionTTL).UnixMilli(),
	}
	if err := s.store.CreateUploadSession(ctx, session); err != nil {
		_ = os.Remove(s.uploadSessionPath(id))
		writeErrorDetail(w, http.StatusInternalServerError, "internal", "保存上传会话失败。", err.Error())
		return
	}
	s.writeUploadSession(w, session)
}

func (s *Server) getUploadSession(w http.ResponseWriter, r *http.Request, id string) {
	if !validUploadSessionID(id) {
		writeError(w, http.StatusNotFound, "upload_session_not_found", "上传会话不存在。")
		return
	}
	session, err := s.store.UploadSession(r.Context(), id)
	if err != nil {
		if errors.Is(err, store.ErrUploadSessionNotFound) {
			writeError(w, http.StatusNotFound, "upload_session_not_found", "上传会话不存在。")
			return
		}
		writeErrorDetail(w, http.StatusInternalServerError, "internal", "读取上传会话失败。", err.Error())
		return
	}
	if session.ExpiresAt <= time.Now().UnixMilli() && session.State != "done" {
		s.removeUploadSession(id)
		writeError(w, http.StatusNotFound, "upload_session_expired", "上传会话已过期。")
		return
	}
	if session.State != "done" {
		now := time.Now().UnixMilli()
		_ = s.store.TouchUploadSession(r.Context(), id, now, time.Now().Add(uploadSessionTTL).UnixMilli())
		session.UpdatedAt = now
		session.ExpiresAt = time.Now().Add(uploadSessionTTL).UnixMilli()
	}
	s.writeUploadSession(w, session)
}

func (s *Server) putUploadChunk(w http.ResponseWriter, r *http.Request, id string) {
	if !validUploadSessionID(id) {
		writeError(w, http.StatusNotFound, "upload_session_not_found", "上传会话不存在。")
		return
	}
	index, err := strconv.Atoi(r.URL.Query().Get("index"))
	if err != nil || index < 0 {
		writeError(w, http.StatusBadRequest, "upload_chunk_out_of_range", "分片序号无效。")
		return
	}
	lock := s.uploadSessionLock(id)
	lock.Lock()
	defer lock.Unlock()
	ctx := r.Context()
	session, err := s.store.UploadSession(ctx, id)
	if err != nil {
		if errors.Is(err, store.ErrUploadSessionNotFound) {
			writeError(w, http.StatusNotFound, "upload_session_not_found", "上传会话不存在。")
			return
		}
		writeErrorDetail(w, http.StatusInternalServerError, "internal", "读取上传会话失败。", err.Error())
		return
	}
	if session.ExpiresAt <= time.Now().UnixMilli() {
		s.removeUploadSession(id)
		writeError(w, http.StatusNotFound, "upload_session_expired", "上传会话已过期。")
		return
	}
	if session.State != "open" {
		writeError(w, http.StatusConflict, "invalid_upload_session", "上传会话当前不可写入。")
		return
	}
	if index >= session.TotalChunks {
		writeError(w, http.StatusBadRequest, "upload_chunk_out_of_range", "分片序号超出范围。")
		return
	}
	if store.BitmapHas(session.ReceivedBitmap, index) {
		_ = s.store.TouchUploadSession(ctx, id, time.Now().UnixMilli(), time.Now().Add(uploadSessionTTL).UnixMilli())
		s.writeUploadSession(w, session)
		return
	}
	expected := expectedChunkLength(session.SizeBytes, session.ChunkSize, index)
	r.Body = http.MaxBytesReader(w, r.Body, expected+1)
	file, err := os.OpenFile(s.uploadSessionPath(id), os.O_RDWR, 0o644)
	if err != nil {
		writeErrorDetail(w, http.StatusInternalServerError, "internal", "打开上传文件失败。", err.Error())
		return
	}
	if _, err := file.Seek(int64(index)*session.ChunkSize, io.SeekStart); err != nil {
		_ = file.Close()
		writeErrorDetail(w, http.StatusInternalServerError, "internal", "定位上传文件失败。", err.Error())
		return
	}
	buf := make([]byte, multipartCopyBuffer)
	written, copyErr := io.CopyBuffer(file, io.LimitReader(r.Body, expected+1), buf)
	_ = file.Close()
	if copyErr != nil {
		writeMultipartError(w, copyErr)
		return
	}
	if written != expected {
		writeError(w, http.StatusBadRequest, "upload_chunk_size_mismatch", "分片大小不符。")
		return
	}
	now := time.Now().UnixMilli()
	updated, changed, err := s.store.UpdateUploadSessionChunk(ctx, id, index, now, time.Now().Add(uploadSessionTTL).UnixMilli())
	if err != nil {
		writeErrorDetail(w, http.StatusInternalServerError, "internal", "更新上传进度失败。", err.Error())
		return
	}
	if !changed {
		updated, _ = s.store.UploadSession(ctx, id)
	}
	s.writeUploadSession(w, updated)
}

func (s *Server) completeUploadSession(w http.ResponseWriter, r *http.Request, id string) {
	if !validUploadSessionID(id) {
		writeError(w, http.StatusNotFound, "upload_session_not_found", "上传会话不存在。")
		return
	}
	lock := s.uploadSessionLock(id)
	lock.Lock()
	defer lock.Unlock()
	ctx := r.Context()
	session, err := s.store.UploadSession(ctx, id)
	if err != nil {
		if errors.Is(err, store.ErrUploadSessionNotFound) {
			writeError(w, http.StatusNotFound, "upload_session_not_found", "上传会话不存在。")
			return
		}
		writeErrorDetail(w, http.StatusInternalServerError, "internal", "读取上传会话失败。", err.Error())
		return
	}
	if session.ExpiresAt <= time.Now().UnixMilli() {
		s.removeUploadSession(id)
		writeError(w, http.StatusNotFound, "upload_session_expired", "上传会话已过期。")
		return
	}
	if session.State != "open" {
		writeError(w, http.StatusConflict, "invalid_upload_session", "上传会话当前不可完成。")
		return
	}
	if session.ReceivedChunks != session.TotalChunks {
		writeError(w, http.StatusBadRequest, "upload_incomplete", "上传尚未完成。")
		return
	}
	path := s.uploadSessionPath(id)
	file, err := os.Open(path)
	if err != nil {
		writeErrorDetail(w, http.StatusInternalServerError, "internal", "打开上传文件失败。", err.Error())
		return
	}
	info, err := file.Stat()
	if err != nil || info.Size() != session.SizeBytes {
		_ = file.Close()
		writeError(w, http.StatusBadRequest, "upload_incomplete", "上传文件大小不符。")
		return
	}
	hasher := sha256.New()
	buf := make([]byte, multipartCopyBuffer)
	if _, err := io.CopyBuffer(hasher, file, buf); err != nil {
		_ = file.Close()
		writeErrorDetail(w, http.StatusInternalServerError, "internal", "校验上传文件失败。", err.Error())
		return
	}
	_ = file.Close()
	sum := hex.EncodeToString(hasher.Sum(nil))
	if session.ExpectedSHA256 != "" && !strings.EqualFold(sum, session.ExpectedSHA256) {
		s.removeUploadSession(id)
		writeError(w, http.StatusBadRequest, "checksum_mismatch", "文件校验失败，请重新上传。")
		return
	}
	if err := s.store.MarkUploadSessionCompleting(ctx, id, time.Now().UnixMilli()); err != nil {
		writeErrorDetail(w, http.StatusInternalServerError, "internal", "更新上传状态失败。", err.Error())
		return
	}
	incoming := filepath.Join(s.cfg.DataDir, "incoming")
	if err := os.MkdirAll(incoming, 0o755); err != nil {
		_ = s.store.ReopenUploadSession(ctx, id, time.Now().UnixMilli())
		writeErrorDetail(w, http.StatusInternalServerError, "internal", "创建收件目录失败。", err.Error())
		return
	}
	finalName := safeUploadName(session.FileName)
	target := filepath.Join(incoming, finalName)
	if _, err := os.Stat(target); err == nil {
		target = uniqueTarget(incoming, finalName)
		finalName = filepath.Base(target)
	}
	if err := os.Rename(path, target); err != nil {
		_ = s.store.ReopenUploadSession(ctx, id, time.Now().UnixMilli())
		writeErrorDetail(w, http.StatusInternalServerError, "internal", "保存上传文件失败。", err.Error())
		return
	}
	if err := s.store.FinishUploadSession(ctx, id, finalName, time.Now().UnixMilli()); err != nil {
		writeErrorDetail(w, http.StatusInternalServerError, "internal", "保存上传记录失败。", err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"uploaded": []string{finalName}, "sha256": sum})
}

func (s *Server) deleteUploadSession(w http.ResponseWriter, r *http.Request, id string) {
	if !validUploadSessionID(id) {
		writeError(w, http.StatusNotFound, "upload_session_not_found", "上传会话不存在。")
		return
	}
	lock := s.uploadSessionLock(id)
	lock.Lock()
	defer lock.Unlock()
	s.removeUploadSession(id)
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func (s *Server) writeUploadSession(w http.ResponseWriter, session store.UploadSession) {
	received := make([]int, 0, session.ReceivedChunks)
	for index := 0; index < session.TotalChunks; index++ {
		if store.BitmapHas(session.ReceivedBitmap, index) {
			received = append(received, index)
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"id":             session.ID,
		"fileName":       session.FileName,
		"sizeBytes":      session.SizeBytes,
		"chunkSize":      session.ChunkSize,
		"totalChunks":    session.TotalChunks,
		"receivedChunks": session.ReceivedChunks,
		"receivedBytes":  session.ReceivedBytes,
		"received":       received,
		"state":          session.State,
		"finalName":      session.FinalName,
		"sha256":         session.ExpectedSHA256,
		"expiresAt":      session.ExpiresAt,
	})
}

func (s *Server) uploadSessionDir() string {
	return filepath.Join(s.cfg.DataDir, "tmp", "upload-sessions")
}

func (s *Server) uploadSessionPath(id string) string {
	return filepath.Join(s.uploadSessionDir(), id+".part")
}

func (s *Server) uploadSessionLock(id string) *sync.Mutex {
	value, _ := s.uploadLocks.LoadOrStore(id, &sync.Mutex{})
	return value.(*sync.Mutex)
}

func (s *Server) removeUploadSession(id string) {
	_ = os.Remove(s.uploadSessionPath(id))
	_ = s.store.DeleteUploadSession(context.Background(), id)
}

func (s *Server) startUploadSessionSweeper(ctx context.Context) {
	s.cleanupUploadSessions(ctx)
	go func() {
		ticker := time.NewTicker(5 * time.Minute)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				s.cleanupUploadSessions(ctx)
			}
		}
	}()
}

func (s *Server) cleanupUploadSessions(ctx context.Context) {
	dir := s.uploadSessionDir()
	_ = os.MkdirAll(dir, 0o755)
	sessions, err := s.store.ListUploadSessions(ctx)
	if err != nil {
		return
	}
	now := time.Now().UnixMilli()
	keep := map[string]bool{}
	for _, session := range sessions {
		path := s.uploadSessionPath(session.ID)
		_, statErr := os.Stat(path)
		if session.ExpiresAt <= now || (session.State != "done" && os.IsNotExist(statErr)) {
			if session.State != "done" {
				_ = os.Remove(path)
			}
			_ = s.store.DeleteUploadSession(ctx, session.ID)
			continue
		}
		if session.State == "completing" {
			_ = s.store.ReopenUploadSession(ctx, session.ID, now)
			session.State = "open"
		}
		if session.State == "open" && statErr == nil {
			keep[session.ID] = true
		}
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return
	}
	for _, entry := range entries {
		if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".part") {
			continue
		}
		id := strings.TrimSuffix(entry.Name(), ".part")
		if !keep[id] {
			_ = os.Remove(filepath.Join(dir, entry.Name()))
		}
	}
}

func validUploadSessionID(id string) bool {
	if len(id) < 8 || len(id) > 64 {
		return false
	}
	for _, r := range id {
		if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '-' || r == '_' {
			continue
		}
		return false
	}
	return true
}

func newUploadSessionID() (string, error) {
	var raw [18]byte
	if _, err := rand.Read(raw[:]); err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(raw[:]), nil
}

func expectedChunkLength(size, chunkSize int64, index int) int64 {
	start := int64(index) * chunkSize
	if start >= size {
		return 0
	}
	remaining := size - start
	if remaining > chunkSize {
		return chunkSize
	}
	return remaining
}
