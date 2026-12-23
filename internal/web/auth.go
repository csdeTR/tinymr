package web

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"time"

	"github.com/csdeTR/tinymr/internal/apptime"
	"github.com/csdeTR/tinymr/internal/auth"
	"github.com/csdeTR/tinymr/internal/remote"
	"github.com/csdeTR/tinymr/internal/settings"
	"github.com/csdeTR/tinymr/internal/store"
)

const (
	adminCookie = "tinymr_admin"
	sessionTTL  = 30 * 24 * time.Hour
)

var versionPattern = regexp.MustCompile(`(?i)(?:version\s+)?(\d+)\.(\d+)(?:\.(\d+))?`)

type setupRequest struct {
	Username            string             `json:"username"`
	Password            string             `json:"password"`
	Brand               string             `json:"brand"`
	Language            string             `json:"language"`
	Timezone            string             `json:"timezone"`
	PageInfo            string             `json:"pageInfo"`
	Storages            []settings.Storage `json:"storages"`
	KeepOriginal        bool               `json:"keepOriginal"`
	KeepOriginalStorage string             `json:"keepOriginalStorage"`
}

type loginRequest struct {
	Username string `json:"username"`
	Password string `json:"password"`
}

type accountRequest struct {
	CurrentPassword string `json:"currentPassword"`
	Username        string `json:"username"`
	Password        string `json:"password"`
}

func (s *Server) handleBootstrap(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		methodNotAllowed(w)
		return
	}
	ctx := r.Context()
	setup, err := s.store.IsSetup(ctx)
	if err != nil {
		writeErrorDetail(w, http.StatusInternalServerError, "internal", "读取初始化状态失败。", err.Error())
		return
	}
	cfg, err := settings.Load(ctx, s.store.DB)
	if err != nil {
		writeErrorDetail(w, http.StatusInternalServerError, "internal", "读取设置失败。", err.Error())
		return
	}

	username := ""
	authenticated := false
	if _, session, ok := s.adminSession(r); ok {
		username = session.Username
		authenticated = true
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"setup":         setup,
		"authenticated": authenticated,
		"username":      username,
		"settings":      settings.Public(cfg),
		"version":       s.version,
		"arch":          runtime.GOARCH,
		"lowMemory": map[string]any{
			"active":           s.lowMemory,
			"memoryLimitBytes": s.memoryLimitBytes,
		},
	})
}

func (s *Server) handleSetupEnv(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		methodNotAllowed(w)
		return
	}
	ctx := r.Context()
	setup, err := s.store.IsSetup(ctx)
	if err != nil {
		writeErrorDetail(w, http.StatusInternalServerError, "internal", "读取初始化状态失败。", err.Error())
		return
	}
	if setup {
		if _, _, ok := s.requireAdmin(w, r); !ok {
			return
		}
	}
	if !s.envLimiter.Allow(clientIP(r, s.cfg.TrustProxy)) {
		writeError(w, http.StatusTooManyRequests, "rate_limited", "环境检测过于频繁，请稍后再试。")
		return
	}

	ffmpegPath := s.toolPath(r.URL.Query().Get("ffmpeg"), s.cfg.FFmpeg, "ffmpeg")
	ffprobePath := s.toolPath(r.URL.Query().Get("ffprobe"), s.cfg.FFprobe, "ffprobe")
	writeJSON(w, http.StatusOK, map[string]any{
		"minimum": "7.0",
		"ffmpeg":  probeTool(ctx, ffmpegPath),
		"ffprobe": probeTool(ctx, ffprobePath),
	})
}

func (s *Server) toolPath(requested, configured, base string) string {
	if requested == "" || requested == configured {
		return configured
	}
	if !filepath.IsAbs(requested) {
		return configured
	}
	name := strings.TrimSuffix(strings.ToLower(filepath.Base(requested)), ".exe")
	if name != base {
		return configured
	}
	return requested
}

