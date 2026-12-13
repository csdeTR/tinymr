package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
)

var ErrAlreadySetup = errors.New("setup already completed")

const (
	KeyAdminUsername     = "admin_username"
	KeyAdminPasswordHash = "admin_password_hash"
	KeyPlayPasswordHash  = "play_password_hash"
)

func (s *Store) Setting(ctx context.Context, key string) (string, error) {
	var value string
	err := s.DB.QueryRowContext(ctx, `SELECT value FROM settings WHERE key = ?`, key).Scan(&value)
	return value, err
}

func (s *Store) SetSetting(ctx context.Context, key, value string) error {
	_, err := s.DB.ExecContext(ctx, `INSERT INTO settings (key, value) VALUES (?, ?)
		ON CONFLICT(key) DO UPDATE SET value = excluded.value`, key, value)
	if err != nil {
		return fmt.Errorf("set %s: %w", key, err)
	}
	return nil
}

func (s *Store) DeleteSetting(ctx context.Context, key string) error {
	_, err := s.DB.ExecContext(ctx, `DELETE FROM settings WHERE key = ?`, key)
	return err
}

func (s *Store) IsSetup(ctx context.Context) (bool, error) {
	var count int
	err := s.DB.QueryRowContext(ctx, `SELECT COUNT(*) FROM settings WHERE key = ?`, KeyAdminPasswordHash).Scan(&count)
	if err != nil {
		return false, err
	}
	return count > 0, nil
}

func (s *Store) AdminCredentials(ctx context.Context) (username, passwordHash string, err error) {
	rows, err := s.DB.QueryContext(ctx, `SELECT key, value FROM settings WHERE key IN (?, ?)`,
		KeyAdminUsername, KeyAdminPasswordHash)
	if err != nil {
		return "", "", err
	}
	defer rows.Close()
	for rows.Next() {
		var key, value string
		if err := rows.Scan(&key, &value); err != nil {
			return "", "", err
		}
		switch key {
		case KeyAdminUsername:
			username = value
		case KeyAdminPasswordHash:
			passwordHash = value
		}
	}
	if err := rows.Err(); err != nil {
		return "", "", err
	}
	if passwordHash == "" {
		return "", "", sql.ErrNoRows
	}
	return username, passwordHash, nil
}

func (s *Store) Setup(ctx context.Context, username, passwordHash, settingsJSON string, now int64) error {
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()

	var exists int
	if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM settings WHERE key = ?`, KeyAdminPasswordHash).Scan(&exists); err != nil {
		return err
	}
	if exists > 0 {
		return ErrAlreadySetup
	}

	for key, value := range map[string]string{
		KeyAdminUsername:     username,
		KeyAdminPasswordHash: passwordHash,
		"settings":           settingsJSON,
		"setup_completed_at": fmt.Sprintf("%d", now),
	} {
		if _, err := tx.ExecContext(ctx, `INSERT INTO settings (key, value) VALUES (?, ?)`, key, value); err != nil {
			return fmt.Errorf("insert setting %s: %w", key, err)
		}
	}

	var dirCount int
	if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM dirs`).Scan(&dirCount); err != nil {
		return err
	}
	if dirCount == 0 {
		if _, err := tx.ExecContext(ctx, `INSERT INTO dirs (parent_id, name, system) VALUES (NULL, 'default', 1)`); err != nil {
			return fmt.Errorf("create default dir: %w", err)
		}
	}
	return tx.Commit()
}

func (s *Store) UpdateAdmin(ctx context.Context, username, passwordHash string) error {
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	res, err := tx.ExecContext(ctx, `UPDATE settings SET value = ? WHERE key = ?`, username, KeyAdminUsername)
	if err != nil {
		return err
	}
	if affected, _ := res.RowsAffected(); affected == 0 {
		return fmt.Errorf("admin setting %s not found", KeyAdminUsername)
	}
	if passwordHash != "" {
		res, err := tx.ExecContext(ctx, `UPDATE settings SET value = ? WHERE key = ?`, passwordHash, KeyAdminPasswordHash)
		if err != nil {
			return err
		}
		if affected, _ := res.RowsAffected(); affected == 0 {
			return fmt.Errorf("admin setting %s not found", KeyAdminPasswordHash)
		}
	}
	return tx.Commit()
}
