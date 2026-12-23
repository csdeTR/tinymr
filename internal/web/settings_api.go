package web

import (
	"encoding/json"
	"log/slog"
	"net/http"
	"strings"

	"github.com/csdeTR/tinymr/internal/apptime"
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
			writeErrorDetail(w, http.StatusInternalServerError, "internal", "读取设置失败。", err.Error())
			return
		}
		var raw map[string]json.RawMessage
		if !decodeJSON(w, r, &raw) {
			return
		}
		for key := range raw {
			if strings.EqualFold(key, "storages") {
				writeError(w, http.StatusBadRequest, "storages_managed_separately", "存储配置请使用存储接口单独保存。")
				return
			}
		}
		body, err := json.Marshal(raw)
		if err != nil {
			writeError(w, http.StatusBadRequest, "invalid_settings", "设置值无效。")
			return
		}
		next := current
		if err := json.Unmarshal(body, &next); err != nil {
			writeError(w, http.StatusBadRequest, "invalid_settings", "设置值无效。")
			return
		}
		if s.lowMemory {
			next.LowMemory = current.LowMemory
		}
		// 旧页面没有 cacheExtended，超过 600 秒的请求按扩展窗口处理，避免升级后保存失败。
		if next.CacheSeconds > 600 && !next.CacheExtended {
			next.CacheExtended = true
		}
		fallbackKeepStorage(&next)
		hash, hashErr := s.store.Setting(ctx, store.KeyPlayPasswordHash)
		hasPassword := hashErr == nil && hash != ""
		if next.PlayPasswordOn && !hasPassword {
			writeError(w, http.StatusBadRequest, "play_password_missing", "请先设置收听密码。")
			return
		}
		tx, err := s.store.DB.BeginTx(ctx, nil)
		if err != nil {
			writeErrorDetail(w, http.StatusInternalServerError, "internal", "保存设置失败。", err.Error())
			return
		}
		defer tx.Rollback()
		if err := settings.SaveTx(ctx, tx, next); err != nil {
			writeError(w, http.StatusBadRequest, "invalid_settings", "设置值无效。")
			return
		}
		disabledPassword := current.PlayPasswordOn && !next.PlayPasswordOn
		if disabledPassword {
			if _, err := tx.ExecContext(ctx, `DELETE FROM settings WHERE key = ?`, store.KeyPlayPasswordHash); err != nil {
				writeErrorDetail(w, http.StatusInternalServerError, "internal", "保存设置失败。", err.Error())
				return
			}
		}
		if err := tx.Commit(); err != nil {
			writeErrorDetail(w, http.StatusInternalServerError, "internal", "保存设置失败。", err.Error())
			return
		}
		if err := s.engine.ReloadSettings(ctx); err != nil {
			slog.Warn("reload settings cache", "error", err)
		}
		if disabledPassword {
			s.listeners.clear()
			s.presence.Clear()
		}
		if err := apptime.Set(next.Timezone); err != nil {
			slog.Warn("apply settings timezone", "timezone", next.Timezone, "error", err)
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
		writeErrorDetail(w, http.StatusInternalServerError, "internal", "读取设置失败。", err.Error())
		return
	}
	hash, hashErr := s.store.Setting(ctx, store.KeyPlayPasswordHash)
	username, _ := s.store.Setting(ctx, store.KeyAdminUsername)
	writeJSON(w, http.StatusOK, map[string]any{
		"settings":        maskSettings(cfg.Effective(s.lowMemory)),
		"playPasswordSet": hashErr == nil && hash != "",
		"adminUsername":   username,
		"lowMemory": map[string]any{
			"active":           s.lowMemory,
			"memoryLimitBytes": s.memoryLimitBytes,
		},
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
		if len(body.Password) < 1 || len(body.Password) > 256 {
			writeError(w, http.StatusBadRequest, "invalid_password", "收听密码长度需为 1 至 256 个字符。")
			return
		}
		hash, err := auth.HashPasswordWithParams(body.Password, s.passwordParams)
		if err != nil {
			writeErrorDetail(w, http.StatusInternalServerError, "internal", "生成密码哈希失败。", err.Error())
			return
		}
		cfg, err := settings.Load(ctx, s.store.DB)
		if err != nil {
			writeErrorDetail(w, http.StatusInternalServerError, "internal", "读取设置失败。", err.Error())
			return
		}
		cfg.PlayPasswordOn = true
		tx, err := s.store.DB.BeginTx(ctx, nil)
		if err != nil {
			writeErrorDetail(w, http.StatusInternalServerError, "internal", "保存收听密码失败。", err.Error())
			return
		}
		defer tx.Rollback()
		if _, err := tx.ExecContext(ctx, `INSERT INTO settings (key, value) VALUES (?, ?)
			ON CONFLICT(key) DO UPDATE SET value = excluded.value`, store.KeyPlayPasswordHash, hash); err != nil {
			writeErrorDetail(w, http.StatusInternalServerError, "internal", "保存收听密码失败。", err.Error())
			return
		}
		if err := settings.SaveTx(ctx, tx, cfg); err != nil {
			writeErrorDetail(w, http.StatusInternalServerError, "internal", "保存设置失败。", err.Error())
			return
		}
		if err := tx.Commit(); err != nil {
			writeErrorDetail(w, http.StatusInternalServerError, "internal", "保存收听密码失败。", err.Error())
			return
		}
		if err := s.engine.ReloadSettings(ctx); err != nil {
			slog.Warn("reload settings cache", "error", err)
		}
		s.listeners.clear()
		s.presence.Clear()
		writeJSON(w, http.StatusOK, map[string]any{"ok": true})
	case http.MethodDelete:
		cfg, err := settings.Load(ctx, s.store.DB)
		if err != nil {
			writeErrorDetail(w, http.StatusInternalServerError, "internal", "读取设置失败。", err.Error())
			return
		}
		cfg.PlayPasswordOn = false
		tx, err := s.store.DB.BeginTx(ctx, nil)
		if err != nil {
			writeErrorDetail(w, http.StatusInternalServerError, "internal", "保存设置失败。", err.Error())
			return
		}
		defer tx.Rollback()
		if err := settings.SaveTx(ctx, tx, cfg); err != nil {
			writeErrorDetail(w, http.StatusInternalServerError, "internal", "保存设置失败。", err.Error())
			return
		}
		if _, err := tx.ExecContext(ctx, `DELETE FROM settings WHERE key = ?`, store.KeyPlayPasswordHash); err != nil {
			writeErrorDetail(w, http.StatusInternalServerError, "internal", "删除收听密码失败。", err.Error())
			return
		}
		if err := tx.Commit(); err != nil {
			writeErrorDetail(w, http.StatusInternalServerError, "internal", "保存设置失败。", err.Error())
			return
		}
		if err := s.engine.ReloadSettings(ctx); err != nil {
			slog.Warn("reload settings cache", "error", err)
		}
		s.listeners.clear()
		s.presence.Clear()
		writeJSON(w, http.StatusOK, map[string]any{"ok": true})
	default:
		methodNotAllowed(w)
	}
}
