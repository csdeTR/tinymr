package store

import (
	"context"
	"database/sql"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/csdeTR/tinymr/migrations"
)

func TestOpenAppliesMigrationsIdempotently(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "tinymr.db")

	st, err := Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	st.Close()

	st, err = Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	for _, table := range []string{"dirs", "tracks", "playlists", "playhead", "settings", "sessions", "import_jobs", "originals_staging", "timeline_items", "pending_remote_deletes", "original_transfers", "storage_retirements", "upload_sessions", "fs_jobs", "pending_file_deletes"} {
		var name string
		err := st.DB.QueryRowContext(ctx, `SELECT name FROM sqlite_master WHERE type = 'table' AND name = ?`, table).Scan(&name)
		if err != nil {
			t.Fatalf("table %s missing: %v", table, err)
		}
	}

	var migrations int
	if err := st.DB.QueryRowContext(ctx, `SELECT COUNT(*) FROM schema_migrations`).Scan(&migrations); err != nil {
		t.Fatal(err)
	}
	if migrations != 17 {
		t.Fatalf("applied migrations = %d, want 17", migrations)
	}
	for _, col := range []struct{ table, name string }{
		{"tracks", "remote_state"},
		{"tracks", "audio_version"},
		{"playlists", "show_album"},
		{"dirs", "system"},
	} {
		var found int
		query := fmt.Sprintf("SELECT COUNT(*) FROM pragma_table_info('%s') WHERE name = '%s'", col.table, col.name)
		if err := st.DB.QueryRowContext(ctx, query).Scan(&found); err != nil {
			t.Fatal(err)
		}
		if found != 1 {
			t.Fatalf("%s.%s missing after migration", col.table, col.name)
		}
	}
	var removedRemote int
	if err := st.DB.QueryRowContext(ctx, `SELECT COUNT(*) FROM pragma_table_info('import_jobs') WHERE name LIKE 'remote_%'`).Scan(&removedRemote); err != nil {
		t.Fatal(err)
	}
	if removedRemote != 0 {
		t.Fatalf("import_jobs remote columns were not removed")
	}
	var dirColumn int
	if err := st.DB.QueryRowContext(ctx, `SELECT COUNT(*) FROM pragma_table_info('import_jobs') WHERE name = 'dir_id'`).Scan(&dirColumn); err != nil {
		t.Fatal(err)
	}
	if dirColumn != 1 {
		t.Fatal("import_jobs.dir_id missing after migration")
	}
}

func TestOpenRestrictsDatabasePermissions(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("permissions are not enforced on windows")
	}
	path := filepath.Join(t.TempDir(), "tinymr.db")
	st, err := Open(context.Background(), path)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o600 {
		t.Fatalf("database mode = %o, want 600", info.Mode().Perm())
	}
}

