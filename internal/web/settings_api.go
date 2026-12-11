package web

import (
	"net/http"

	"github.com/csdeTR/tinymr/internal/auth"
	"github.com/csdeTR/tinymr/internal/settings"
	"github.com/csdeTR/tinymr/internal/store"
)

func (s *Server) handleSettings(w http.ResponseWriter, r *http.Request) {
	if _, _, ok := s.requireAdmin(w, r); !ok {
		return
	}
	switch r.Method {
	case http.MethodGet:
		s.writeSettings(w, r)
	case http.MethodPatch:
		ctx := r.Context()
		current, err := settings.Load(ctx, s.store.DB)
		if err != nil {
			writeError(w, http.StatusInternalServerError, "internal", "读取设置失败。")
			return
		}
		next := current
		if !decodeJSON(w, r, &next) {
			return
		}
		// 旧页面没有 cacheExtended，超过 600 秒的请求按扩展窗口处理，避免升级后保存失败。
		if next.CacheSeconds > 600 && !next.CacheExtended {
			next.CacheExtended = true
		}
		preserveSecrets(&next, current)
		fallbackKeepStorage(&next)
		hash, hashErr := s.store.Setting(ctx, store.KeyPlayPasswordHash)
		hasPassword := hashErr == nil && hash != ""
		if next.PlayPasswordOn && !hasPassword {
			writeError(w, http.StatusBadRequest, "play_password_missing", "请先设置收听密码。")
			return
		}
		if current.PlayPasswordOn && !next.PlayPasswordOn {
			_ = s.store.DeleteSetting(ctx, store.KeyPlayPasswordHash)
			s.listeners.clear()
			s.presence.Clear()
		}
		if err := settings.Save(ctx, s.store.DB, next); err != nil {
			writeError(w, http.StatusBadRequest, "invalid_settings", "设置值无效。")
			return
		}
		s.writeSettings(w, r)
	default:
		methodNotAllowed(w)
	}
}

func (s *Server) writeSettings(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	cfg, err := settings.Load(ctx, s.store.DB)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "internal", "读取设置失败。")
		return
	}
	hash, hashErr := s.store.Setting(ctx, store.KeyPlayPasswordHash)
	username, _ := s.store.Setting(ctx, store.KeyAdminUsername)
	writeJSON(w, http.StatusOK, map[string]any{
		"settings":        maskSettings(cfg),
		"playPasswordSet": hashErr == nil && hash != "",
		"adminUsername":   username,
	})
}

func fallbackKeepStorage(next *settings.Settings) {
	for _, storage := range next.Storages {
		if storage.ID == next.KeepOriginalStorage {
			return
		}
	}
	next.KeepOriginalStorage = "local"
}

func preserveSecrets(next *settings.Settings, current settings.Settings) {
	byID := make(map[string]settings.Storage, len(current.Storages))
	for _, storage := range current.Storages {
		byID[storage.ID] = storage
	}
	for i := range next.Storages {
		old, ok := byID[next.Storages[i].ID]
		if !ok {
			continue
		}
		if next.Storages[i].SecretKey == "" {
			next.Storages[i].SecretKey = old.SecretKey
		}
		if next.Storages[i].Password == "" {
			next.Storages[i].Password = old.Password
		}
		next.Storages[i].SecretSet = false
	}
}

func maskSettings(cfg settings.Settings) settings.Settings {
	out := cfg
	out.Storages = append([]settings.Storage(nil), cfg.Storages...)
	for i := range out.Storages {
		if out.Storages[i].SecretKey != "" || out.Storages[i].Password != "" {
			out.Storages[i].SecretSet = true
		}
		out.Storages[i].SecretKey = ""
		out.Storages[i].Password = ""
	}
	return out
}

func (s *Server) handlePlayPassword(w http.ResponseWriter, r *http.Request) {
	if _, _, ok := s.requireAdmin(w, r); !ok {
		return
	}
	ctx := r.Context()
	switch r.Method {
	case http.MethodPost:
		var body struct {
			Password string `json:"password"`
		}
		if !decodeJSON(w, r, &body) {
			return
		}
		if len(body.Password) < 4 || len(body.Password) > 256 {
			writeError(w, http.StatusBadRequest, "invalid_password", "收听密码长度需为 4 至 256 个字符。")
			return
		}
		hash, err := auth.HashPassword(body.Password)
		if err != nil {
			writeError(w, http.StatusInternalServerError, "internal", "生成密码哈希失败。")
			return
		}
		if err := s.store.SetSetting(ctx, store.KeyPlayPasswordHash, hash); err != nil {
			writeError(w, http.StatusInternalServerError, "internal", "保存收听密码失败。")
			return
		}
		cfg, err := settings.Load(ctx, s.store.DB)
		if err != nil {
			writeError(w, http.StatusInternalServerError, "internal", "读取设置失败。")
			return
		}
		cfg.PlayPasswordOn = true
		if err := settings.Save(ctx, s.store.DB, cfg); err != nil {
			writeError(w, http.StatusInternalServerError, "internal", "保存设置失败。")
			return
		}
		s.listeners.clear()
		s.presence.Clear()
		writeJSON(w, http.StatusOK, map[string]any{"ok": true})
	case http.MethodDelete:
		_ = s.store.DeleteSetting(ctx, store.KeyPlayPasswordHash)
		cfg, err := settings.Load(ctx, s.store.DB)
		if err != nil {
			writeError(w, http.StatusInternalServerError, "internal", "读取设置失败。")
			return
		}
		cfg.PlayPasswordOn = false
		if err := settings.Save(ctx, s.store.DB, cfg); err != nil {
			writeError(w, http.StatusInternalServerError, "internal", "保存设置失败。")
			return
		}
		s.listeners.clear()
		s.presence.Clear()
		writeJSON(w, http.StatusOK, map[string]any{"ok": true})
	default:
		methodNotAllowed(w)
	}
}
