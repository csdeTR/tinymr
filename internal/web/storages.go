package web

import (
	"context"
	"errors"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/csdeTR/tinymr/internal/remote"
	"github.com/csdeTR/tinymr/internal/settings"
)

var storageTestTimeout = 8 * time.Second

func (s *Server) acquireStorageTest(key string) bool {
	value, _ := s.storageTests.LoadOrStore(key, &sync.Mutex{})
	return value.(*sync.Mutex).TryLock()
}

func (s *Server) releaseStorageTest(key string) {
	if value, ok := s.storageTests.Load(key); ok {
		value.(*sync.Mutex).Unlock()
	}
}

func mergeStorageSecrets(st settings.Storage, cfg settings.Settings) settings.Storage {
	for _, current := range cfg.Storages {
		if current.ID != st.ID {
			continue
		}
		if st.SecretKey == "" {
			st.SecretKey = current.SecretKey
		}
		if st.Password == "" {
			st.Password = current.Password
		}
		break
	}
	return st
}

type storagePatch struct {
	Name          *string `json:"name"`
	Type          *string `json:"type"`
	Endpoint      *string `json:"endpoint"`
	Bucket        *string `json:"bucket"`
	Region        *string `json:"region"`
	AccessKey     *string `json:"accessKey"`
	SecretKey     *string `json:"secretKey"`
	URL           *string `json:"url"`
	Username      *string `json:"username"`
	Password      *string `json:"password"`
	ClearSecret   bool    `json:"clearSecret"`
	ClearPassword bool    `json:"clearPassword"`
}

func maskStorage(st settings.Storage) settings.Storage {
	if st.SecretKey != "" || st.Password != "" {
		st.SecretSet = true
	}
	st.SecretKey = ""
	st.Password = ""
	return st
}

func trimStorage(st *settings.Storage) {
	st.ID = strings.TrimSpace(st.ID)
	st.Name = strings.TrimSpace(st.Name)
	st.Type = strings.TrimSpace(st.Type)
	st.Endpoint = strings.TrimSpace(st.Endpoint)
	st.Bucket = strings.TrimSpace(st.Bucket)
	st.Region = strings.TrimSpace(st.Region)
	st.AccessKey = strings.TrimSpace(st.AccessKey)
	st.URL = strings.TrimSpace(st.URL)
	st.Username = strings.TrimSpace(st.Username)
}

func validateStorage(st settings.Storage) error {
	next := settings.Default()
	next.Storages = append(next.Storages, st)
	if err := next.Validate(); err != nil {
		return err
	}
	_, err := remote.New(st)
	return err
}

func storageTestMessage(err error) string {
	switch {
	case errors.Is(err, remote.ErrPathNotFound):
		return "连接失败：WebDAV 路径不存在或无法创建目录，请检查 URL 指向的目录。"
	case errors.Is(err, remote.ErrBucketNotFound):
		return "连接失败：Bucket 不存在，请先在对象存储中创建。"
	case errors.Is(err, remote.ErrUnauthorized):
		return "连接失败：认证失败或无权访问该路径。"
	}
	var op *remote.OpError
	if errors.As(err, &op) && (op.Status == http.StatusUnauthorized || op.Status == http.StatusForbidden) {
		return "连接失败：认证失败或无权访问该路径。"
	}
	return "连接失败：" + err.Error()
}

