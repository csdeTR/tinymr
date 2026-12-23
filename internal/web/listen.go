package web

import (
	"context"
	"database/sql"
	"errors"
	"net/http"
	"sync"
	"time"

	"github.com/csdeTR/tinymr/internal/auth"
	"github.com/csdeTR/tinymr/internal/settings"
	"github.com/csdeTR/tinymr/internal/store"
)

const listenCookie = "tinymr_listen"

const maxListenerTokens = 50000

type listenerTokens struct {
	mu     sync.Mutex
	tokens map[string]int64
}

func newListenerTokens() *listenerTokens {
	return &listenerTokens{tokens: make(map[string]int64)}
}

func (t *listenerTokens) add(hash string, expiresAt int64) bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	if _, ok := t.tokens[hash]; !ok && len(t.tokens) >= maxListenerTokens {
		now := time.Now().UnixMilli()
		for key, expires := range t.tokens {
			if expires <= now {
				delete(t.tokens, key)
			}
		}
		if len(t.tokens) >= maxListenerTokens {
			return false
		}
	}
	t.tokens[hash] = expiresAt
	return true
}

func (t *listenerTokens) clear() {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.tokens = make(map[string]int64)
}

func (t *listenerTokens) remove(hash string) {
	t.mu.Lock()
	defer t.mu.Unlock()
	delete(t.tokens, hash)
}

func (t *listenerTokens) valid(hash string, now int64) bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	expires, ok := t.tokens[hash]
	if !ok {
		return false
	}
	if expires <= now {
		delete(t.tokens, hash)
		return false
	}
	return true
}

func (t *listenerTokens) hashFor(r *http.Request) string {
	cookie, err := r.Cookie(listenCookie)
	if err != nil || cookie.Value == "" {
		return ""
	}
	return auth.TokenHash(cookie.Value)
}

func (s *Server) listenRequired(ctx context.Context) (bool, string, error) {
	cfg, err := settings.Load(ctx, s.store.DB)
	if err != nil {
		return false, "", err
	}
	if !cfg.PlayPasswordOn {
		return false, "", nil
	}
	hash, err := s.store.Setting(ctx, store.KeyPlayPasswordHash)
	if errors.Is(err, sql.ErrNoRows) {
		return true, "", nil
	}
	if err != nil {
		return false, "", err
	}
	return true, hash, nil
}

func (s *Server) hasListenAccess(r *http.Request) bool {
	required, _, err := s.listenRequired(r.Context())
	if err != nil {
		return false
	}
	if !required {
		return true
	}
	hash := s.listeners.hashFor(r)
	return hash != "" && s.listeners.valid(hash, time.Now().UnixMilli())
}

func (s *Server) handleListenAuth(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		methodNotAllowed(w)
		return
	}
	if !s.listenLimiter.Allow(clientIP(r, s.cfg.TrustProxy)) {
		writeError(w, http.StatusTooManyRequests, "rate_limited", "验证过于频繁，请稍后再试。")
		return
	}
	var body struct {
		Password string `json:"password"`
	}
	if !decodeJSON(w, r, &body) {
		return
	}
	required, hash, err := s.listenRequired(r.Context())
	if err != nil {
		writeErrorDetail(w, http.StatusInternalServerError, "internal", "读取访问设置失败。", err.Error())
		return
	}
	if !required && s.presence.IPBlocked(clientIP(r, s.cfg.TrustProxy), time.Now()) {
		writeError(w, http.StatusUnauthorized, "listener_disconnected", "该听众已被断开。")
		return
	}
	if required && (hash == "" || !auth.VerifyPassword(hash, body.Password)) {
		writeError(w, http.StatusUnauthorized, "invalid_password", "收听密码错误。")
		return
	}
	token, err := auth.NewToken()
	if err != nil {
		writeErrorDetail(w, http.StatusInternalServerError, "internal", "生成访问凭证失败。", err.Error())
		return
	}
	expires := time.Now().Add(sessionTTL)
	if !s.listeners.add(auth.TokenHash(token), expires.UnixMilli()) {
		writeError(w, http.StatusTooManyRequests, "listener_limit", "听众凭证数量已达上限，请稍后再试。")
		return
	}
	setListenCookie(w, token, expires, s.cookieSecure(r))
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func (s *Server) ensureListenToken(w http.ResponseWriter, r *http.Request) (string, bool) {
	if hash := s.listeners.hashFor(r); hash != "" && s.listeners.valid(hash, time.Now().UnixMilli()) {
		return hash, true
	}
	required, _, err := s.listenRequired(r.Context())
	if err != nil || required {
		return "", false
	}
	token, err := auth.NewToken()
	if err != nil {
		return "", false
	}
	hash := auth.TokenHash(token)
	expires := time.Now().Add(sessionTTL)
	if !s.listeners.add(hash, expires.UnixMilli()) {
		return "", false
	}
	setListenCookie(w, token, expires, s.cookieSecure(r))
	return hash, true
}

func setListenCookie(w http.ResponseWriter, token string, expires time.Time, secure bool) {
	http.SetCookie(w, &http.Cookie{
		Name:     listenCookie,
		Value:    token,
		Path:     "/",
		Expires:  expires,
		MaxAge:   int(sessionTTL / time.Second),
		HttpOnly: true,
		Secure:   secure,
		SameSite: http.SameSiteLaxMode,
	})
}

