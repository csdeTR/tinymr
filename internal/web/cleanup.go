package web

import (
	"context"
	"database/sql"
	"errors"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/csdeTR/tinymr/internal/remote"
	"github.com/csdeTR/tinymr/internal/settings"
)

func (s *Server) handleStorageCleanup(w http.ResponseWriter, r *http.Request, parts []string) {
	ctx := r.Context()
	if len(parts) == 0 {
		if r.Method != http.MethodGet {
			methodNotAllowed(w)
			return
		}
		items, err := s.library.PendingRemoteDeletes(ctx)
		if err != nil {
			writeError(w, http.StatusInternalServerError, "internal", "读取待清理记录失败。")
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"items": items})
		return
	}
	id, err := strconv.ParseInt(parts[0], 10, 64)
	if err != nil || id <= 0 {
		writeError(w, http.StatusBadRequest, "invalid_id", "记录编号无效。")
		return
	}
	item, err := s.library.PendingRemoteDelete(ctx, id)
	if errors.Is(err, sql.ErrNoRows) {
		writeError(w, http.StatusNotFound, "not_found", "待清理记录不存在。")
		return
	}
	if err != nil {
		writeError(w, http.StatusInternalServerError, "internal", "读取待清理记录失败。")
		return
	}
	if len(parts) == 1 {
		if r.Method != http.MethodDelete {
			methodNotAllowed(w)
			return
		}
		if err := s.library.DeletePendingRemoteDelete(ctx, id); err != nil {
			writeError(w, http.StatusInternalServerError, "internal", "移除清理记录失败。")
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"ok": true})
		return
	}
	if len(parts) != 2 || parts[1] != "retry" || r.Method != http.MethodPost {
		writeError(w, http.StatusNotFound, "not_found", "接口不存在。")
		return
	}
	cfg, err := settings.Load(ctx, s.store.DB)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "internal", "读取存储设置失败。")
		return
	}
	var storage settings.Storage
	found := false
	for _, candidate := range cfg.Storages {
		if candidate.ID == item.StorageID && candidate.Type != "local" {
			storage = candidate
			found = true
			break
		}
	}
	if !found {
		message := "源文件存储 " + item.StorageID + " 不存在"
		_ = s.library.UpdatePendingRemoteDelete(ctx, id, message)
		writeError(w, http.StatusConflict, "storage_missing", message)
		return
	}
	client, err := remote.New(storage)
	if err != nil {
		message := "存储配置无效：" + err.Error()
		_ = s.library.UpdatePendingRemoteDelete(ctx, id, message)
		writeError(w, http.StatusBadRequest, "storage_config", message)
		return
	}
	key := strings.TrimSpace(item.ObjectKey)
	if key == "" {
		key = "originals/" + item.TrackID + "/"
	}
	opCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
	err = deleteCleanupObject(opCtx, client, key)
	cancel()
	if err != nil {
		_ = s.library.UpdatePendingRemoteDelete(ctx, id, err.Error())
		writeError(w, http.StatusBadGateway, "remote_delete_failed", "远端文件删除失败："+err.Error())
		return
	}
	if err := s.library.DeletePendingRemoteDelete(ctx, id); err != nil {
		writeError(w, http.StatusInternalServerError, "internal", "移除清理记录失败。")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func deleteCleanupObject(ctx context.Context, client remote.Client, key string) error {
	if !strings.HasSuffix(key, "/") {
		return client.Delete(ctx, key)
	}
	objects, err := client.List(ctx, key)
	if err != nil {
		return err
	}
	for _, object := range objects {
		if err := client.Delete(ctx, object.Key); err != nil {
			return err
		}
	}
	return nil
}