func (s *Server) handleStorages(w http.ResponseWriter, r *http.Request, parts []string) {
	ctx := r.Context()
	cfg, err := settings.Load(ctx, s.store.DB)
	if err != nil {
		writeErrorDetail(w, http.StatusInternalServerError, "internal", "读取设置失败。", err.Error())
		return
	}
	if len(parts) == 1 && parts[0] == "test-draft" {
		s.handleStorageTestDraft(w, r, cfg)
		return
	}
	if len(parts) == 0 {
		switch r.Method {
		case http.MethodGet:
			out := make([]settings.Storage, len(cfg.Storages))
			warnings := make(map[string][]string, len(cfg.Storages))
			for i := range cfg.Storages {
				out[i] = maskStorage(cfg.Storages[i])
				warnings[cfg.Storages[i].ID] = settings.StorageWarnings(cfg.Storages[i])
			}
			writeJSON(w, http.StatusOK, map[string]any{"storages": out, "warnings": warnings})
		case http.MethodPost:
			var added settings.Storage
			if !decodeJSON(w, r, &added) {
				return
			}
			trimStorage(&added)
			added.Builtin = false
			added.SecretSet = false
			if added.Type == "" {
				added.Type = "s3"
			}
			if added.ID == "local" || added.Type == "local" {
				writeError(w, http.StatusBadRequest, "builtin_storage", "本机存储由系统内置。")
				return
			}
			for _, existing := range cfg.Storages {
				if existing.ID == added.ID {
					writeError(w, http.StatusConflict, "storage_exists", "存储 id 已存在。")
					return
				}
			}
			if err := validateStorage(added); err != nil {
				writeErrorDetail(w, http.StatusBadRequest, "storage_config", "存储配置无效。", err.Error())
				return
			}
			cfg.Storages = append(cfg.Storages, added)
			if err := settings.Save(ctx, s.store.DB, cfg); err != nil {
				writeErrorDetail(w, http.StatusBadRequest, "invalid_settings", "存储配置无效。", err.Error())
				return
			}
			writeJSON(w, http.StatusOK, map[string]any{
				"storage":  maskStorage(added),
				"warnings": settings.StorageWarnings(added),
			})
		default:
			methodNotAllowed(w)
		}
		return
	}

	id := parts[0]
	index := -1
	for i := range cfg.Storages {
		if cfg.Storages[i].ID == id {
			index = i
			break
		}
	}
	if index < 0 {
		writeError(w, http.StatusNotFound, "storage_not_found", "存储不存在。")
		return
	}
	target := cfg.Storages[index]

	if len(parts) == 1 {
		switch r.Method {
		case http.MethodPatch:
			if target.Builtin || target.Type == "local" {
				writeError(w, http.StatusBadRequest, "builtin_storage", "本机存储不可修改。")
				return
			}
			var patch storagePatch
			if !decodeJSON(w, r, &patch) {
				return
			}
			if patch.Type != nil {
				nextType := strings.TrimSpace(*patch.Type)
				if nextType == "local" {
					writeError(w, http.StatusBadRequest, "invalid_storage_type", "不能将存储改为本机类型。")
					return
				}
				if nextType != "" && nextType != target.Type {
					tracks, pending, transfers, err := s.storageReferenceCounts(ctx, id)
					if err != nil {
						writeErrorDetail(w, http.StatusInternalServerError, "internal", "读取存储引用失败。", err.Error())
						return
					}
					if tracks+pending+transfers > 0 {
						writeErrorDetail(w, http.StatusConflict, "storage_in_use", "仍有数据引用该存储，不能修改类型。", referenceDetail(tracks, pending, transfers))
						return
					}
				}
				if nextType != "" {
					target.Type = nextType
				}
			}
			if patch.Name != nil {
				target.Name = strings.TrimSpace(*patch.Name)
			}
			if patch.Endpoint != nil {
				target.Endpoint = strings.TrimSpace(*patch.Endpoint)
			}
			if patch.Bucket != nil {
				target.Bucket = strings.TrimSpace(*patch.Bucket)
			}
			if patch.Region != nil {
				target.Region = strings.TrimSpace(*patch.Region)
			}
			if patch.AccessKey != nil {
				target.AccessKey = strings.TrimSpace(*patch.AccessKey)
			}
			if patch.SecretKey != nil && *patch.SecretKey != "" {
				target.SecretKey = *patch.SecretKey
			}
			if patch.URL != nil {
				target.URL = strings.TrimSpace(*patch.URL)
			}
			if patch.Username != nil {
				target.Username = strings.TrimSpace(*patch.Username)
			}
			if patch.Password != nil && *patch.Password != "" {
				target.Password = *patch.Password
			}
			if patch.ClearSecret {
				target.SecretKey = ""
			}
			if patch.ClearPassword {
				target.Password = ""
			}
			if err := validateStorage(target); err != nil {
				writeErrorDetail(w, http.StatusBadRequest, "storage_config", "存储配置无效。", err.Error())
				return
			}
			cfg.Storages[index] = target
			if err := settings.Save(ctx, s.store.DB, cfg); err != nil {
				writeErrorDetail(w, http.StatusBadRequest, "invalid_settings", "存储配置无效。", err.Error())
				return
			}
			writeJSON(w, http.StatusOK, map[string]any{
				"storage":  maskStorage(target),
				"warnings": settings.StorageWarnings(target),
			})
		case http.MethodDelete:
			if target.Builtin || target.Type == "local" {
				writeError(w, http.StatusBadRequest, "builtin_storage", "本机存储不可删除。")
				return
			}
			mode := r.URL.Query().Get("mode")
			targetID := strings.TrimSpace(r.URL.Query().Get("target"))
			purged := 0
			if mode == "purge" {
				count, failures, err := s.transcode.PurgeOriginalStorage(ctx, id)
				if err != nil {
					writeErrorDetail(w, http.StatusBadGateway, "storage_purge_failed", "清空原始文件失败。", err.Error())
					return
				}
				if len(failures) > 0 {
					writeErrorDetail(w, http.StatusBadGateway, "storage_purge_failed", "部分原始文件删除失败，存储配置已保留。", strings.Join(failures, "；"))
					return
				}
				purged = count
			}
			if mode == "migrate" {
				if targetID == "" || targetID == id {
					writeError(w, http.StatusBadRequest, "invalid_target", "请选择不同的目标存储。")
					return
				}
				destination := false
				for _, storage := range cfg.Storages {
					if storage.ID == targetID {
						destination = true
						break
					}
				}
				if !destination {
					writeError(w, http.StatusBadRequest, "invalid_target", "目标存储不存在。")
					return
				}
				result, err := s.transfers.EnqueueMoveAll(ctx, id, targetID)
				if err != nil {
					writeErrorDetail(w, http.StatusBadGateway, "storage_migrate_failed", "迁移入队失败。", err.Error())
					return
				}
				if result.Queued > 0 {
					if err := s.transfers.RetireStorage(ctx, id, targetID); err != nil {
						writeErrorDetail(w, http.StatusInternalServerError, "internal", "记录待删除存储失败。", err.Error())
						return
					}
					writeJSON(w, http.StatusOK, map[string]any{"queued": result.Queued, "skipped": result.Skipped, "retiring": true})
					return
				}
			}
			tracks, pending, transfers, err := s.storageReferenceCounts(ctx, id)
			if err != nil {
				writeErrorDetail(w, http.StatusInternalServerError, "internal", "读取存储引用失败。", err.Error())
				return
			}
			if tracks+pending+transfers > 0 {
				writeErrorDetail(w, http.StatusConflict, "storage_in_use", "仍有数据引用该存储，不能删除。", referenceDetail(tracks, pending, transfers))
				return
			}
			cfg.Storages = append(cfg.Storages[:index], cfg.Storages[index+1:]...)
			if cfg.KeepOriginalStorage == id {
				cfg.KeepOriginalStorage = "local"
			}
			if err := settings.Save(ctx, s.store.DB, cfg); err != nil {
				writeError(w, http.StatusBadRequest, "invalid_settings", "存储配置无效。")
				return
			}
			writeJSON(w, http.StatusOK, map[string]any{"ok": true, "retiring": false, "removed": purged})
		default:
			methodNotAllowed(w)
		}
		return
	}

	action := parts[1]
	if action == "sources" {
		if len(parts) != 2 || r.Method != http.MethodGet {
			methodNotAllowed(w)
			return
		}
		items, err := s.listStorageSources(ctx, id)
		if err != nil {
			writeErrorDetail(w, http.StatusInternalServerError, "internal", "读取原始文件列表失败。", err.Error())
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"items": items})
		return
	}
	if target.Type == "local" {
		writeError(w, http.StatusBadRequest, "local_storage", "本机存储无需远端连接。")
		return
	}
	client, err := remote.New(target)
	if err != nil {
		writeError(w, http.StatusBadRequest, "storage_config", "存储配置无效。")
		return
	}
	switch action {
	case "test":
		if len(parts) != 2 || r.Method != http.MethodPost {
			methodNotAllowed(w)
			return
		}
		lockKey := "saved:" + target.ID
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
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "warnings": settings.StorageWarnings(target)})
	case "transfers":
		if len(parts) == 2 && r.Method == http.MethodGet {
			summary, err := s.transfers.Status(ctx, target.ID)
			if err != nil {
				writeErrorDetail(w, http.StatusInternalServerError, "internal", "读取传输状态失败。", err.Error())
				return
			}
			writeJSON(w, http.StatusOK, map[string]any{
				"summary": map[string]int{"pending": summary.Pending, "running": summary.Running, "failed": summary.Failed, "done": summary.Done},
				"items":   summary.Items,
			})
			return
		}
		if len(parts) == 3 && r.Method == http.MethodPost {
			switch parts[2] {
			case "retry":
				count, err := s.transfers.RetryFailed(ctx, target.ID)
				if err != nil {
					writeErrorDetail(w, http.StatusInternalServerError, "internal", "重试传输失败。", err.Error())
					return
				}
				writeJSON(w, http.StatusOK, map[string]any{"queued": count})
				return
			case "clear-failed":
				count, err := s.transfers.ClearFailed(ctx, target.ID)
				if err != nil {
					writeErrorDetail(w, http.StatusInternalServerError, "internal", "清除失败记录失败。", err.Error())
					return
				}
				writeJSON(w, http.StatusOK, map[string]any{"removed": count})
				return
			}
		}
		writeError(w, http.StatusNotFound, "not_found", "接口不存在。")
	case "list":
		if len(parts) != 2 || r.Method != http.MethodGet {
			methodNotAllowed(w)
			return
		}
		listCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
		defer cancel()
		objects, err := client.List(listCtx, "originals/")
		if err != nil {
			writeError(w, http.StatusBadGateway, "storage_list_failed", "读取远端列表失败："+err.Error())
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"objects": objects})
	default:
		writeError(w, http.StatusNotFound, "not_found", "接口不存在。")
	}
}