func probeTool(ctx context.Context, path string) map[string]any {
	out := map[string]any{"path": path, "ok": false, "version": "", "error": ""}
	if strings.TrimSpace(path) == "" {
		out["error"] = "未配置路径。"
		return out
	}
	if filepath.IsAbs(path) {
		info, err := os.Stat(path)
		if err != nil || info.IsDir() {
			out["error"] = "文件不存在或不可执行。"
			return out
		}
	}
	probeCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	cmd := exec.CommandContext(probeCtx, path, "-version")
	data, err := cmd.CombinedOutput()
	if err != nil {
		out["error"] = "执行失败，请检查路径与权限。"
		return out
	}
	version, major, minor := parseToolVersion(string(data))
	if version == "" {
		out["error"] = "无法识别版本。"
		return out
	}
	out["version"] = version
	out["major"] = major
	out["minor"] = minor
	if major < 7 {
		out["error"] = "版本低于 7.0。"
		return out
	}
	out["ok"] = true
	return out
}

func parseToolVersion(output string) (version string, major, minor int) {
	match := versionPattern.FindStringSubmatch(output)
	if len(match) < 3 {
		return "", 0, 0
	}
	major, _ = strconv.Atoi(match[1])
	minor, _ = strconv.Atoi(match[2])
	version = fmt.Sprintf("%d.%d", major, minor)
	if len(match) > 3 && match[3] != "" {
		version += "." + match[3]
	}
	return version, major, minor
}

func (s *Server) handleSetup(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		methodNotAllowed(w)
		return
	}
	if !s.setupLimiter.Allow(clientIP(r, s.cfg.TrustProxy)) {
		writeError(w, http.StatusTooManyRequests, "rate_limited", "初始化请求过于频繁，请稍后再试。")
		return
	}
	var req setupRequest
	if !decodeJSON(w, r, &req) {
		return
	}
	ctx := r.Context()
	setup, err := s.store.IsSetup(ctx)
	if err != nil {
		writeErrorDetail(w, http.StatusInternalServerError, "internal", "读取初始化状态失败。", err.Error())
		return
	}
	if setup {
		writeError(w, http.StatusConflict, "already_setup", "服务已完成初始化。")
		return
	}
	req.Username = strings.TrimSpace(req.Username)
	if err := auth.ValidateUsername(req.Username); err != nil {
		writeError(w, http.StatusBadRequest, "invalid_username", "用户名需为 1 至 64 个字符。")
		return
	}
	if err := auth.ValidatePassword(req.Password); err != nil {
		writeError(w, http.StatusBadRequest, "invalid_password", "密码长度需为 1 至 256 个字符。")
		return
	}
	cfg := settings.DefaultForLanguage(req.Language)
	if strings.TrimSpace(req.Brand) != "" {
		cfg.Brand = strings.TrimSpace(req.Brand)
	}
	if req.Language != "" {
		cfg.Language = req.Language
	}
	if req.Timezone != "" {
		cfg.Timezone = req.Timezone
	}
	if req.PageInfo != "" {
		cfg.PageInfo = req.PageInfo
	}
	if len(req.Storages) > 0 {
		cfg.Storages = req.Storages
	}
	for i := range cfg.Storages {
		trimStorage(&cfg.Storages[i])
		if cfg.Storages[i].ID == "local" && cfg.Storages[i].Type == "local" {
			continue
		}
		if err := validateStorage(cfg.Storages[i]); err != nil {
			writeErrorDetail(w, http.StatusBadRequest, "storage_config", "存储配置无效。", err.Error())
			return
		}
	}
	cfg.KeepOriginal = req.KeepOriginal
	if req.KeepOriginalStorage != "" {
		cfg.KeepOriginalStorage = req.KeepOriginalStorage
	}
	settingsJSON, err := settings.Marshal(cfg)
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid_settings", "初始化设置无效。")
		return
	}
	hash, err := auth.HashPasswordWithParams(req.Password, s.passwordParams)
	if err != nil {
		writeErrorDetail(w, http.StatusInternalServerError, "internal", "生成密码哈希失败。", err.Error())
		return
	}
	if err := s.store.Setup(ctx, req.Username, hash, settingsJSON, time.Now().UnixMilli()); err != nil {
		if errors.Is(err, store.ErrAlreadySetup) {
			writeError(w, http.StatusConflict, "already_setup", "服务已完成初始化。")
			return
		}
		writeErrorDetail(w, http.StatusInternalServerError, "internal", "初始化失败。", err.Error())
		return
	}
	if err := apptime.Set(cfg.Timezone); err != nil {
		slog.Warn("apply setup timezone", "timezone", cfg.Timezone, "error", err)
	}
	token, err := auth.NewToken()
	if err != nil {
		writeErrorDetail(w, http.StatusInternalServerError, "internal", "生成会话失败。", err.Error())
		return
	}
	now := time.Now()
	if err := s.store.CreateSession(ctx, store.Session{
		IDHash:    auth.TokenHash(token),
		Username:  req.Username,
		CreatedAt: now.UnixMilli(),
		LastSeen:  now.UnixMilli(),
		ExpiresAt: now.Add(sessionTTL).UnixMilli(),
		IP:        clientIP(r, s.cfg.TrustProxy),
		UserAgent: r.UserAgent(),
	}); err != nil {
		writeErrorDetail(w, http.StatusInternalServerError, "internal", "创建会话失败。", err.Error())
		return
	}
	setAdminCookie(w, token, s.cookieSecure(r))
	writeJSON(w, http.StatusOK, map[string]any{"username": req.Username})
}

