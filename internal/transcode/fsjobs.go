package transcode

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"log/slog"
	"os"
	"path/filepath"

	"github.com/csdeTR/tinymr/internal/store"
)

const (
	fsJobOriginalCommit = "original_commit"
	fsJobRetranscode    = "retranscode"
)

type originalsJobPayload struct {
	TrackID string `json:"trackId"`
	From    string `json:"from"`
	To      string `json:"to"`
	OldPath string `json:"oldPath,omitempty"`
}

type retranscodeJobPayload struct {
	TrackID   string `json:"trackId"`
	From      string `json:"from"`
	To        string `json:"to"`
	OldRel    string `json:"oldRel"`
	ToRel     string `json:"toRel"`
	OldPath   string `json:"oldPath,omitempty"`
	Canonical string `json:"canonical,omitempty"`
}

func (s *Service) createFSJob(ctx context.Context, kind string, payload any) (int64, error) {
	data, err := json.Marshal(payload)
	if err != nil {
		return 0, err
	}
	return s.store.CreateFSJob(ctx, kind, "prepared", string(data))
}

func (s *Service) finishFSJob(ctx context.Context, id int64) {
	if id == 0 {
		return
	}
	if err := s.store.DeleteFSJob(context.WithoutCancel(ctx), id); err != nil {
		slog.Warn("delete fs job", "id", id, "error", err)
	}
}

func (s *Service) recoverFSJobs(ctx context.Context) error {
	jobs, err := s.store.ListFSJobs(ctx)
	if err != nil {
		return err
	}
	for _, job := range jobs {
		switch job.Kind {
		case fsJobOriginalCommit:
			if err := s.recoverOriginalJob(ctx, job); err != nil {
				slog.Warn("recover original fs job", "id", job.ID, "error", err)
			}
		case fsJobRetranscode:
			if err := s.recoverRetranscodeJob(ctx, job); err != nil {
				slog.Warn("recover retranscode fs job", "id", job.ID, "error", err)
			}
		}
	}
	return nil
}

func (s *Service) recoverOriginalJob(ctx context.Context, job store.FSJob) error {
	var payload originalsJobPayload
	if err := json.Unmarshal([]byte(job.Payload), &payload); err != nil {
		return err
	}
	var current string
	err := s.store.DB.QueryRowContext(ctx, `SELECT original_path FROM tracks WHERE id = ?`, payload.TrackID).Scan(&current)
	if errors.Is(err, sql.ErrNoRows) {
		slog.Warn("original fs job track no longer exists, keeping files", "job", job.ID, "track", payload.TrackID, "from", payload.From, "to", payload.To)
		return nil
	}
	if err != nil {
		return err
	}
	switch {
	case current == payload.To:
		_ = os.Remove(payload.From)
		if payload.OldPath != "" && payload.OldPath != payload.To {
			_ = s.store.QueueFileDelete(ctx, payload.OldPath)
		}
		return s.store.DeleteFSJob(ctx, job.ID)
	case current == payload.OldPath:
		if _, err := os.Stat(payload.To); err == nil {
			if _, fromErr := os.Stat(payload.From); errors.Is(fromErr, os.ErrNotExist) {
				if err := os.MkdirAll(filepath.Dir(payload.From), 0o755); err == nil {
					if err := os.Rename(payload.To, payload.From); err == nil {
						return s.store.DeleteFSJob(ctx, job.ID)
					}
				}
			}
			_ = os.RemoveAll(payload.To)
		}
		return s.store.DeleteFSJob(ctx, job.ID)
	default:
		slog.Warn("original fs job state is ambiguous, keeping files", "job", job.ID, "track", payload.TrackID, "current", current, "to", payload.To)
		return nil
	}
}

func (s *Service) recoverRetranscodeJob(ctx context.Context, job store.FSJob) error {
	var payload retranscodeJobPayload
	if err := json.Unmarshal([]byte(job.Payload), &payload); err != nil {
		return err
	}
	var current string
	err := s.store.DB.QueryRowContext(ctx, `SELECT library_path FROM tracks WHERE id = ?`, payload.TrackID).Scan(&current)
	if errors.Is(err, sql.ErrNoRows) {
		slog.Warn("retranscode fs job track no longer exists, keeping files", "job", job.ID, "track", payload.TrackID, "from", payload.From, "to", payload.To)
		return nil
	}
	if err != nil {
		return err
	}
	switch current {
	case payload.ToRel:
		_ = os.RemoveAll(payload.From)
		if payload.OldPath != "" && payload.OldPath != payload.To {
			_ = s.store.QueueFileDelete(ctx, payload.OldPath)
		}
		return s.store.DeleteFSJob(ctx, job.ID)
	case payload.OldRel:
		_ = os.RemoveAll(payload.To)
		if payload.Canonical != "" {
			s.removeOriginalDir(payload.TrackID, payload.Canonical)
		}
		return s.store.DeleteFSJob(ctx, job.ID)
	default:
		slog.Warn("retranscode fs job state is ambiguous, keeping files", "job", job.ID, "track", payload.TrackID, "current", current, "to", payload.ToRel)
		return nil
	}
}
