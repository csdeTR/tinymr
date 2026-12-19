package maintenance

import (
	"context"
	"errors"

	"github.com/csdeTR/tinymr/internal/auth"
	"github.com/csdeTR/tinymr/internal/settings"
	"github.com/csdeTR/tinymr/internal/store"
)

var ErrNotInitialized = errors.New("tinymr is not initialized")

type ResetAccessOptions struct {
	Username string
	Password string
	Params   auth.Params
}

func ResetAccess(ctx context.Context, st *store.Store) error {
	return ResetAccessWithOptions(ctx, st, ResetAccessOptions{
		Username: "admin",
		Password: "admin123",
		Params:   auth.DefaultParams,
	})
}

func ResetAccessWithOptions(ctx context.Context, st *store.Store, opts ResetAccessOptions) error {
	setup, err := st.IsSetup(ctx)
	if err != nil {
		return err
	}
	if !setup {
		return ErrNotInitialized
	}
	if opts.Username == "" {
		opts.Username = "admin"
	}
	if opts.Password == "" {
		opts.Password = "admin123"
	}
	if opts.Params.Memory == 0 {
		opts.Params = auth.DefaultParams
	}
	hash, err := auth.HashPasswordWithParams(opts.Password, opts.Params)
	if err != nil {
		return err
	}
	cfg, err := settings.Load(ctx, st.DB)
	if err != nil {
		return err
	}
	cfg.PlayPasswordOn = false
	tx, err := st.DB.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	for key, value := range map[string]string{
		store.KeyAdminUsername:     opts.Username,
		store.KeyAdminPasswordHash: hash,
	} {
		if _, err := tx.ExecContext(ctx, `INSERT INTO settings (key, value) VALUES (?, ?)
			ON CONFLICT(key) DO UPDATE SET value = excluded.value`, key, value); err != nil {
			return err
		}
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM settings WHERE key = ?`, store.KeyPlayPasswordHash); err != nil {
		return err
	}
	if err := settings.SaveTx(ctx, tx, cfg); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM sessions`); err != nil {
		return err
	}
	return tx.Commit()
}
