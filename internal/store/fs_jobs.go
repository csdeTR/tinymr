package store

import (
	"context"
	"database/sql"
	"time"
)

type FSJob struct {
	ID        int64
	Kind      string
	Phase     string
	Payload   string
	CreatedAt int64
	UpdatedAt int64
}

func (s *Store) CreateFSJob(ctx context.Context, kind, phase, payload string) (int64, error) {
	now := time.Now().UnixMilli()
	res, err := s.DB.ExecContext(ctx, `INSERT INTO fs_jobs (kind, phase, payload, created_at, updated_at)
		VALUES (?, ?, ?, ?, ?)`, kind, phase, payload, now, now)
	if err != nil {
		return 0, err
	}
	return res.LastInsertId()
}

func (s *Store) SetFSJobPhase(ctx context.Context, id int64, phase string) error {
	_, err := s.DB.ExecContext(ctx, `UPDATE fs_jobs SET phase = ?, updated_at = ? WHERE id = ?`,
		phase, time.Now().UnixMilli(), id)
	return err
}

func (s *Store) DeleteFSJob(ctx context.Context, id int64) error {
	_, err := s.DB.ExecContext(ctx, `DELETE FROM fs_jobs WHERE id = ?`, id)
	return err
}

func (s *Store) ListFSJobs(ctx context.Context) ([]FSJob, error) {
	rows, err := s.DB.QueryContext(ctx, `SELECT id, kind, phase, payload, created_at, updated_at
		FROM fs_jobs ORDER BY id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var jobs []FSJob
	for rows.Next() {
		var job FSJob
		if err := rows.Scan(&job.ID, &job.Kind, &job.Phase, &job.Payload, &job.CreatedAt, &job.UpdatedAt); err != nil {
			return nil, err
		}
		jobs = append(jobs, job)
	}
	return jobs, rows.Err()
}

func (s *Store) QueueFileDelete(ctx context.Context, path string) error {
	_, err := s.DB.ExecContext(ctx, `INSERT OR IGNORE INTO pending_file_deletes (path, created_at) VALUES (?, ?)`,
		path, time.Now().UnixMilli())
	return err
}

func queueFileDeleteTx(ctx context.Context, tx *sql.Tx, path string) error {
	_, err := tx.ExecContext(ctx, `INSERT OR IGNORE INTO pending_file_deletes (path, created_at) VALUES (?, ?)`,
		path, time.Now().UnixMilli())
	return err
}

func QueueFileDeleteTx(ctx context.Context, tx *sql.Tx, path string) error {
	return queueFileDeleteTx(ctx, tx, path)
}

func (s *Store) PendingFileDeletes(ctx context.Context, limit int) ([]string, error) {
	if limit <= 0 {
		limit = 100
	}
	rows, err := s.DB.QueryContext(ctx, `SELECT path FROM pending_file_deletes ORDER BY id LIMIT ?`, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var paths []string
	for rows.Next() {
		var path string
		if err := rows.Scan(&path); err != nil {
			return nil, err
		}
		paths = append(paths, path)
	}
	return paths, rows.Err()
}

func (s *Store) ClearPendingFileDelete(ctx context.Context, path string) error {
	_, err := s.DB.ExecContext(ctx, `DELETE FROM pending_file_deletes WHERE path = ?`, path)
	return err
}
