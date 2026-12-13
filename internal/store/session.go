package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
)

var ErrSessionNotFound = errors.New("session not found")

type Session struct {
	IDHash    string
	Username  string
	CreatedAt int64
	LastSeen  int64
	ExpiresAt int64
	IP        string
	UserAgent string
}

func (s *Store) CreateSession(ctx context.Context, session Session) error {
	_, err := s.DB.ExecContext(ctx, `INSERT INTO sessions
		(id, username, created_at, last_seen, expires_at, ip, user_agent)
		VALUES (?, ?, ?, ?, ?, ?, ?)`,
		session.IDHash, session.Username, session.CreatedAt, session.LastSeen,
		session.ExpiresAt, session.IP, session.UserAgent)
	if err != nil {
		return fmt.Errorf("create session: %w", err)
	}
	return nil
}

func (s *Store) Session(ctx context.Context, idHash string, now int64) (Session, error) {
	var session Session
	err := s.DB.QueryRowContext(ctx, `SELECT id, username, created_at, last_seen, expires_at, ip, user_agent
		FROM sessions WHERE id = ?`, idHash).Scan(
		&session.IDHash, &session.Username, &session.CreatedAt, &session.LastSeen,
		&session.ExpiresAt, &session.IP, &session.UserAgent)
	if errors.Is(err, sql.ErrNoRows) {
		return Session{}, ErrSessionNotFound
	}
	if err != nil {
		return Session{}, err
	}
	if session.ExpiresAt <= now {
		_, _ = s.DB.ExecContext(ctx, `DELETE FROM sessions WHERE id = ?`, idHash)
		return Session{}, ErrSessionNotFound
	}
	return session, nil
}

func (s *Store) TouchSession(ctx context.Context, idHash string, now, expiresAt int64) error {
	_, err := s.DB.ExecContext(ctx, `UPDATE sessions SET last_seen = ?, expires_at = ? WHERE id = ?`, now, expiresAt, idHash)
	return err
}

func (s *Store) DeleteSession(ctx context.Context, idHash string) error {
	_, err := s.DB.ExecContext(ctx, `DELETE FROM sessions WHERE id = ?`, idHash)
	return err
}

func (s *Store) RenameSessions(ctx context.Context, username string) error {
	_, err := s.DB.ExecContext(ctx, `UPDATE sessions SET username = ?`, username)
	return err
}

func (s *Store) DeleteOtherSessions(ctx context.Context, keepIDHash string) error {
	_, err := s.DB.ExecContext(ctx, `DELETE FROM sessions WHERE id <> ?`, keepIDHash)
	return err
}

func (s *Store) DeleteExpiredSessions(ctx context.Context, now int64) error {
	_, err := s.DB.ExecContext(ctx, `DELETE FROM sessions WHERE expires_at <= ?`, now)
	return err
}
