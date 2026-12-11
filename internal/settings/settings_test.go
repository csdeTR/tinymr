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
}

func TestLibraryDisplayDefaults(t *testing.T) {
	d := settings.Default().LibraryDisplay
	if d == nil || !d.Artist || !d.Duration || d.Bitrate || d.Added || d.Version != 1 {
		t.Fatalf("unexpected library display defaults: %+v", d)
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
