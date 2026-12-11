package web

import (
	"net/http"
	"os"
	"path/filepath"

	"github.com/csdeTR/tinymr/internal/remote"
	"github.com/csdeTR/tinymr/internal/settings"
)

type storagePatch struct {
	Name      *string `json:"name"`
	Type      *string `json:"type"`
	Endpoint  *string `json:"endpoint"`
	Bucket    *string `json:"bucket"`
	Region    *string `json:"region"`
	AccessKey *string `json:"accessKey"`
	SecretKey *string `json:"secretKey"`
	URL       *string `json:"url"`
	Username  *string `json:"username"`
	Password  *string `json:"password"`
}

func maskStorage(st settings.Storage) settings.Storage {
	if st.SecretKey != "" || st.Password != "" {
		st.SecretSet = true
	}
	st.SecretKey = ""
	st.Password = ""
	return st
}

func (s *Server) handleStorages(w http.ResponseWriter, r *http.Request, parts []string) {
	ctx := r.Context()
	cfg, err := settings.Load(ctx, s.store.DB)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "internal", "读取设置失败。")
		return
	}
	if len(parts) == 0 {
		switch r.Method {
		case http.MethodGet:
			out := make([]settings.Storage, len(cfg.Storages))
			for i := range cfg.Storages {
				out[i] = maskStorage(cfg.Storages[i])
			}
			writeJSON(w, http.StatusOK, map[string]any{"storages": out})
		case http.MethodPost:
			var added settings.Storage
			if !decodeJSON(w, r, &added) {
				return
			}
			if added.Type == "" {
				added.Type = "s3"
			}
			for _, existing := range cfg.Storages {
				if existing.ID == added.ID {
					writeError(w, http.StatusConflict, "storage_exists", "存储 id 已存在。")
					return
				}
			}
			cfg.Storages = append(cfg.Storages, added)
			if err := settings.Save(ctx, s.store.DB, cfg); err != nil {
				writeError(w, http.StatusBadRequest, "invalid_settings", "存储配置无效。")
				return
			}
			writeJSON(w, http.StatusOK, map[string]any{"storage": maskStorage(added)})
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
			if patch.Name != nil {
				target.Name = *patch.Name
			}
			if patch.Type != nil && *patch.Type != "" {
				target.Type = *patch.Type
			}
			if patch.Endpoint != nil {
				target.Endpoint = *patch.Endpoint
			}
			if patch.Bucket != nil {
				target.Bucket = *patch.Bucket
			}
			if patch.Region != nil {
				target.Region = *patch.Region
			}
			if patch.AccessKey != nil {
				target.AccessKey = *patch.AccessKey
			}
			if patch.SecretKey != nil && *patch.SecretKey != "" {
				target.SecretKey = *patch.SecretKey
			}
			if patch.URL != nil {
				target.URL = *patch.URL
			}
			if patch.Username != nil {
				target.Username = *patch.Username
			}
			if patch.Password != nil && *patch.Password != "" {
				target.Password = *patch.Password
			}
			cfg.Storages[index] = target
			if err := settings.Save(ctx, s.store.DB, cfg); err != nil {
				writeError(w, http.StatusBadRequest, "invalid_settings", "存储配置无效。")
				return
			}
			writeJSON(w, http.StatusOK, map[string]any{"storage": maskStorage(target)})
		case http.MethodDelete:
			if target.Builtin || target.Type == "local" {
				writeError(w, http.StatusBadRequest, "builtin_storage", "本机存储不可删除。")
				return
			}
			var references int
			if err := s.store.DB.QueryRowContext(ctx, `SELECT COUNT(*) FROM tracks WHERE original_storage = ? AND original_kept = 1`, id).Scan(&references); err != nil {
				writeError(w, http.StatusInternalServerError, "internal", "读取源文件引用失败。")
				return
			}
			if references > 0 {
				writeError(w, http.StatusConflict, "storage_in_use", "仍有音频源文件存放在该存储中，请先迁移或移除源文件。")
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
			writeJSON(w, http.StatusOK, map[string]any{"ok": true})
		default:
			methodNotAllowed(w)
		}
		return
	}

	if len(parts) != 2 {
		writeError(w, http.StatusNotFound, "not_found", "接口不存在。")
		return
	}
	action := parts[1]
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
		if r.Method != http.MethodPost {
			methodNotAllowed(w)
			return
		}
		if err := client.Test(ctx); err != nil {
			writeError(w, http.StatusBadGateway, "storage_test_failed", "连接失败："+err.Error())
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"ok": true})
	case "sync":
		if r.Method != http.MethodPost {
			methodNotAllowed(w)
			return
		}
		synced, failed := s.syncOriginals(r, client)
		writeJSON(w, http.StatusOK, map[string]any{"synced": synced, "failed": failed})
	case "list":
		if r.Method != http.MethodGet {
			methodNotAllowed(w)
			return
		}
		objects, err := client.List(ctx, "originals/")
		if err != nil {
			writeError(w, http.StatusBadGateway, "storage_list_failed", "读取远端列表失败："+err.Error())
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"objects": objects})
	default:
		writeError(w, http.StatusNotFound, "not_found", "接口不存在。")
	}
}

func (s *Server) syncOriginals(r *http.Request, client remote.Client) (int, int) {
	ctx := r.Context()
	tracks, _, err := s.catalog.Tracks(ctx, nil, "", 0, 0)
	if err != nil {
		return 0, 0
	}
	synced, failed := 0, 0
	for _, track := range tracks {
		if !track.OriginalKept || track.OriginalPath == "" {
			continue
		}
		file, err := os.Open(track.OriginalPath)
		if err != nil {
			failed++
			continue
		}
		info, err := file.Stat()
		if err != nil {
			file.Close()
			failed++
			continue
		}
		key := "originals/" + track.ID + "/" + filepath.Base(track.OriginalPath)
		err = client.Put(ctx, key, file, info.Size(), contentTypeFor(key))
		file.Close()
		if err != nil {
			failed++
			continue
		}
		if err := s.catalog.SetRemoteSynced(ctx, track.ID, true); err == nil {
			_ = s.catalog.SetRemoteState(ctx, track.ID, "done", "")
			synced++
		} else {
			failed++
		}
	}
	return synced, failed
}
