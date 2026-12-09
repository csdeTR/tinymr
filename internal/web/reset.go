package web

import (
	"context"
	"database/sql"
	"errors"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"time"

	"github.com/csdeTR/tinymr/internal/auth"
	"github.com/csdeTR/tinymr/internal/catalog"
	"github.com/csdeTR/tinymr/internal/remote"
	"github.com/csdeTR/tinymr/internal/settings"
)

type resetMove struct {
	from string
	to   string
}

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
	cfg, err := settings.Load(ctx, s.store.DB)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "internal", "读取设置失败。")
		return
	}
	wasStarted := s.stopServices()
	if body.PurgeRemoteOriginals {
		if err := purgeRemoteOriginals(ctx, cfg); err != nil {
			if wasStarted {
				_ = s.restartServices(ctx)
			}
			writeError(w, http.StatusBadGateway, "remote_purge_failed", "远端原件清理失败："+err.Error())
			return
		}
	}
	trashRoot, moved, err := s.stageResetFiles(body.PurgeLocalOriginals)
	if err != nil {
		restoreResetFiles(moved)
		if wasStarted {
			_ = s.restartServices(ctx)
		}
		writeError(w, http.StatusInternalServerError, "reset_failed", "清理本地文件失败。")
		return
	}
	if err := s.clearDatabase(ctx); err != nil {
		restoreResetFiles(moved)
		_ = os.RemoveAll(trashRoot)
		if wasStarted {
			_ = s.restartServices(ctx)
		}
		slog.Error("factory reset database failure", "error", err)
		writeError(w, http.StatusInternalServerError, "reset_failed", "清空数据库失败。")
		return
	}
	_ = os.RemoveAll(trashRoot)
	for _, name := range []string{"library", "incoming", "tmp", "assets", "originals"} {
		_ = os.MkdirAll(filepath.Join(s.cfg.DataDir, name), 0o755)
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

func purgeRemoteOriginals(ctx context.Context, cfg settings.Settings) error {
	for _, storage := range cfg.Storages {
		if storage.Type == "local" {
			continue
		}
		client, err := remote.New(storage)
		if err != nil {
			return err
		}
		objects, err := client.List(ctx, "originals/")
		if err != nil {
			return err
		}
		for _, object := range objects {
			if err := client.Delete(ctx, object.Key); err != nil {
				return err
			}
		}
	}
	return nil
}

func (s *Server) stageResetFiles(purgeLocal bool) (string, []resetMove, error) {
	trashRoot := filepath.Join(s.cfg.DataDir, ".reset-trash-"+catalog.NewID()[:8])
	if err := os.MkdirAll(trashRoot, 0o755); err != nil {
		return "", nil, err
	}
	names := []string{"library", "incoming", "assets", "tmp"}
	if purgeLocal {
		names = append(names, "originals")
	}
	var moved []resetMove
	for _, name := range names {
		from := filepath.Join(s.cfg.DataDir, name)
		if _, err := os.Lstat(from); errors.Is(err, os.ErrNotExist) {
			continue
		} else if err != nil {
			restoreResetFiles(moved)
			_ = os.RemoveAll(trashRoot)
			return "", nil, err
		}
		to := filepath.Join(trashRoot, name)
		if err := os.Rename(from, to); err != nil {
			restoreResetFiles(moved)
			_ = os.RemoveAll(trashRoot)
			return "", nil, err
		}
		moved = append(moved, resetMove{from: from, to: to})
	}
	return trashRoot, moved, nil
}

func restoreResetFiles(moved []resetMove) {
	for i := len(moved) - 1; i >= 0; i-- {
		_ = os.Rename(moved[i].to, moved[i].from)
	}
}

func (s *Server) clearDatabase(ctx context.Context) error {
	tx, err := s.store.DB.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	for _, statement := range []string{
		`DELETE FROM playlist_items`,
		`DELETE FROM playlists`,
		`DELETE FROM queue_items`,
		`DELETE FROM history`,
		`DELETE FROM import_jobs`,
		`DELETE FROM originals_staging`,
		`DELETE FROM tracks`,
		`DELETE FROM sessions`,
		`DELETE FROM playhead`,
		`DELETE FROM settings`,
	} {
		if _, err := tx.ExecContext(ctx, statement); err != nil {
			return err
		}
	}
	if err := deleteAllDirs(ctx, tx); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO playhead (id, updated_at) VALUES (1, ?)`, time.Now().UnixMilli()); err != nil {
		return err
	}
	return tx.Commit()
}

func deleteAllDirs(ctx context.Context, tx *sql.Tx) error {
	for {
		res, err := tx.ExecContext(ctx, `DELETE FROM dirs WHERE id NOT IN (SELECT parent_id FROM dirs WHERE parent_id IS NOT NULL)`)
		if err != nil {
			return err
		}
		affected, _ := res.RowsAffected()
		if affected == 0 {
			return nil
		}
	}
}
