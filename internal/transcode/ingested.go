package transcode

import (
	"context"
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"time"
)

func (s *Service) stageIngested(ctx context.Context, jobID, sourcePath string) (string, error) {
	dir := filepath.Join(s.cfg.DataDir, "tmp", "ingested")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return "", err
	}
	target := filepath.Join(dir, jobID+filepath.Ext(sourcePath))
	if _, err := os.Stat(sourcePath); err == nil {
		if err := os.Rename(sourcePath, target); err != nil {
			return "", err
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return "", err
	} else if _, targetErr := os.Stat(target); targetErr != nil {
		return "", errors.New("原始文件不存在")
	}
	if _, err := s.store.DB.ExecContext(ctx, `UPDATE import_jobs SET source_path = ?, updated_at = ? WHERE id = ?`,
		target, time.Now().UnixMilli(), jobID); err != nil {
		return "", err
	}
	return target, nil
}

func (s *Service) restoreIngested(ctx context.Context, jobID, originalPath, ingestedPath string) {
	if ingestedPath == "" || originalPath == "" || ingestedPath == originalPath {
		return
	}
	if _, err := os.Stat(originalPath); errors.Is(err, os.ErrNotExist) {
		if err := os.MkdirAll(filepath.Dir(originalPath), 0o755); err == nil {
			if err := os.Rename(ingestedPath, originalPath); err == nil {
				_, _ = s.store.DB.ExecContext(context.WithoutCancel(ctx), `UPDATE import_jobs SET source_path = ?, updated_at = ? WHERE id = ?`,
					originalPath, time.Now().UnixMilli(), jobID)
				return
			}
		}
	}
	slog.Warn("could not restore ingested source", "job", jobID, "ingested", ingestedPath, "original", originalPath)
}

func (s *Service) recoverIngested(ctx context.Context) error {
	rows, err := s.store.DB.QueryContext(ctx, `SELECT id, source_path FROM import_jobs
		WHERE status IN (?, ?, ?, ?)`, StatusPending, StatusPaused, StatusProbing, StatusTranscoding)
	if err != nil {
		return err
	}
	type jobSource struct {
		id   string
		path string
	}
	var jobs []jobSource
	for rows.Next() {
		var item jobSource
		if err := rows.Scan(&item.id, &item.path); err != nil {
			rows.Close()
			return err
		}
		jobs = append(jobs, item)
	}
	if err := rows.Close(); err != nil {
		return err
	}
	for _, item := range jobs {
		if _, err := os.Stat(item.path); err == nil {
			continue
		}
		dir := filepath.Join(s.cfg.DataDir, "tmp", "ingested")
		matches, _ := filepath.Glob(filepath.Join(dir, item.id+".*"))
		if len(matches) == 1 {
			_, _ = s.store.DB.ExecContext(ctx, `UPDATE import_jobs SET source_path = ?, updated_at = ? WHERE id = ?`,
				matches[0], time.Now().UnixMilli(), item.id)
			continue
		}
		if strings.HasPrefix(filepath.Clean(item.path), filepath.Clean(dir)) {
			continue
		}
	}
	return nil
}
