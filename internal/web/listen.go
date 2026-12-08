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

type listenerTokens struct {
	mu     sync.Mutex
	tokens map[string]int64
}

func newListenerTokens() *listenerTokens {
	return &listenerTokens{tokens: make(map[string]int64)}
}

func (t *listenerTokens) add(hash string, expiresAt int64) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.tokens[hash] = expiresAt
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
		writeError(w, http.StatusInternalServerError, "internal", "读取访问设置失败。")
		return
	}
	if required && (hash == "" || !auth.VerifyPassword(hash, body.Password)) {
		writeError(w, http.StatusUnauthorized, "invalid_password", "收听密码错误。")
		return
	}
	token, err := auth.NewToken()
	if err != nil {
		writeError(w, http.StatusInternalServerError, "internal", "生成访问凭证失败。")
		return
	}
	expires := time.Now().Add(sessionTTL)
	s.listeners.add(auth.TokenHash(token), expires.UnixMilli())
	setListenCookie(w, token, expires)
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
	s.listeners.add(hash, expires.UnixMilli())
	setListenCookie(w, token, expires)
	return hash, true
}

func setListenCookie(w http.ResponseWriter, token string, expires time.Time) {
	http.SetCookie(w, &http.Cookie{
		Name:     listenCookie,
		Value:    token,
		Path:     "/",
		Expires:  expires,
		MaxAge:   int(sessionTTL / time.Second),
		HttpOnly: true,
		SameSite: http.SameSiteLaxMode,
	})
}

func (s *Server) handleNow(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		methodNotAllowed(w)
		return
	}
	status, err := s.engine.Status(r.Context())
	if err != nil {
		writeError(w, http.StatusInternalServerError, "internal", "读取播放状态失败。")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"current":    status.Current,
		"cache":      status.Cache,
		"serverTime": time.Now().UnixMilli(),
	})
}

func (s *Server) handleHistory(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		methodNotAllowed(w)
		return
	}
	items, err := s.engine.History(r.Context())
	if err != nil {
		writeError(w, http.StatusInternalServerError, "internal", "读取播放历史失败。")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"history": items})
}