func (s *Server) handleTransfers(w http.ResponseWriter, r *http.Request, parts []string) {
	ctx := r.Context()
	if len(parts) == 0 {
		if r.Method != http.MethodGet {
			methodNotAllowed(w)
			return
		}
		summary, err := s.transfers.StatusAll(ctx)
		if err != nil {
			writeErrorDetail(w, http.StatusInternalServerError, "internal", "读取传输状态失败。", err.Error())
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{
			"summary": map[string]int{"pending": summary.Pending, "running": summary.Running, "failed": summary.Failed, "done": summary.Done},
			"items":   summary.Items,
			"paused":  !s.transfers.Running(),
		})
		return
	}
	if len(parts) != 1 || r.Method != http.MethodPost {
		methodNotAllowed(w)
		return
	}
	switch parts[0] {
	case "pause":
		s.transfers.Stop()
		writeJSON(w, http.StatusOK, map[string]any{"paused": true})
	case "resume":
		s.lifecycleMu.Lock()
		root := s.rootCtx
		s.lifecycleMu.Unlock()
		if root == nil {
			root = context.Background()
		}
		if err := s.transfers.Start(root); err != nil {
			writeErrorDetail(w, http.StatusInternalServerError, "internal", "恢复传输失败。", err.Error())
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"paused": false})
	case "remove":
		var body struct {
			IDs []int64 `json:"ids"`
		}
		if !decodeJSON(w, r, &body) {
			return
		}
		if len(body.IDs) == 0 {
			writeError(w, http.StatusBadRequest, "empty_ids", "请选择要移除的传输条目。")
			return
		}
		removed, err := s.transfers.Remove(ctx, body.IDs)
		if err != nil {
			writeErrorDetail(w, http.StatusInternalServerError, "internal", "移除传输条目失败。", err.Error())
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"removed": removed})
	case "retry":
		count, err := s.transfers.RetryAllFailed(ctx)
		if err != nil {
			writeErrorDetail(w, http.StatusInternalServerError, "internal", "重试传输失败。", err.Error())
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"queued": count})
	case "clear-failed":
		count, err := s.transfers.ClearAllFailed(ctx)
		if err != nil {
			writeErrorDetail(w, http.StatusInternalServerError, "internal", "清除失败记录失败。", err.Error())
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"removed": count})
	case "clear-done":
		count, err := s.transfers.ClearAllDone(ctx)
		if err != nil {
			writeErrorDetail(w, http.StatusInternalServerError, "internal", "清除已完成记录失败。", err.Error())
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"removed": count})
	default:
		writeError(w, http.StatusNotFound, "not_found", "接口不存在。")
	}
}