func (s *Server) handleSetupStorageTest(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		methodNotAllowed(w)
		return
	}
	if !s.setupLimiter.Allow(clientIP(r, s.cfg.TrustProxy)) {
		writeError(w, http.StatusTooManyRequests, "rate_limited", "初始化请求过于频繁，请稍后再试。")
		return
	}
	ctx := r.Context()
	setup, err := s.store.IsSetup(ctx)
	if err != nil || setup {
		writeError(w, http.StatusConflict, "already_setup", "服务已完成初始化。")
		return
	}
	var body struct {
		Storage settings.Storage `json:"storage"`
	}
	if !decodeJSON(w, r, &body) {
		return
	}
	if body.Storage.Type == "local" || body.Storage.ID == "local" {
		writeJSON(w, http.StatusOK, map[string]any{"ok": true})
		return
	}
	client, err := remote.New(body.Storage)
	if err != nil {
		writeError(w, http.StatusBadRequest, "storage_config", "存储配置无效。")
		return
	}
	lockKey := "setup:" + body.Storage.ID
	if !s.acquireStorageTest(lockKey) {
		writeError(w, http.StatusTooManyRequests, "test_in_progress", "该存储正在测试连接，请稍候。")
		return
	}
	defer s.releaseStorageTest(lockKey)
	testCtx, cancel := context.WithTimeout(ctx, storageTestTimeout)
	defer cancel()
	if err := client.Test(testCtx); err != nil {
		writeError(w, http.StatusBadGateway, "storage_test_failed", storageTestMessage(err))
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func (s *Server) handleLogin(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		methodNotAllowed(w)
		return
	}
	ip := clientIP(r, s.cfg.TrustProxy)
	if !s.loginLimiter.Allow(ip) {
		writeError(w, http.StatusTooManyRequests, "rate_limited", "登录尝试过于频繁，请稍后再试。")
		return
	}
	var req loginRequest
	if !decodeJSON(w, r, &req) {
		return
	}
	ctx := r.Context()
	setup, err := s.store.IsSetup(ctx)
	if err != nil {
		writeErrorDetail(w, http.StatusInternalServerError, "internal", "读取初始化状态失败。", err.Error())
		return
	}
	if !setup {
		writeError(w, http.StatusConflict, "setup_required", "服务尚未完成初始化。")
		return
	}
	username, hash, err := s.store.AdminCredentials(ctx)
	if err != nil {
		writeErrorDetail(w, http.StatusInternalServerError, "internal", "读取账号失败。", err.Error())
		return
	}
	validPassword := auth.VerifyPassword(hash, req.Password)
	if !strings.EqualFold(strings.TrimSpace(req.Username), username) || !validPassword {
		writeError(w, http.StatusUnauthorized, "invalid_credentials", "用户名或密码错误。")
		return
	}
	token, err := auth.NewToken()
	if err != nil {
		writeErrorDetail(w, http.StatusInternalServerError, "internal", "生成会话失败。", err.Error())
		return
	}
	now := time.Now()
	if err := s.store.CreateSession(ctx, store.Session{
		IDHash:    auth.TokenHash(token),
		Username:  username,
		CreatedAt: now.UnixMilli(),
		LastSeen:  now.UnixMilli(),
		ExpiresAt: now.Add(sessionTTL).UnixMilli(),
		IP:        ip,
		UserAgent: r.UserAgent(),
	}); err != nil {
		writeErrorDetail(w, http.StatusInternalServerError, "internal", "创建会话失败。", err.Error())
		return
	}
	_ = s.store.DeleteOtherSessions(ctx, auth.TokenHash(token))
	setAdminCookie(w, token, s.cookieSecure(r))
	writeJSON(w, http.StatusOK, map[string]any{"username": username})
}

