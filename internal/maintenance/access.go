package maintenance

import (
	"context"
	"errors"

	"github.com/csdeTR/tinymr/internal/auth"
	"github.com/csdeTR/tinymr/internal/store"
)

var ErrNotInitialized = errors.New("tinymr is not initialized")

func ResetAccess(ctx context.Context, st *store.Store) error {
	setup, err := st.IsSetup(ctx)
	if err != nil {
		return err
	}
	if !setup {
		return ErrNotInitialized
	}
	hash, err := auth.HashPassword("admin123")
	if err != nil {
		return err
	}
	tx, err := st.DB.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	for key, value := range map[string]string{
		store.KeyAdminUsername:     "admin",
		store.KeyAdminPasswordHash: hash,
	} {
		if _, err := tx.ExecContext(ctx, `INSERT INTO settings (key, value) VALUES (?, ?)
			ON CONFLICT(key) DO UPDATE SET value = excluded.value`, key, value); err != nil {
			return err
		}
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM sessions`); err != nil {
		return err
	}
	return tx.Commit()
}
