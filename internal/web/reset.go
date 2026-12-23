package web

import (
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
	if !s.reauthLimiter.Allow(clientIP(r, s.cfg.TrustProxy)) {
		writeError(w, http.StatusTooManyRequests, "rate_limited", "验证过于频繁，请稍后再试。")
		return
	}
	_, hash, err := s.store.AdminCredentials(ctx)
	if err != nil {
		writeErrorDetail(w, http.StatusInternalServerError, "internal", "读取账号失败。", err.Error())
		return
	}
	if !auth.VerifyPassword(hash, body.Password) {
		writeError(w, http.StatusForbidden, "invalid_password", "当前密码不正确。")
		return
	}
	wasStarted := s.stopServices()
	report, err := maintenance.Reset(ctx, s.cfg, s.store, maintenance.ResetOptions{
		PurgeLocalOriginals:  body.PurgeLocalOriginals,
		PurgeRemoteOriginals: body.PurgeRemoteOriginals,
	})
	if err != nil {
		if wasStarted {
			_ = s.restartServices(ctx)
		}
		slog.Error("factory reset failure", "error", err)
		writeErrorDetail(w, http.StatusInternalServerError, "reset_failed", "清空数据失败。", err.Error())
		return
	}
	var restartErr error
	if wasStarted {
		restartErr = s.restartServices(ctx)
	}
	clearAdminCookie(w)
	response := map[string]any{"ok": true, "remoteDeleted": report.RemoteDeleted, "remoteFailed": report.RemoteFailed}
	if len(report.Warnings) > 0 {
		response["warnings"] = report.Warnings
	}
	if restartErr != nil {
		slog.Error("restart services after reset", "error", restartErr)
		response["warning"] = "数据已清空，但服务重启失败，请重启进程。"
	}
	writeJSON(w, http.StatusOK, response)
}