func (s *Server) handleLogout(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		methodNotAllowed(w)
		return
	}
	if cookie, err := r.Cookie(adminCookie); err == nil && cookie.Value != "" {
		_ = s.store.DeleteSession(r.Context(), auth.TokenHash(cookie.Value))
	}
	clearAdminCookie(w)
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func (s *Server) handleSession(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		methodNotAllowed(w)
		return
	}
	session, _, ok := s.requireAdmin(w, r)
	if !ok {
		return
	}
	listeners := s.presence.List(time.Now())
	writeJSON(w, http.StatusOK, map[string]any{
		"username":      session.Username,
		"expiresAt":     session.ExpiresAt,
		"listeners":     listeners,
		"listenerCount": len(listeners),
	})
}

func (s *Server) handleAccount(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		methodNotAllowed(w)
		return
	}
	session, _, ok := s.requireAdmin(w, r)
	if !ok {
		return
	}
	var req accountRequest
	if !decodeJSON(w, r, &req) {
		return
	}
	ctx := r.Context()
	if !s.reauthLimiter.Allow(clientIP(r, s.cfg.TrustProxy)) {
		writeError(w, http.StatusTooManyRequests, "rate_limited", "验证过于频繁，请稍后再试。")
		return
	}
	username, hash, err := s.store.AdminCredentials(ctx)
	if err != nil {
		writeErrorDetail(w, http.StatusInternalServerError, "internal", "读取账号失败。", err.Error())
		return
	}
	if !auth.VerifyPassword(hash, req.CurrentPassword) {
		writeError(w, http.StatusForbidden, "invalid_password", "当前密码不正确。")
		return
	}

	newUsername := strings.TrimSpace(req.Username)
	if newUsername == "" {
		newUsername = username
	}
	if err := auth.ValidateUsername(newUsername); err != nil {
		writeError(w, http.StatusBadRequest, "invalid_username", "用户名需为 1 至 64 个字符。")
		return
	}

	newHash := ""
	if req.Password != "" {
		if err := auth.ValidatePassword(req.Password); err != nil {
			writeError(w, http.StatusBadRequest, "invalid_password", "密码长度需为 1 至 256 个字符。")
			return
		}
		newHash, err = auth.HashPasswordWithParams(req.Password, s.passwordParams)
		if err != nil {
			writeErrorDetail(w, http.StatusInternalServerError, "internal", "生成密码哈希失败。", err.Error())
			return
		}
	}
	if err := s.store.UpdateAdmin(ctx, newUsername, newHash); err != nil {
		writeErrorDetail(w, http.StatusInternalServerError, "internal", "更新账号失败。", err.Error())
		return
	}
	if newUsername != username {
		if err := s.store.RenameSessions(ctx, newUsername); err != nil {
			writeErrorDetail(w, http.StatusInternalServerError, "internal", "更新会话用户名失败。", err.Error())
			return
		}
	}
	if newHash != "" {
		if err := s.store.DeleteOtherSessions(ctx, session.IDHash); err != nil {
			writeErrorDetail(w, http.StatusInternalServerError, "internal", "清理旧会话失败。", err.Error())
			return
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{"username": newUsername})
}