func (s *Server) handleStorageTestDraft(w http.ResponseWriter, r *http.Request, cfg settings.Settings) {
	if r.Method != http.MethodPost {
		methodNotAllowed(w)
		return
	}
	var body struct {
		Storage settings.Storage `json:"storage"`
	}
	if !decodeJSON(w, r, &body) {
		return
	}
	storage := mergeStorageSecrets(body.Storage, cfg)
	trimStorage(&storage)
	storage.Builtin = false
	if storage.Type == "local" || storage.ID == "local" {
		writeJSON(w, http.StatusOK, map[string]any{"ok": true})
		return
	}
	lockKey := "draft:" + storage.ID
	if storage.ID == "" {
		lockKey = "draft:" + storage.Type + ":" + storage.Endpoint + ":" + storage.Bucket + ":" + storage.URL
	}
	if !s.acquireStorageTest(lockKey) {
		writeError(w, http.StatusTooManyRequests, "test_in_progress", "该存储正在测试连接，请稍候。")
		return
	}
	defer s.releaseStorageTest(lockKey)
	client, err := remote.New(storage)
	if err != nil {
		writeErrorDetail(w, http.StatusBadRequest, "storage_config", "存储配置无效。", err.Error())
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), storageTestTimeout)
	defer cancel()
	if err := client.Test(ctx); err != nil {
		writeError(w, http.StatusBadGateway, "storage_test_failed", storageTestMessage(err))
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "warnings": settings.StorageWarnings(storage)})
}

