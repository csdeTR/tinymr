package web

import (
	"errors"
	"log/slog"
	"net/http"

	"github.com/csdeTR/tinymr/internal/auth"
	"github.com/csdeTR/tinymr/internal/maintenance"
)

func (s *Server) handleFactoryReset(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		methodNotAllowed(w)
		return
	}
	s.resetMu.Lock()
	defer s.resetMu.Unlock()

	var body struct {
		Password             string `json:"password"`
		Confirm              string `json:"confirm"`
		PurgeLocalOriginals  bool   `json:"purgeLocalOriginals"`
		PurgeRemoteOriginals bool   `json:"purgeRemoteOriginals"`
	}
	if !decodeJSON(w, r, &body) {
		return
	}
	if body.Confirm != "RESET" {
		writeError(w, http.StatusBadRequest, "invalid_confirm", "请输入 RESET 以确认恢复初始状态。")
		return
	}
	ctx := r.Context()
	_, hash, err := s.store.AdminCredentials(ctx)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "internal", "读取账号失败。")
		return
	}
	if !auth.VerifyPassword(hash, body.Password) {
		writeError(w, http.StatusForbidden, "invalid_password", "当前密码不正确。")
		return
	}
	wasStarted := s.stopServices()
	if err := maintenance.Reset(ctx, s.cfg, s.store, maintenance.ResetOptions{
		PurgeLocalOriginals:  body.PurgeLocalOriginals,
		PurgeRemoteOriginals: body.PurgeRemoteOriginals,
	}); err != nil {
		if wasStarted {
			_ = s.restartServices(ctx)
		}
		if errors.Is(err, maintenance.ErrRemotePurge) {
			writeError(w, http.StatusBadGateway, "remote_purge_failed", "远端源文件清理失败："+err.Error())
			return
		}
		slog.Error("factory reset failure", "error", err)
		writeError(w, http.StatusInternalServerError, "reset_failed", "清空数据失败。")
		return
	}
	var restartErr error
	if wasStarted {
		restartErr = s.restartServices(ctx)
	}
	clearAdminCookie(w)
	response := map[string]any{"ok": true}
	if restartErr != nil {
		slog.Error("restart services after reset", "error", restartErr)
		response["warning"] = "数据已清空，但服务重启失败，请重启进程。"
	}
	writeJSON(w, http.StatusOK, response)
}
