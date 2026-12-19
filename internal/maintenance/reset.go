package maintenance

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"github.com/csdeTR/tinymr/internal/catalog"
	"github.com/csdeTR/tinymr/internal/config"
	"github.com/csdeTR/tinymr/internal/remote"
	"github.com/csdeTR/tinymr/internal/settings"
	"github.com/csdeTR/tinymr/internal/store"
)

type ResetOptions struct {
	PurgeLocalOriginals  bool
	PurgeRemoteOriginals bool
}

type ResetReport struct {
	Warnings      []string `json:"warnings,omitempty"`
	RemoteDeleted int      `json:"remoteDeleted"`
	RemoteFailed  int      `json:"remoteFailed"`
}

type resetMove struct {
	from string
	to   string
}

type resetRemoteSnapshot struct {
	storage settings.Storage
	client  remote.Client
	objects []remote.Object
}

func Reset(ctx context.Context, cfg config.Config, st *store.Store, opts ResetOptions) (ResetReport, error) {
	var report ResetReport
	settingsValue, err := settings.Load(ctx, st.DB)
	if err != nil {
		return report, fmt.Errorf("load settings: %w", err)
	}
	var snapshots []resetRemoteSnapshot
	if opts.PurgeRemoteOriginals {
		snapshots, report.Warnings = snapshotRemoteOriginals(ctx, settingsValue)
		if err := ctx.Err(); err != nil {
			return report, err
		}
	}
	trashRoot, moved, err := stageResetFiles(cfg.DataDir, opts.PurgeLocalOriginals)
	if err != nil {
		return report, err
	}
	if err := clearDatabase(ctx, st.DB); err != nil {
		restoreResetFiles(moved)
		_ = os.RemoveAll(trashRoot)
		return report, err
	}
	_ = os.RemoveAll(trashRoot)
	if len(snapshots) > 0 {
		deleteCtx := context.WithoutCancel(ctx)
		for _, snapshot := range snapshots {
			for _, object := range snapshot.objects {
				opCtx, cancel := context.WithTimeout(deleteCtx, 30*time.Second)
				err := snapshot.client.Delete(opCtx, object.Key)
				cancel()
				if err != nil && !errors.Is(err, remote.ErrNotFound) {
					report.RemoteFailed++
					report.Warnings = append(report.Warnings, fmt.Sprintf("存储 %s 删除 %s 失败：%v", snapshot.storage.ID, object.Key, err))
					continue
				}
				report.RemoteDeleted++
			}
		}
	}
	for _, name := range []string{"library", "incoming", "tmp", "assets", "originals"} {
		if err := os.MkdirAll(filepath.Join(cfg.DataDir, name), 0o755); err != nil {
			return report, err
		}
	}
	return report, nil
}

func snapshotRemoteOriginals(ctx context.Context, cfg settings.Settings) ([]resetRemoteSnapshot, []string) {
	var snapshots []resetRemoteSnapshot
	var warnings []string
	for _, storage := range cfg.Storages {
		if storage.Type == "local" {
			continue
		}
		client, err := remote.New(storage)
		if err != nil {
			warnings = append(warnings, fmt.Sprintf("存储 %s 配置无效：%v", storage.ID, err))
			continue
		}
		listCtx, cancel := context.WithTimeout(ctx, 60*time.Second)
		objects, err := client.List(listCtx, "originals/")
		cancel()
		if err != nil {
			warnings = append(warnings, fmt.Sprintf("存储 %s 列表失败：%v", storage.ID, err))
			continue
		}
		snapshots = append(snapshots, resetRemoteSnapshot{storage: storage, client: client, objects: objects})
	}
	return snapshots, warnings
}

func stageResetFiles(dataDir string, purgeLocal bool) (string, []resetMove, error) {
	trashRoot := filepath.Join(dataDir, ".reset-trash-"+catalog.NewID()[:8])
	if err := os.MkdirAll(trashRoot, 0o755); err != nil {
		return "", nil, err
	}
	names := []string{"library", "incoming", "assets", "tmp"}
	if purgeLocal {
		names = append(names, "originals")
	}
	var moved []resetMove
	for _, name := range names {
		from := filepath.Join(dataDir, name)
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

func clearDatabase(ctx context.Context, db *sql.DB) error {
	tx, err := db.BeginTx(ctx, nil)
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
		`DELETE FROM original_transfers`,
		`DELETE FROM upload_sessions`,
		`DELETE FROM pending_remote_deletes`,
		`DELETE FROM storage_retirements`,
		`DELETE FROM playhead`,
		`DELETE FROM tracks`,
		`DELETE FROM sessions`,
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
