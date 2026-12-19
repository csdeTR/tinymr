package maintenance

import (
	"context"
	"database/sql"
	"errors"

	"github.com/csdeTR/tinymr/internal/auth"
	"github.com/csdeTR/tinymr/internal/settings"
	"github.com/csdeTR/tinymr/internal/store"
)

type PasswordAudit struct {
	AdminMemory uint32
	PlayMemory  uint32
	AdminOld    bool
	PlayOld     bool
}

func AuditPasswordHashes(ctx context.Context, st *store.Store, weakMemory uint32) (PasswordAudit, error) {
	var audit PasswordAudit
	adminHash, err := st.Setting(ctx, store.KeyAdminPasswordHash)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return audit, err
	}
	if err == nil {
		if memory, ok := auth.HashMemory(adminHash); ok {
			audit.AdminMemory = memory
			audit.AdminOld = memory > weakMemory
		}
	}
	playHash, err := st.Setting(ctx, store.KeyPlayPasswordHash)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return audit, err
	}
	if err == nil {
		if memory, ok := auth.HashMemory(playHash); ok {
			audit.PlayMemory = memory
			audit.PlayOld = memory > weakMemory
		}
	}
	return audit, nil
}

func ResetCredentials(ctx context.Context, st *store.Store, username, password string, params auth.Params) error {
	hash, err := auth.HashPasswordWithParams(password, params)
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
		store.KeyAdminUsername:     username,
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

func DisableWeakPasswordHash(ctx context.Context, st *store.Store) error {
	cfg, err := settings.Load(ctx, st.DB)
	if err != nil {
		return err
	}
	cfg.LowMemory.WeakPasswordHash = false
	return settings.Save(ctx, st.DB, cfg)
}

func DisablePlayPassword(ctx context.Context, st *store.Store) error {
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
	if err := settings.SaveTx(ctx, tx, cfg); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM settings WHERE key = ?`, store.KeyPlayPasswordHash); err != nil {
		return err
	}
	return tx.Commit()
}

func EnsurePlayPasswordConsistent(ctx context.Context, st *store.Store) (bool, error) {
	cfg, err := settings.Load(ctx, st.DB)
	if err != nil {
		return false, err
	}
	if !cfg.PlayPasswordOn {
		return false, nil
	}
	hash, err := st.Setting(ctx, store.KeyPlayPasswordHash)
	if err == nil && hash != "" {
		return false, nil
	}
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return false, err
	}
	if err := DisablePlayPassword(ctx, st); err != nil {
		return false, err
	}
	return true, nil
}
