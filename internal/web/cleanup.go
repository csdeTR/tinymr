package web

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/csdeTR/tinymr/internal/library"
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
			writeErrorDetail(w, http.StatusInternalServerError, "internal", "读取待清理记录失败。", err.Error())
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"items": items})
		return
	}
	if len(parts) == 1 && (parts[0] == "retry" || parts[0] == "remove") {
		if r.Method != http.MethodPost {
			methodNotAllowed(w)
			return
		}
		var body struct {
			IDs []int64 `json:"ids"`
		}
		if !decodeJSON(w, r, &body) {
			return
		}
		if parts[0] == "remove" {
			removed := 0
			for _, id := range body.IDs {
				if err := s.library.DeletePendingRemoteDelete(ctx, id); err == nil {
					removed++
				}
			}
			writeJSON(w, http.StatusOK, map[string]any{"removed": removed})
			return
		}
		items, err := s.library.PendingRemoteDeletes(ctx)
		if err != nil {
			writeErrorDetail(w, http.StatusInternalServerError, "internal", "读取待清理记录失败。", err.Error())
			return
		}
		selected := make(map[int64]bool, len(body.IDs))
		for _, id := range body.IDs {
			selected[id] = true
		}
		done, failed := 0, 0
		for _, item := range items {
			if len(selected) > 0 && !selected[item.ID] {
				continue
			}
			if err := s.retryCleanupItem(ctx, item); err != nil {
				failed++
				continue
			}
			done++
		}
		writeJSON(w, http.StatusOK, map[string]any{"done": done, "failed": failed})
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
		writeErrorDetail(w, http.StatusInternalServerError, "internal", "读取待清理记录失败。", err.Error())
		return
	}
	if len(parts) == 1 {
		if r.Method != http.MethodDelete {
			methodNotAllowed(w)
			return
		}
		if err := s.library.DeletePendingRemoteDelete(ctx, id); err != nil {
			writeErrorDetail(w, http.StatusInternalServerError, "internal", "移除清理记录失败。", err.Error())
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"ok": true})
		return
	}
	if len(parts) != 2 || parts[1] != "retry" || r.Method != http.MethodPost {
		writeError(w, http.StatusNotFound, "not_found", "接口不存在。")
		return
	}
	if err := s.retryCleanupItem(ctx, item); err != nil {
		if errors.Is(err, errCleanupStorageMissing) || errors.Is(err, errCleanupStorageConfig) {
			writeError(w, http.StatusConflict, "storage_missing", err.Error())
			return
		}
		writeError(w, http.StatusBadGateway, "remote_delete_failed", "远端文件删除失败："+err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

var (
	errCleanupStorageMissing = errors.New("storage missing")
	errCleanupStorageConfig  = errors.New("storage config")
)

func (s *Server) retryCleanupItem(ctx context.Context, item library.PendingRemoteDelete) error {
	cfg, err := settings.Load(ctx, s.store.DB)
	if err != nil {
		return err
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
		message := "原始文件存储 " + item.StorageID + " 不存在"
		_ = s.library.UpdatePendingRemoteDelete(ctx, item.ID, message)
		return fmt.Errorf("%w: %s", errCleanupStorageMissing, message)
	}
	client, err := remote.New(storage)
	if err != nil {
		message := "存储配置无效：" + err.Error()
		_ = s.library.UpdatePendingRemoteDelete(ctx, item.ID, message)
		return fmt.Errorf("%w: %s", errCleanupStorageConfig, message)
	}
	key := strings.TrimSpace(item.ObjectKey)
	if key == "" {
		key = "originals/" + item.TrackID + "/"
	}
	opCtx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	err = deleteCleanupObject(opCtx, client, key)
	cancel()
	if errors.Is(err, remote.ErrNotFound) {
		err = nil
	}
	if err != nil {
		_ = s.library.UpdatePendingRemoteDelete(ctx, item.ID, err.Error())
		return err
	}
	return s.library.DeletePendingRemoteDelete(ctx, item.ID)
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