func TestUpdateAdminRequiresExistingSettings(t *testing.T) {
	ctx := context.Background()
	st, err := Open(ctx, filepath.Join(t.TempDir(), "tinymr.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	if err := st.UpdateAdmin(ctx, "owner", ""); err == nil {
		t.Fatal("expected missing admin setting error")
	}
}

func TestDeleteExpiredSessions(t *testing.T) {
	ctx := context.Background()
	st, err := Open(ctx, filepath.Join(t.TempDir(), "tinymr.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	now := time.Now().UnixMilli()
	for _, session := range []Session{
		{IDHash: "expired", Username: "admin", CreatedAt: now - 2000, LastSeen: now - 2000, ExpiresAt: now - 1000},
		{IDHash: "active", Username: "admin", CreatedAt: now, LastSeen: now, ExpiresAt: now + 1000},
	} {
		if err := st.CreateSession(ctx, session); err != nil {
			t.Fatal(err)
		}
	}
	if err := st.DeleteExpiredSessions(ctx, now); err != nil {
		t.Fatal(err)
	}
	var count int
	if err := st.DB.QueryRowContext(ctx, `SELECT COUNT(*) FROM sessions`).Scan(&count); err != nil {
		t.Fatal(err)
	}
	if count != 1 {
		t.Fatalf("session count = %d, want 1", count)
	}
}

func TestSetupCreatesSystemDefaultDir(t *testing.T) {
	ctx := context.Background()
	st, err := Open(ctx, filepath.Join(t.TempDir(), "tinymr.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	if err := st.Setup(ctx, "admin", "hash", "{}", 1); err != nil {
		t.Fatal(err)
	}
	var name string
	var system int
	if err := st.DB.QueryRowContext(ctx, `SELECT name, system FROM dirs WHERE parent_id IS NULL`).Scan(&name, &system); err != nil {
		t.Fatal(err)
	}
	if name != "default" || system != 1 {
		t.Fatalf("default dir = %q system=%d", name, system)
	}
}

func TestMigrateRejectsNewerSchema(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "newer.db")
	db, err := sql.Open("sqlite", "file:"+path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.ExecContext(ctx, `CREATE TABLE schema_migrations (version INTEGER PRIMARY KEY, applied_at INTEGER NOT NULL)`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.ExecContext(ctx, `INSERT INTO schema_migrations (version, applied_at) VALUES (999, 0)`); err != nil {
		t.Fatal(err)
	}
	err = Migrate(ctx, db)
	if err == nil || !strings.Contains(err.Error(), "newer than this build supports") {
		t.Fatalf("Migrate error = %v, want newer schema rejection", err)
	}
}

func TestWithTxCommitsAndRollsBack(t *testing.T) {
	ctx := context.Background()
	st, err := Open(ctx, filepath.Join(t.TempDir(), "tinymr.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	if err := st.WithTx(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `INSERT INTO settings (key, value) VALUES ('tx_commit', '1')`)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	sentinel := fmt.Errorf("rollback")
	if err := st.WithTx(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, `INSERT INTO settings (key, value) VALUES ('tx_rollback', '1')`); err != nil {
			return err
		}
		return sentinel
	}); err != sentinel {
		t.Fatalf("WithTx error = %v, want sentinel", err)
	}
	var committed, rolledBack int
	if err := st.DB.QueryRowContext(ctx, `SELECT COUNT(*) FROM settings WHERE key = 'tx_commit'`).Scan(&committed); err != nil {
		t.Fatal(err)
	}
	if err := st.DB.QueryRowContext(ctx, `SELECT COUNT(*) FROM settings WHERE key = 'tx_rollback'`).Scan(&rolledBack); err != nil {
		t.Fatal(err)
	}
	if committed != 1 || rolledBack != 0 {
		t.Fatalf("committed=%d rolledBack=%d", committed, rolledBack)
	}
}

func TestImmediateTransactionsSerializeWriters(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	st, err := Open(ctx, filepath.Join(t.TempDir(), "tinymr.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	tx, err := st.DB.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, `INSERT INTO settings (key, value) VALUES ('tx_first', '1')`); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() {
		_, err := st.DB.ExecContext(ctx, `INSERT INTO settings (key, value) VALUES ('tx_second', '1')`)
		done <- err
	}()
	select {
	case err := <-done:
		t.Fatalf("concurrent writer completed before the first transaction ended: %v", err)
	case <-time.After(150 * time.Millisecond):
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("waiting writer failed: %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("waiting writer did not finish after commit")
	}
}

func TestMigratePlaylistDuplicatesAndImportJobDir(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "old.db")
	db, err := sql.Open("sqlite", "file:"+path+"?_pragma=foreign_keys(1)")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	for _, name := range []string{"0001_init.sql", "0002_library_originals_jobs.sql"} {
		body, err := migrations.FS.ReadFile(name)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := db.ExecContext(ctx, string(body)); err != nil {
			t.Fatalf("apply %s: %v", name, err)
		}
	}
	if _, err := db.ExecContext(ctx, `CREATE TABLE schema_migrations (version INTEGER PRIMARY KEY, applied_at INTEGER NOT NULL)`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.ExecContext(ctx, `INSERT INTO schema_migrations (version, applied_at) VALUES (1, 0), (2, 0)`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.ExecContext(ctx, `INSERT INTO dirs (id, name) VALUES (1, 'default'), (2, 'jobdir')`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.ExecContext(ctx, `INSERT INTO tracks
		(id, dir_id, title, duration_ms, bitrate, sample_rate, channels, segments_json, segment_count, library_path, created_at, updated_at)
		VALUES ('t', 1, 't', 4000, 128, 48000, 2, '[]', 0, 'default/t', 0, 0)`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.ExecContext(ctx, `INSERT INTO playlists (id, name, created_at) VALUES (1, 'p', 0)`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.ExecContext(ctx, `INSERT INTO playlist_items (playlist_id, track_id, position) VALUES (1, 't', 0)`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.ExecContext(ctx, `INSERT INTO import_jobs
		(id, source_path, original_name, status, dir_id, created_at, updated_at)
		VALUES ('j', '/tmp/incoming/t.mp3', 't.mp3', 'ready', 2, 0, 0)`); err != nil {
		t.Fatal(err)
	}

	if err := Migrate(ctx, db); err != nil {
		t.Fatal(err)
	}
	if _, err := db.ExecContext(ctx, `INSERT INTO playlist_items (playlist_id, track_id, position) VALUES (1, 't', 1)`); err != nil {
		t.Fatalf("duplicate playlist item rejected: %v", err)
	}
	var count int
	if err := db.QueryRowContext(ctx, `SELECT COUNT(*) FROM playlist_items WHERE playlist_id = 1 AND track_id = 't'`).Scan(&count); err != nil {
		t.Fatal(err)
	}
	if count != 2 {
		t.Fatalf("playlist items = %d, want 2", count)
	}
	var onDelete string
	rows, err := db.QueryContext(ctx, `PRAGMA foreign_key_list('import_jobs')`)
	if err != nil {
		t.Fatal(err)
	}
	for rows.Next() {
		var id, seq int
		var table, from, to, onUpdate, onDeleteValue, match string
		if err := rows.Scan(&id, &seq, &table, &from, &to, &onUpdate, &onDeleteValue, &match); err != nil {
			rows.Close()
			t.Fatal(err)
		}
		if from == "dir_id" {
			onDelete = onDeleteValue
		}
	}
	rows.Close()
	if onDelete != "SET NULL" {
		t.Fatalf("import_jobs.dir_id ON DELETE = %q, want SET NULL", onDelete)
	}
	if _, err := db.ExecContext(ctx, `DELETE FROM dirs WHERE id = 2`); err != nil {
		t.Fatalf("delete directory with import job: %v", err)
	}
	if _, err := db.ExecContext(ctx, `INSERT INTO original_transfers
		(track_id, kind, target_storage, target_key, state, created_at, updated_at)
		VALUES ('t', 'move', 'local', 'originals/t/original.mp3', 'done', 0, 0)`); err != nil {
		t.Fatalf("done transfer rejected after migration: %v", err)
	}
	var dirID sql.NullInt64
	if err := db.QueryRowContext(ctx, `SELECT dir_id FROM import_jobs WHERE id = 'j'`).Scan(&dirID); err != nil {
		t.Fatal(err)
	}
	if dirID.Valid {
		t.Fatalf("import job dir_id = %d, want NULL", dirID.Int64)
	}
}
