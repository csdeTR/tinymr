package library

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/csdeTR/tinymr/internal/store"
)

const (
	fsJobMoveTracks = "move_tracks"
	fsJobMoveDir    = "move_dir"
	fsJobMergeDir   = "merge_dir"
)

type fsJobTrack struct {
	ID    string `json:"id"`
	From  string `json:"from"`
	To    string `json:"to"`
	ToRel string `json:"toRel"`
}

type fsJobDir struct {
	ID       int64  `json:"id"`
	From     string `json:"from"`
	To       string `json:"to"`
	NewName  string `json:"newName"`
	ParentID *int64 `json:"parentId,omitempty"`
}

type fsJobPayload struct {
	Tracks []fsJobTrack `json:"tracks,omitempty"`
	Dirs   []fsJobDir   `json:"dirs,omitempty"`
}

func (m *Manager) createMoveJob(ctx context.Context, kind string, payload fsJobPayload) (int64, error) {
	data, err := json.Marshal(payload)
	if err != nil {
		return 0, err
	}
	return m.store.CreateFSJob(ctx, kind, "prepared", string(data))
}

func (m *Manager) finishMoveJob(ctx context.Context, id int64) {
	if id == 0 {
		return
	}
	if err := m.store.DeleteFSJob(context.WithoutCancel(ctx), id); err != nil {
		slog.Warn("delete fs job", "id", id, "error", err)
	}
}

func (m *Manager) Recover(ctx context.Context) error {
	if err := m.processPendingFileDeletes(ctx); err != nil {
		return err
	}
	jobs, err := m.store.ListFSJobs(ctx)
	if err != nil {
		return err
	}
	for _, job := range jobs {
		switch job.Kind {
		case fsJobMoveTracks, fsJobMoveDir, fsJobMergeDir:
			if err := m.recoverMoveJob(ctx, job); err != nil {
				slog.Warn("recover fs job", "id", job.ID, "kind", job.Kind, "error", err)
			}
		}
	}
	return nil
}

func (m *Manager) StartSweeper(ctx context.Context) {
	go func() {
		ticker := time.NewTicker(10 * time.Minute)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				if err := m.processPendingFileDeletes(ctx); err != nil {
					slog.Warn("process pending file deletes", "error", err)
				}
			}
		}
	}()
}

func (m *Manager) processPendingFileDeletes(ctx context.Context) error {
	paths, err := m.store.PendingFileDeletes(ctx, 200)
	if err != nil {
		return err
	}
	for _, path := range paths {
		if err := m.safeRemove(path); err != nil {
			slog.Warn("pending file delete failed", "path", path, "error", err)
			continue
		}
		if err := m.store.ClearPendingFileDelete(ctx, path); err != nil {
			return err
		}
	}
	return nil
}

func (m *Manager) safeRemove(path string) error {
	if strings.TrimSpace(path) == "" {
		return nil
	}
	root := filepath.Clean(m.dataDir)
	target := filepath.Clean(path)
	rel, err := filepath.Rel(root, target)
	if err != nil || rel == "." || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return fmt.Errorf("path is outside the data directory")
	}
	return os.RemoveAll(target)
}

func (m *Manager) recoverMoveJob(ctx context.Context, job store.FSJob) error {
	var payload fsJobPayload
	if err := json.Unmarshal([]byte(job.Payload), &payload); err != nil {
		return err
	}
	resolved := true
	for _, item := range payload.Tracks {
		var current string
		err := m.store.DB.QueryRowContext(ctx, `SELECT library_path FROM tracks WHERE id = ?`, item.ID).Scan(&current)
		switch {
		case errors.Is(err, sql.ErrNoRows):
			resolved = false
			slog.Warn("fs job track no longer exists, keeping files", "job", job.ID, "track", item.ID, "from", item.From, "to", item.To)
		case err != nil:
			return err
		case current == item.ToRel:
			if _, statErr := os.Stat(item.To); statErr != nil {
				slog.Warn("fs job committed but destination is missing", "job", job.ID, "track", item.ID, "path", item.To)
			}
		default:
			if _, statErr := os.Stat(item.From); errors.Is(statErr, os.ErrNotExist) {
				if _, toErr := os.Stat(item.To); toErr == nil {
					if err := os.MkdirAll(filepath.Dir(item.From), 0o755); err == nil {
						_ = os.Rename(item.To, item.From)
					}
				}
			} else if statErr != nil {
				resolved = false
			}
		}
	}
	for _, dir := range payload.Dirs {
		var name string
		var parent int64
		err := m.store.DB.QueryRowContext(ctx, `SELECT name, COALESCE(parent_id, 0) FROM dirs WHERE id = ?`, dir.ID).Scan(&name, &parent)
		committed := errors.Is(err, sql.ErrNoRows)
		if err == nil {
			expectedParent := int64(0)
			if dir.ParentID != nil {
				expectedParent = *dir.ParentID
			}
			committed = name == dir.NewName && parent == expectedParent
		} else if !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		if committed {
			continue
		}
		if _, statErr := os.Stat(dir.From); errors.Is(statErr, os.ErrNotExist) {
			if _, toErr := os.Stat(dir.To); toErr == nil {
				if err := os.MkdirAll(filepath.Dir(dir.From), 0o755); err == nil {
					_ = os.Rename(dir.To, dir.From)
				}
			}
		} else if statErr != nil {
			resolved = false
		}
	}
	if resolved {
		return m.store.DeleteFSJob(ctx, job.ID)
	}
	return nil
}
