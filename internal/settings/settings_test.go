package settings_test

import (
	"context"
	"path/filepath"
	"testing"

	"github.com/csdeTR/tinymr/internal/settings"
	"github.com/csdeTR/tinymr/internal/store"
)

func TestDefaultsValidate(t *testing.T) {
	s := settings.Default()
	if err := s.Validate(); err != nil {
		t.Fatal(err)
	}
	if s.Brand == "" || len(s.Storages) != 1 || s.Storages[0].ID != "local" {
		t.Fatalf("unexpected defaults: %+v", s)
	}
	c := s.LibraryColumns
	if c.Version != 1 || !c.Artist || !c.Album || !c.Bitrate || !c.Duration || !c.AddedAt {
		t.Fatalf("unexpected library columns defaults: %+v", c)
	}
}

func TestLoadMigratesLibraryColumns(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(ctx, filepath.Join(t.TempDir(), "tinymr.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	if _, err := st.DB.ExecContext(ctx, `INSERT INTO settings (key, value) VALUES (?, ?)`, settings.Key, `{"brand":"Old"}`); err != nil {
		t.Fatal(err)
	}
	loaded, err := settings.Load(ctx, st.DB)
	if err != nil {
		t.Fatal(err)
	}
	if !loaded.LibraryColumns.Artist || !loaded.LibraryColumns.Album || !loaded.LibraryColumns.Bitrate || !loaded.LibraryColumns.Duration || !loaded.LibraryColumns.AddedAt {
		t.Fatalf("legacy settings lost library columns: %+v", loaded.LibraryColumns)
	}
}

func TestLoadSave(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(ctx, filepath.Join(t.TempDir(), "tinymr.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	loaded, err := settings.Load(ctx, st.DB)
	if err != nil {
		t.Fatal(err)
	}
	if loaded.CacheSeconds != 180 {
		t.Fatalf("cache seconds = %d", loaded.CacheSeconds)
	}

	loaded.Brand = "Test Radio"
	loaded.CacheSeconds = 600
	if err := settings.Save(ctx, st.DB, loaded); err != nil {
		t.Fatal(err)
	}
	again, err := settings.Load(ctx, st.DB)
	if err != nil {
		t.Fatal(err)
	}
	if again.Brand != "Test Radio" || again.CacheSeconds != 600 {
		t.Fatalf("settings not persisted: %+v", again)
	}
}

func TestCacheExtendedValidation(t *testing.T) {
	s := settings.Default()
	if s.CacheExtended {
		t.Fatal("cache extended should default to false")
	}
	s.CacheSeconds = 600
	if err := s.Validate(); err != nil {
		t.Fatal(err)
	}
	s.CacheSeconds = 601
	if err := s.Validate(); err == nil {
		t.Fatal("cache window above 600 without extended was accepted")
	}
	s.CacheExtended = true
	if err := s.Validate(); err != nil {
		t.Fatal(err)
	}
	s.CacheSeconds = 3601
	if err := s.Validate(); err == nil {
		t.Fatal("cache window above 3600 was accepted")
	}
}

func TestLoadMigratesExtendedCache(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(ctx, filepath.Join(t.TempDir(), "tinymr.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	if _, err := st.DB.ExecContext(ctx, `INSERT INTO settings (key, value) VALUES (?, ?)`, settings.Key, `{"cacheSeconds":1800}`); err != nil {
		t.Fatal(err)
	}
	loaded, err := settings.Load(ctx, st.DB)
	if err != nil {
		t.Fatal(err)
	}
	if loaded.CacheSeconds != 1800 || !loaded.CacheExtended {
		t.Fatalf("legacy cache window not migrated: %+v", loaded)
	}
}

func TestValidationRanges(t *testing.T) {
	cases := []func(*settings.Settings){
		func(s *settings.Settings) { s.CacheSeconds = 10 },
		func(s *settings.Settings) { s.IdleWakePx = 10 },
		func(s *settings.Settings) { s.DisplayOrder = "sideways" },
		func(s *settings.Settings) { s.Storages[0].ID = "Bad-ID" },
	}
	for i, mutate := range cases {
		s := settings.Default()
		mutate(&s)
		if err := s.Validate(); err == nil {
			t.Fatalf("case %d accepted invalid settings", i)
		}
	}
}

func TestPublicHidesStorageSecrets(t *testing.T) {
	s := settings.Default()
	s.Storages = append(s.Storages, settings.Storage{ID: "remote", Type: "s3", SecretKey: "secret"})
	public := settings.Public(s)
	if _, ok := public["storages"]; ok {
		t.Fatal("storages leaked")
	}
	if _, ok := public["keepOriginalStorage"]; ok {
		t.Fatal("storage reference leaked")
	}
}