func (s *Server) handleNow(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		methodNotAllowed(w)
		return
	}
	if !s.hasListenAccess(r) {
		writeError(w, http.StatusUnauthorized, "listen_password", "请先输入收听密码。")
		return
	}
	status, err := s.engine.StatusLite(r.Context())
	if err != nil {
		writeErrorDetail(w, http.StatusInternalServerError, "internal", "读取播放状态失败。", err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"current":    status.Current,
		"cache":      status.Cache,
		"listeners":  s.presence.Count(time.Now()),
		"playback":   s.playback.State(status.Current.TrackID != "" && status.Current.Playing),
		"serverTime": time.Now().UnixMilli(),
	})
}

func (s *Server) handleListenPing(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		methodNotAllowed(w)
		return
	}
	if !s.pingLimiter.Allow(clientIP(r, s.cfg.TrustProxy)) {
		writeError(w, http.StatusTooManyRequests, "rate_limited", "请求过于频繁，请稍后再试。")
		return
	}
	var body struct {
		Mode  string `json:"mode"`
		TabID string `json:"tabId"`
	}
	if !decodeJSON(w, r, &body) {
		return
	}
	if body.Mode != "live" && body.Mode != "cache" {
		body.Mode = "live"
	}
	if !validTabID(body.TabID) {
		writeError(w, http.StatusBadRequest, "invalid_tab", "标签页标识无效。")
		return
	}
	now := time.Now()
	hash := s.listeners.hashFor(r)
	if hash != "" && s.presence.Revoked(hash, body.TabID, now) {
		writeError(w, http.StatusUnauthorized, "listener_disconnected", "该听众已被断开。")
		return
	}
	required, _, err := s.listenRequired(r.Context())
	if err != nil {
		writeErrorDetail(w, http.StatusInternalServerError, "internal", "读取访问设置失败。", err.Error())
		return
	}
	if !required && s.presence.IPBlocked(clientIP(r, s.cfg.TrustProxy), now) {
		writeError(w, http.StatusUnauthorized, "listener_disconnected", "该听众已被断开。")
		return
	}
	if required {
		if hash == "" || !s.listeners.valid(hash, now.UnixMilli()) {
			writeError(w, http.StatusUnauthorized, "listen_password", "请先输入收听密码。")
			return
		}
	} else if hash == "" || !s.listeners.valid(hash, now.UnixMilli()) {
		hash, _ = s.ensureListenToken(w, r)
		if hash == "" {
			writeError(w, http.StatusTooManyRequests, "listener_limit", "无法生成访问凭证，请稍后再试。")
			return
		}
	}
	listener := s.presence.Touch(hash, body.TabID, clientIP(r, s.cfg.TrustProxy), r.UserAgent(), body.Mode, now)
	status, err := s.engine.StatusLite(r.Context())
	if err != nil {
		writeErrorDetail(w, http.StatusInternalServerError, "internal", "读取播放状态失败。", err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"current":    status.Current,
		"cache":      status.Cache,
		"listeners":  s.presence.Count(now),
		"me":         listener,
		"playback":   s.playback.State(status.Current.TrackID != "" && status.Current.Playing),
		"serverTime": now.UnixMilli(),
	})
}

func (s *Server) handleListeners(w http.ResponseWriter, r *http.Request, parts []string) {
	if len(parts) == 0 {
		if r.Method != http.MethodGet {
			methodNotAllowed(w)
			return
		}
		listeners := s.presence.List(time.Now())
		writeJSON(w, http.StatusOK, map[string]any{"listeners": listeners})
		return
	}
	if len(parts) == 2 && parts[1] == "disconnect" && r.Method == http.MethodPost {
		now := time.Now()
		hash, ip, ok := s.presence.Disconnect(parts[0], now)
		if !ok {
			writeError(w, http.StatusNotFound, "not_found", "听众不存在。")
			return
		}
		s.listeners.remove(hash)
		if required, _, _ := s.listenRequired(r.Context()); !required {
			s.presence.BlockIP(ip, now, 30*time.Minute)
		}
		writeJSON(w, http.StatusOK, map[string]any{"ok": true})
		return
	}
	writeError(w, http.StatusNotFound, "not_found", "接口不存在。")
}

func (s *Server) handleListenLeave(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		methodNotAllowed(w)
		return
	}
	var body struct {
		TabID string `json:"tabId"`
	}
	if !decodeJSON(w, r, &body) {
		return
	}
	if !validTabID(body.TabID) {
		writeError(w, http.StatusBadRequest, "invalid_tab", "标签页标识无效。")
		return
	}
	hash := s.listeners.hashFor(r)
	if hash != "" {
		s.presence.Leave(hash, body.TabID)
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func validTabID(value string) bool {
	if value == "" {
		return true
	}
	if len(value) < 8 || len(value) > 64 {
		return false
	}
	for _, ch := range value {
		if (ch >= 'a' && ch <= 'z') || (ch >= 'A' && ch <= 'Z') || (ch >= '0' && ch <= '9') || ch == '-' || ch == '_' {
			continue
		}
		return false
	}
	return true
}

func (s *Server) handleHistory(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		methodNotAllowed(w)
		return
	}
	if !s.hasListenAccess(r) {
		writeError(w, http.StatusUnauthorized, "listen_password", "请先输入收听密码。")
		return
	}
	items, err := s.engine.History(r.Context())
	if err != nil {
		writeErrorDetail(w, http.StatusInternalServerError, "internal", "读取播放历史失败。", err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"history": items})
}
