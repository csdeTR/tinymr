package store

import (
	"context"
	"database/sql"
	"errors"
)

var ErrUploadSessionNotFound = errors.New("upload session not found")

type UploadSession struct {
	ID             string
	Fingerprint    string
	FileName       string
	SizeBytes      int64
	ChunkSize      int64
	TotalChunks    int
	ReceivedBitmap []byte
	ReceivedChunks int
	ReceivedBytes  int64
	ExpectedSHA256 string
	State          string
	FinalName      string
	CreatedAt      int64
	UpdatedAt      int64
	ExpiresAt      int64
}

func (s *Store) CreateUploadSession(ctx context.Context, session UploadSession) error {
	_, err := s.DB.ExecContext(ctx, `INSERT INTO upload_sessions
		(id, fingerprint, file_name, size_bytes, chunk_size, total_chunks, received_bitmap,
		 received_chunks, received_bytes, expected_sha256, state, final_name, created_at, updated_at, expires_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		session.ID, session.Fingerprint, session.FileName, session.SizeBytes, session.ChunkSize,
		session.TotalChunks, session.ReceivedBitmap, session.ReceivedChunks, session.ReceivedBytes,
		session.ExpectedSHA256, session.State, session.FinalName, session.CreatedAt, session.UpdatedAt, session.ExpiresAt)
	return err
}

func (s *Store) UploadSession(ctx context.Context, id string) (UploadSession, error) {
	var session UploadSession
	err := s.DB.QueryRowContext(ctx, `SELECT id, fingerprint, file_name, size_bytes, chunk_size, total_chunks,
		received_bitmap, received_chunks, received_bytes, expected_sha256, state, final_name, created_at, updated_at, expires_at
		FROM upload_sessions WHERE id = ?`, id).Scan(
		&session.ID, &session.Fingerprint, &session.FileName, &session.SizeBytes, &session.ChunkSize,
		&session.TotalChunks, &session.ReceivedBitmap, &session.ReceivedChunks, &session.ReceivedBytes,
		&session.ExpectedSHA256, &session.State, &session.FinalName, &session.CreatedAt, &session.UpdatedAt, &session.ExpiresAt)
	if errors.Is(err, sql.ErrNoRows) {
		return UploadSession{}, ErrUploadSessionNotFound
	}
	return session, err
}

func (s *Store) UploadSessionByFingerprint(ctx context.Context, fingerprint string) (UploadSession, error) {
	var session UploadSession
	err := s.DB.QueryRowContext(ctx, `SELECT id, fingerprint, file_name, size_bytes, chunk_size, total_chunks,
		received_bitmap, received_chunks, received_bytes, expected_sha256, state, final_name, created_at, updated_at, expires_at
		FROM upload_sessions WHERE fingerprint = ? AND state IN ('open', 'completing')
		ORDER BY updated_at DESC LIMIT 1`, fingerprint).Scan(
		&session.ID, &session.Fingerprint, &session.FileName, &session.SizeBytes, &session.ChunkSize,
		&session.TotalChunks, &session.ReceivedBitmap, &session.ReceivedChunks, &session.ReceivedBytes,
		&session.ExpectedSHA256, &session.State, &session.FinalName, &session.CreatedAt, &session.UpdatedAt, &session.ExpiresAt)
	if errors.Is(err, sql.ErrNoRows) {
		return UploadSession{}, ErrUploadSessionNotFound
	}
	return session, err
}

func (s *Store) UpdateUploadSessionChunk(ctx context.Context, id string, index int, now, expiresAt int64) (UploadSession, bool, error) {
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return UploadSession{}, false, err
	}
	defer tx.Rollback()
	var session UploadSession
	err = tx.QueryRowContext(ctx, `SELECT id, fingerprint, file_name, size_bytes, chunk_size, total_chunks,
		received_bitmap, received_chunks, received_bytes, expected_sha256, state, final_name, created_at, updated_at, expires_at
		FROM upload_sessions WHERE id = ?`, id).Scan(
		&session.ID, &session.Fingerprint, &session.FileName, &session.SizeBytes, &session.ChunkSize,
		&session.TotalChunks, &session.ReceivedBitmap, &session.ReceivedChunks, &session.ReceivedBytes,
		&session.ExpectedSHA256, &session.State, &session.FinalName, &session.CreatedAt, &session.UpdatedAt, &session.ExpiresAt)
	if err != nil {
		return UploadSession{}, false, err
	}
	if session.State != "open" {
		return session, false, errors.New("upload session is not open")
	}
	if index < 0 || index >= session.TotalChunks {
		return session, false, errors.New("upload chunk index out of range")
	}
	if BitmapHas(session.ReceivedBitmap, index) {
		return session, false, nil
	}
	BitmapSet(session.ReceivedBitmap, index)
	session.ReceivedChunks++
	session.ReceivedBytes += chunkLength(session.SizeBytes, session.ChunkSize, index)
	session.UpdatedAt = now
	session.ExpiresAt = expiresAt
	if _, err := tx.ExecContext(ctx, `UPDATE upload_sessions SET received_bitmap = ?, received_chunks = ?,
		received_bytes = ?, updated_at = ?, expires_at = ? WHERE id = ?`,
		session.ReceivedBitmap, session.ReceivedChunks, session.ReceivedBytes, now, expiresAt, id); err != nil {
		return UploadSession{}, false, err
	}
	if err := tx.Commit(); err != nil {
		return UploadSession{}, false, err
	}
	return session, true, nil
}

func (s *Store) MarkUploadSessionCompleting(ctx context.Context, id, finalName string, now int64) error {
	res, err := s.DB.ExecContext(ctx, `UPDATE upload_sessions SET state = 'completing', final_name = ?, updated_at = ?
		WHERE id = ? AND state = 'open'`, finalName, now, id)
	if err != nil {
		return err
	}
	affected, _ := res.RowsAffected()
	if affected == 0 {
		return errors.New("upload session is not open")
	}
	return nil
}

func (s *Store) FinishUploadSession(ctx context.Context, id, finalName string, now int64) error {
	_, err := s.DB.ExecContext(ctx, `UPDATE upload_sessions SET state = 'done', final_name = ?, updated_at = ?
		WHERE id = ?`, finalName, now, id)
	return err
}

func (s *Store) ReopenUploadSession(ctx context.Context, id string, now int64) error {
	_, err := s.DB.ExecContext(ctx, `UPDATE upload_sessions SET state = 'open', final_name = '', updated_at = ? WHERE id = ?`, now, id)
	return err
}

func (s *Store) TouchUploadSession(ctx context.Context, id string, now, expiresAt int64) error {
	_, err := s.DB.ExecContext(ctx, `UPDATE upload_sessions SET updated_at = ?, expires_at = ? WHERE id = ?`, now, expiresAt, id)
	return err
}

func (s *Store) DeleteUploadSession(ctx context.Context, id string) error {
	_, err := s.DB.ExecContext(ctx, `DELETE FROM upload_sessions WHERE id = ?`, id)
	return err
}

func (s *Store) ListUploadSessions(ctx context.Context) ([]UploadSession, error) {
	rows, err := s.DB.QueryContext(ctx, `SELECT id, fingerprint, file_name, size_bytes, chunk_size, total_chunks,
		received_bitmap, received_chunks, received_bytes, expected_sha256, state, final_name, created_at, updated_at, expires_at
		FROM upload_sessions ORDER BY created_at`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var sessions []UploadSession
	for rows.Next() {
		var session UploadSession
		if err := rows.Scan(&session.ID, &session.Fingerprint, &session.FileName, &session.SizeBytes,
			&session.ChunkSize, &session.TotalChunks, &session.ReceivedBitmap, &session.ReceivedChunks,
			&session.ReceivedBytes, &session.ExpectedSHA256, &session.State, &session.FinalName,
			&session.CreatedAt, &session.UpdatedAt, &session.ExpiresAt); err != nil {
			return nil, err
		}
		sessions = append(sessions, session)
	}
	return sessions, rows.Err()
}

func (s *Store) UploadSessionUsage(ctx context.Context) (int64, int, error) {
	var bytes int64
	var count int
	err := s.DB.QueryRowContext(ctx, `SELECT COALESCE(SUM(size_bytes), 0), COUNT(*) FROM upload_sessions
		WHERE state IN ('open', 'completing')`).Scan(&bytes, &count)
	return bytes, count, err
}

func IsUploadSessionMissing(err error) bool {
	return errors.Is(err, ErrUploadSessionNotFound)
}

func BitmapHas(bitmap []byte, index int) bool {
	byteIndex := index / 8
	if byteIndex < 0 || byteIndex >= len(bitmap) {
		return false
	}
	return bitmap[byteIndex]&(1<<uint(index%8)) != 0
}

func BitmapSet(bitmap []byte, index int) {
	byteIndex := index / 8
	if byteIndex < 0 || byteIndex >= len(bitmap) {
		return
	}
	bitmap[byteIndex] |= 1 << uint(index%8)
}

func chunkLength(size, chunkSize int64, index int) int64 {
	start := int64(index) * chunkSize
	if start >= size {
		return 0
	}
	remaining := size - start
	if remaining > chunkSize {
		return chunkSize
	}
	return remaining
}