type storageSource struct {
	TrackID      string `json:"trackId"`
	Title        string `json:"title"`
	Artist       string `json:"artist"`
	OriginalName string `json:"originalName"`
	Key          string `json:"key"`
	SizeBytes    int64  `json:"sizeBytes"`
	RemoteState  string `json:"remoteState"`
}

func (s *Server) listStorageSources(ctx context.Context, id string) ([]storageSource, error) {
	rows, err := s.store.DB.QueryContext(ctx, `SELECT id, title, artist, original_name, original_key,
		original_size_bytes, remote_state FROM tracks
		WHERE original_kept = 1 AND original_storage = ? ORDER BY title, id`, id)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var items []storageSource
	for rows.Next() {
		var item storageSource
		if err := rows.Scan(&item.TrackID, &item.Title, &item.Artist, &item.OriginalName, &item.Key,
			&item.SizeBytes, &item.RemoteState); err != nil {
			return nil, err
		}
		items = append(items, item)
	}
	return items, rows.Err()
}

func (s *Server) storageReferenceCounts(ctx context.Context, id string) (int, int, int, error) {
	var tracks, pending, transfers int
	if err := s.store.DB.QueryRowContext(ctx, `SELECT COUNT(*) FROM tracks WHERE original_storage = ? AND original_kept = 1`, id).Scan(&tracks); err != nil {
		return 0, 0, 0, err
	}
	if err := s.store.DB.QueryRowContext(ctx, `SELECT COUNT(*) FROM pending_remote_deletes WHERE storage_id = ?`, id).Scan(&pending); err != nil {
		return 0, 0, 0, err
	}
	if err := s.store.DB.QueryRowContext(ctx, `SELECT COUNT(*) FROM original_transfers
		WHERE (target_storage = ? OR source_storage = ?) AND state IN ('pending', 'running', 'failed')`, id, id).Scan(&transfers); err != nil {
		return 0, 0, 0, err
	}
	return tracks, pending, transfers, nil
}

func referenceDetail(tracks, pending, transfers int) string {
	return "曲目原始文件 " + strconv.Itoa(tracks) + " 条，待清理记录 " + strconv.Itoa(pending) + " 条，传输任务 " + strconv.Itoa(transfers) + " 条。"
}
