package web

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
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
	cfg, err := settings.Load(ctx, s.store.DB)
	if err != nil {
		writeErrorDetail(w, http.StatusInternalServerError, "internal", "读取设置失败。", err.Error())
		return
	}
	limit := uploadSessionsStd
	if cfg.EffectiveLowMemory(s.lowMemory).SerialUploads {
		limit = uploadSessionsLow
	}
	id, err := newUploadSessionID()
	if err != nil {
		writeErrorDetail(w, http.StatusInternalServerError, "internal", "创建上传会话失败。", err.Error())
		return
	}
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
	var existing *store.UploadSession
	staleID := ""
	limitErr := errors.New("upload session limit")
	quotaErr := errors.New("upload quota")
	err = s.store.WithTx(ctx, func(tx *sql.Tx) error {
		var found store.UploadSession
		err := tx.QueryRowContext(ctx, `SELECT id, fingerprint, file_name, size_bytes, chunk_size, total_chunks,
			received_bitmap, received_chunks, received_bytes, expected_sha256, state, final_name, created_at, updated_at, expires_at
			FROM upload_sessions WHERE fingerprint = ? AND state IN ('open', 'completing')
			ORDER BY updated_at DESC LIMIT 1`, fingerprint).Scan(
			&found.ID, &found.Fingerprint, &found.FileName, &found.SizeBytes, &found.ChunkSize,
			&found.TotalChunks, &found.ReceivedBitmap, &found.ReceivedChunks, &found.ReceivedBytes,
			&found.ExpectedSHA256, &found.State, &found.FinalName, &found.CreatedAt, &found.UpdatedAt, &found.ExpiresAt)
		if err == nil {
			if found.ExpiresAt > now && found.SizeBytes == body.SizeBytes && found.ChunkSize == chunkSize {
				existing = &found
				_, err = tx.ExecContext(ctx, `UPDATE upload_sessions SET updated_at = ?, expires_at = ? WHERE id = ?`,
					now, time.Now().Add(uploadSessionTTL).UnixMilli(), found.ID)
				return err
			}
			staleID = found.ID
			if _, err := tx.ExecContext(ctx, `DELETE FROM upload_sessions WHERE id = ?`, found.ID); err != nil {
				return err
			}
		} else if !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		var usageBytes int64
		var usageCount int
		if err := tx.QueryRowContext(ctx, `SELECT COALESCE(SUM(size_bytes), 0), COUNT(*) FROM upload_sessions
			WHERE state IN ('open', 'completing')`).Scan(&usageBytes, &usageCount); err != nil {
			return err
		}
		if usageCount >= limit {
			return limitErr
		}
		if usageBytes+body.SizeBytes > uploadSessionQuota {
			return quotaErr
		}
		_, err = tx.ExecContext(ctx, `INSERT INTO upload_sessions
			(id, fingerprint, file_name, size_bytes, chunk_size, total_chunks, received_bitmap,
			 received_chunks, received_bytes, expected_sha256, state, final_name, created_at, updated_at, expires_at)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
			session.ID, session.Fingerprint, session.FileName, session.SizeBytes, session.ChunkSize,
			session.TotalChunks, session.ReceivedBitmap, session.ReceivedChunks, session.ReceivedBytes,
			session.ExpectedSHA256, session.State, session.FinalName, session.CreatedAt, session.UpdatedAt, session.ExpiresAt)
		return err
	})
	if errors.Is(err, limitErr) {
		writeError(w, http.StatusTooManyRequests, "too_many_upload_sessions", "同时存在的上传会话过多，请稍后重试。")
		return
	}
	if errors.Is(err, quotaErr) {
		writeError(w, http.StatusTooManyRequests, "upload_quota_exceeded", "上传暂存空间配额不足。")
		return
	}
	if err != nil {
		writeErrorDetail(w, http.StatusInternalServerError, "internal", "保存上传会话失败。", err.Error())
		return
	}
	if staleID != "" {
		_ = os.Remove(s.uploadSessionPath(staleID))
	}
	if existing != nil {
		s.writeUploadSession(w, *existing)
		return
	}
	dir := s.uploadSessionDir()
	if err := os.MkdirAll(dir, 0o755); err != nil {
		_ = s.store.DeleteUploadSession(ctx, id)
		writeErrorDetail(w, http.StatusInternalServerError, "internal", "创建上传目录失败。", err.Error())
		return
	}
	file, err := os.OpenFile(s.uploadSessionPath(id), os.O_CREATE|os.O_EXCL|os.O_RDWR, 0o644)
	if err != nil {
		_ = s.store.DeleteUploadSession(ctx, id)
		writeErrorDetail(w, http.StatusInternalServerError, "internal", "创建上传文件失败。", err.Error())
		return
	}
	if err := file.Truncate(body.SizeBytes); err != nil {
		_ = file.Close()
		_ = os.Remove(s.uploadSessionPath(id))
		_ = s.store.DeleteUploadSession(ctx, id)
		writeErrorDetail(w, http.StatusInternalServerError, "internal", "初始化上传文件失败。", err.Error())
		return
	}
	_ = file.Close()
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
	unlock := s.lockUploadSession(id)
	defer unlock()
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
	written, copyErr := io.CopyBuffer(file, io.LimitReader(r.Body, expected), buf)
	_ = file.Close()
	if copyErr != nil {
		writeMultipartError(w, copyErr)
		return
	}
	var extra [1]byte
	if n, _ := r.Body.Read(extra[:]); n > 0 {
		writeError(w, http.StatusRequestEntityTooLarge, "upload_chunk_size_mismatch", "分片超出允许大小。")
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
	unlock := s.lockUploadSession(id)
	defer unlock()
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
	if session.State == "done" {
		writeJSON(w, http.StatusOK, map[string]any{"uploaded": []string{session.FinalName}, "sha256": session.ExpectedSHA256})
		return
	}
	if session.State == "completing" {
		target := filepath.Join(s.cfg.DataDir, "incoming", session.FinalName)
		if info, err := os.Stat(target); err == nil && info.Size() == session.SizeBytes {
			if err := s.store.FinishUploadSession(ctx, id, session.FinalName, time.Now().UnixMilli()); err != nil {
				writeErrorDetail(w, http.StatusInternalServerError, "internal", "保存上传记录失败。", err.Error())
				return
			}
			writeJSON(w, http.StatusOK, map[string]any{"uploaded": []string{session.FinalName}, "sha256": session.ExpectedSHA256})
			return
		}
		if _, err := os.Stat(s.uploadSessionPath(id)); err != nil {
			writeError(w, http.StatusConflict, "invalid_upload_session", "上传会话当前不可完成。")
			return
		}
		if err := s.store.ReopenUploadSession(ctx, id, time.Now().UnixMilli()); err != nil {
			writeErrorDetail(w, http.StatusInternalServerError, "internal", "更新上传状态失败。", err.Error())
			return
		}
		session.State = "open"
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
	incoming := filepath.Join(s.cfg.DataDir, "incoming")
	if err := os.MkdirAll(incoming, 0o755); err != nil {
		writeErrorDetail(w, http.StatusInternalServerError, "internal", "创建收件目录失败。", err.Error())
		return
	}
	finalName := safeUploadName(session.FileName)
	target := filepath.Join(incoming, finalName)
	if _, err := os.Stat(target); err == nil {
		target = uniqueTarget(incoming, finalName)
		finalName = filepath.Base(target)
	}
	if err := s.store.MarkUploadSessionCompleting(ctx, id, finalName, time.Now().UnixMilli()); err != nil {
		writeErrorDetail(w, http.StatusInternalServerError, "internal", "更新上传状态失败。", err.Error())
		return
	}
	if err := os.Rename(path, target); err != nil {
		_ = s.store.ReopenUploadSession(ctx, id, time.Now().UnixMilli())
		writeErrorDetail(w, http.StatusInternalServerError, "internal", "保存上传文件失败。", err.Error())
		return
	}
	if err := s.store.FinishUploadSession(ctx, id, finalName, time.Now().UnixMilli()); err != nil {
		_ = os.Rename(target, path)
		_ = s.store.ReopenUploadSession(ctx, id, time.Now().UnixMilli())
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
	unlock := s.lockUploadSession(id)
	defer unlock()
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

type uploadSessionMutex struct {
	mu   sync.Mutex
	refs int
}

func (s *Server) lockUploadSession(id string) func() {
	value, _ := s.uploadLocks.LoadOrStore(id, &uploadSessionMutex{})
	mutex := value.(*uploadSessionMutex)
	s.uploadLocksMu.Lock()
	mutex.refs++
	s.uploadLocksMu.Unlock()
	mutex.mu.Lock()
	return func() {
		mutex.mu.Unlock()
		s.uploadLocksMu.Lock()
		mutex.refs--
		if mutex.refs == 0 {
			s.uploadLocks.Delete(id)
		}
		s.uploadLocksMu.Unlock()
	}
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
	s.uploadSweepMu.Lock()
	defer s.uploadSweepMu.Unlock()
	dir := s.uploadSessionDir()
	_ = os.MkdirAll(dir, 0o755)
	sessions, err := s.store.ListUploadSessions(ctx)
	if err != nil {
		return
	}
	now := time.Now().UnixMilli()
	keep := map[string]bool{}
	incoming := filepath.Join(s.cfg.DataDir, "incoming")
	for _, listed := range sessions {
		unlock := s.lockUploadSession(listed.ID)
		session, err := s.store.UploadSession(ctx, listed.ID)
		if err != nil {
			unlock()
			if errors.Is(err, store.ErrUploadSessionNotFound) {
				continue
			}
			return
		}
		path := s.uploadSessionPath(session.ID)
		_, statErr := os.Stat(path)
		switch session.State {
		case "completing":
			target := filepath.Join(incoming, session.FinalName)
			info, targetErr := os.Stat(target)
			if targetErr == nil && info.Size() == session.SizeBytes {
				_ = s.store.FinishUploadSession(ctx, session.ID, session.FinalName, now)
			} else if statErr == nil {
				_ = s.store.ReopenUploadSession(ctx, session.ID, now)
				keep[session.ID] = true
			} else {
				_ = s.store.DeleteUploadSession(ctx, session.ID)
			}
		case "done":
			if session.ExpiresAt <= now {
				_ = s.store.DeleteUploadSession(ctx, session.ID)
			}
		default:
			if session.ExpiresAt <= now || os.IsNotExist(statErr) {
				_ = os.Remove(path)
				_ = s.store.DeleteUploadSession(ctx, session.ID)
			} else if statErr == nil {
				keep[session.ID] = true
			}
		}
		unlock()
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
