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

var ErrRemotePurge = errors.New("remote purge failed")

type ResetOptions struct {
	PurgeLocalOriginals  bool
	PurgeRemoteOriginals bool
}

type resetMove struct {
	from string
	to   string
}

func Reset(ctx context.Context, cfg config.Config, st *store.Store, opts ResetOptions) error {
	settingsValue, err := settings.Load(ctx, st.DB)
	if err != nil {
		return fmt.Errorf("load settings: %w", err)
	}
	if opts.PurgeRemoteOriginals {
		if err := purgeRemoteOriginals(ctx, settingsValue); err != nil {
			return fmt.Errorf("%w: %v", ErrRemotePurge, err)
		}
	}
	trashRoot, moved, err := stageResetFiles(cfg.DataDir, opts.PurgeLocalOriginals)
	if err != nil {
		return err
	}
	if err := clearDatabase(ctx, st.DB); err != nil {
		restoreResetFiles(moved)
		_ = os.RemoveAll(trashRoot)
		return err
	}
	_ = os.RemoveAll(trashRoot)
	for _, name := range []string{"library", "incoming", "tmp", "assets", "originals"} {
		if err := os.MkdirAll(filepath.Join(cfg.DataDir, name), 0o755); err != nil {
			return err
		}
	}
	return nil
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
