package maintenance

import (
	"context"
	"database/sql"
	"errors"
	"path/filepath"
	"testing"

	"github.com/csdeTR/tinymr/internal/auth"
	"github.com/csdeTR/tinymr/internal/settings"
	"github.com/csdeTR/tinymr/internal/store"
)

func newMaintenanceStore(t *testing.T) (*store.Store, context.Context) {
	t.Helper()
	ctx := context.Background()
	st, err := store.Open(ctx, filepath.Join(t.TempDir(), "tinymr.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	return st, ctx
}

func seedAdmin(t *testing.T, st *store.Store, ctx context.Context, password string) string {
	t.Helper()
	hash, err := auth.HashPasswordWithParams(password, auth.DefaultParams)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.SetSetting(ctx, store.KeyAdminUsername, "admin"); err != nil {
		t.Fatal(err)
	}
	if err := st.SetSetting(ctx, store.KeyAdminPasswordHash, hash); err != nil {
		t.Fatal(err)
	}
	return hash
}

func TestAuditPasswordHashes(t *testing.T) {
	st, ctx := newMaintenanceStore(t)
	adminHash := seedAdmin(t, st, ctx, "tinyradio")
	if _, err := auth.ParseParams(adminHash); err != nil {
		t.Fatal(err)
	}
	playHash, err := auth.HashPasswordWithParams("listen", auth.WeakParams)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.SetSetting(ctx, store.KeyPlayPasswordHash, playHash); err != nil {
		t.Fatal(err)
	}
	audit, err := AuditPasswordHashes(ctx, st, 16*1024)
	if err != nil {
		t.Fatal(err)
	}
	if !audit.AdminOld || audit.AdminMemory != 64*1024 {
		t.Fatalf("admin audit = %+v", audit)
	}
	if audit.PlayOld || audit.PlayMemory != 16*1024 {
		t.Fatalf("play audit = %+v", audit)
	}
}

func TestResetAccessClearsPlayPasswordAndSessions(t *testing.T) {
	st, ctx := newMaintenanceStore(t)
	seedAdmin(t, st, ctx, "tinyradio")
	playHash, err := auth.HashPasswordWithParams("listen", auth.DefaultParams)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.SetSetting(ctx, store.KeyPlayPasswordHash, playHash); err != nil {
		t.Fatal(err)
	}
	cfg, err := settings.Load(ctx, st.DB)
	if err != nil {
		t.Fatal(err)
	}
	cfg.PlayPasswordOn = true
	if err := settings.Save(ctx, st.DB, cfg); err != nil {
		t.Fatal(err)
	}
	if _, err := st.DB.ExecContext(ctx, `INSERT INTO sessions (id, username, created_at, last_seen, expires_at)
		VALUES ('session-1', 'admin', 1, 1, 9999999999999)`); err != nil {
		t.Fatal(err)
	}
	if err := ResetAccessWithOptions(ctx, st, ResetAccessOptions{
		Username: "operator", Password: "new-password", Params: auth.WeakParams,
	}); err != nil {
		t.Fatal(err)
	}
	username, hash, err := st.AdminCredentials(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if username != "operator" || !auth.VerifyPassword(hash, "new-password") {
		t.Fatalf("admin = %q hash = %s", username, hash)
	}
	if memory, ok := auth.HashMemory(hash); !ok || memory != 16*1024 {
		t.Fatalf("admin hash memory = %d ok=%v", memory, ok)
	}
	if _, err := st.Setting(ctx, store.KeyPlayPasswordHash); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("play password hash still present: %v", err)
	}
	loaded, err := settings.Load(ctx, st.DB)
	if err != nil {
		t.Fatal(err)
	}
	if loaded.PlayPasswordOn {
		t.Fatal("play password still enabled")
	}
	var sessions int
	if err := st.DB.QueryRowContext(ctx, `SELECT COUNT(*) FROM sessions`).Scan(&sessions); err != nil {
		t.Fatal(err)
	}
	if sessions != 0 {
		t.Fatalf("sessions = %d", sessions)
	}
}
