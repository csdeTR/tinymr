package library

import (
	"context"
	"database/sql"
	"time"
)

type PendingRemoteDelete struct {
	ID        int64  `json:"id"`
	TrackID   string `json:"trackId"`
	Title     string `json:"title"`
	StorageID string `json:"storageId"`
	ObjectKey string `json:"objectKey"`
	LastError string `json:"lastError"`
	CreatedAt int64  `json:"createdAt"`
	UpdatedAt int64  `json:"updatedAt"`
}

func (m *Manager) PendingRemoteDeletes(ctx context.Context) ([]PendingRemoteDelete, error) {
	rows, err := m.store.DB.QueryContext(ctx, `SELECT id, track_id, title, storage_id, object_key, last_error, created_at, updated_at
		FROM pending_remote_deletes ORDER BY created_at, id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []PendingRemoteDelete
	for rows.Next() {
		var item PendingRemoteDelete
		if err := rows.Scan(&item.ID, &item.TrackID, &item.Title, &item.StorageID, &item.ObjectKey, &item.LastError, &item.CreatedAt, &item.UpdatedAt); err != nil {
			return nil, err
		}
		out = append(out, item)
	}
	return out, rows.Err()
}

func (m *Manager) PendingRemoteDelete(ctx context.Context, id int64) (PendingRemoteDelete, error) {
	var item PendingRemoteDelete
	err := m.store.DB.QueryRowContext(ctx, `SELECT id, track_id, title, storage_id, object_key, last_error, created_at, updated_at
		FROM pending_remote_deletes WHERE id = ?`, id).
		Scan(&item.ID, &item.TrackID, &item.Title, &item.StorageID, &item.ObjectKey, &item.LastError, &item.CreatedAt, &item.UpdatedAt)
	if err == sql.ErrNoRows {
		return item, sql.ErrNoRows
	}
	return item, err
}

func (m *Manager) DeletePendingRemoteDelete(ctx context.Context, id int64) error {
	res, err := m.store.DB.ExecContext(ctx, `DELETE FROM pending_remote_deletes WHERE id = ?`, id)
	if err != nil {
		return err
	}
	affected, _ := res.RowsAffected()
	if affected == 0 {
		return sql.ErrNoRows
	}
	return nil
}

func (m *Manager) UpdatePendingRemoteDelete(ctx context.Context, id int64, message string) error {
	_, err := m.store.DB.ExecContext(ctx, `UPDATE pending_remote_deletes SET last_error = ?, updated_at = ? WHERE id = ?`,
		message, time.Now().UnixMilli(), id)
	return err
}

func insertPendingRemoteDeletes(ctx context.Context, tx *sql.Tx, items []pendingRemote) ([]int64, error) {
	now := time.Now().UnixMilli()
	ids := make([]int64, 0, len(items))
	for _, item := range items {
		res, err := tx.ExecContext(ctx, `INSERT INTO pending_remote_deletes
			(track_id, title, storage_id, object_key, last_error, created_at, updated_at)
			VALUES (?, ?, ?, ?, ?, ?, ?)`, item.trackID, item.title, item.storageID, item.key, item.message, now, now)
		if err != nil {
			return nil, err
		}
		id, err := res.LastInsertId()
		if err != nil {
			return nil, err
		}
		ids = append(ids, id)
	}
	return ids, nil
}
