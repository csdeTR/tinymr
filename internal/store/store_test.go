package store

import (
	"context"
	"path/filepath"
	"testing"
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

	for _, table := range []string{"dirs", "tracks", "playlists", "playhead", "settings", "sessions", "import_jobs", "originals_staging"} {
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
	if migrations != 2 {
		t.Fatalf("applied migrations = %d, want 2", migrations)
	}
	var dirColumn int
	if err := st.DB.QueryRowContext(ctx, `SELECT COUNT(*) FROM pragma_table_info('import_jobs') WHERE name = 'dir_id'`).Scan(&dirColumn); err != nil {
		t.Fatal(err)
	}
	if dirColumn != 1 {
		t.Fatal("import_jobs.dir_id missing after migration")
	}
}