func (s *Server) adminSession(r *http.Request) (string, store.Session, bool) {
	cookie, err := r.Cookie(adminCookie)
	if err != nil || cookie.Value == "" {
		return "", store.Session{}, false
	}
	hash := auth.TokenHash(cookie.Value)
	now := time.Now()
	session, err := s.store.Session(r.Context(), hash, now.UnixMilli())
	if err != nil {
		return "", store.Session{}, false
	}
	if now.UnixMilli()-session.LastSeen > (5*time.Minute).Milliseconds() ||
		session.ExpiresAt < now.Add(15*24*time.Hour).UnixMilli() {
		expires := now.Add(sessionTTL).UnixMilli()
		if err := s.store.TouchSession(r.Context(), hash, now.UnixMilli(), expires); err == nil {
			session.LastSeen = now.UnixMilli()
			session.ExpiresAt = expires
		}
	}
	return hash, session, true
}

func (s *Server) requireAdmin(w http.ResponseWriter, r *http.Request) (store.Session, string, bool) {
	hash, session, ok := s.adminSession(r)
	if !ok {
		writeError(w, http.StatusUnauthorized, "unauthorized", "请先登录管理页。")
		return store.Session{}, "", false
	}
	return session, hash, true
}

func (s *Server) cookieSecure(r *http.Request) bool {
	if r.TLS != nil {
		return true
	}
	return s.cfg.TrustProxy && strings.EqualFold(strings.TrimSpace(r.Header.Get("X-Forwarded-Proto")), "https")
}

func setAdminCookie(w http.ResponseWriter, token string, secure bool) {
	http.SetCookie(w, &http.Cookie{
		Name:     adminCookie,
		Value:    token,
		Path:     "/",
		MaxAge:   int(sessionTTL / time.Second),
		HttpOnly: true,
		Secure:   secure,
		SameSite: http.SameSiteLaxMode,
	})
}

func clearAdminCookie(w http.ResponseWriter) {
	http.SetCookie(w, &http.Cookie{
		Name:     adminCookie,
		Value:    "",
		Path:     "/",
		MaxAge:   -1,
		HttpOnly: true,
		SameSite: http.SameSiteLaxMode,
	})
}

func (s *Server) checkCSRF(w http.ResponseWriter, r *http.Request) bool {
	if r.Method == http.MethodGet || r.Method == http.MethodHead || r.Method == http.MethodOptions {
		return true
	}
	if r.Header.Get("X-TMR-CSRF") != "1" {
		writeError(w, http.StatusForbidden, "csrf_failed", "请求缺少安全标头。")
		return false
	}
	if origin := r.Header.Get("Origin"); origin != "" {
		u, err := url.Parse(origin)
		expectedHost := r.Host
		if s.cfg.TrustProxy {
			if forwarded := strings.TrimSpace(r.Header.Get("X-Forwarded-Host")); forwarded != "" {
				expectedHost = forwarded
			}
		}
		if err != nil || !strings.EqualFold(u.Host, expectedHost) {
			writeError(w, http.StatusForbidden, "origin_mismatch", "请求来源不被允许。")
			return false
		}
	}
	if r.Header.Get("Sec-Fetch-Site") == "cross-site" {
		writeError(w, http.StatusForbidden, "origin_mismatch", "请求来源不被允许。")
		return false
	}
	return true
}

func decodeJSON(w http.ResponseWriter, r *http.Request, dst any) bool {
	r.Body = http.MaxBytesReader(w, r.Body, 1<<20)
	dec := json.NewDecoder(r.Body)
	dec.DisallowUnknownFields()
	if err := dec.Decode(dst); err != nil {
		writeError(w, http.StatusBadRequest, "invalid_json", "请求内容格式不正确。")
		return false
	}
	if err := dec.Decode(&struct{}{}); err != io.EOF {
		writeError(w, http.StatusBadRequest, "invalid_json", "请求只能包含一个 JSON 对象。")
		return false
	}
	return true
}

func clientIP(r *http.Request, trustProxy bool) string {
	if trustProxy {
		if forwarded := r.Header.Get("X-Forwarded-For"); forwarded != "" {
			parts := strings.Split(forwarded, ",")
			if last := strings.TrimSpace(parts[len(parts)-1]); last != "" {
				return last
			}
		}
		if real := strings.TrimSpace(r.Header.Get("X-Real-IP")); real != "" {
			return real
		}
	}
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		return r.RemoteAddr
	}
	return host
}
