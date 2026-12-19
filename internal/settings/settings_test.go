package settings_test

import (
	"context"
	"path/filepath"
	"strings"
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
	if c.Version != 3 || !c.Artist || !c.Album || !c.Bitrate || !c.Duration || c.AddedAt || c.Storage {
		t.Fatalf("unexpected library columns defaults: %+v", c)
	}
	o := s.OriginalsColumns
	if o.Version != 1 || !o.FileName || !o.Artist || !o.Album || !o.Size || o.Directory || !o.AddedAt {
		t.Fatalf("unexpected originals columns defaults: %+v", o)
	}
	if s.Appearance.Favicon.Icon64 != "" || s.Appearance.Favicon.Icon128 != "" || s.Appearance.Favicon.Icon300 != "" {
		t.Fatalf("favicon should default empty: %+v", s.Appearance.Favicon)
	}
	if s.Timezone != "UTC" || s.Appearance.Artwork != "" {
		t.Fatalf("unexpected timezone or artwork defaults: %+v", s)
	}
}

func TestLowMemoryDefaultsAndEffective(t *testing.T) {
	s := settings.Default()
	lm := s.LowMemory
	if lm.SequentialImport || lm.WeakPasswordHash || lm.LimitGoMemory || lm.FFmpegSingleThread || lm.SerialUploads || lm.CompactSQLite {
		t.Fatalf("low memory defaults should be off: %+v", lm)
	}
	eff := s.EffectiveLowMemory(true)
	if !eff.SequentialImport || !eff.WeakPasswordHash || !eff.LimitGoMemory || !eff.FFmpegSingleThread || !eff.SerialUploads || !eff.CompactSQLite {
		t.Fatalf("low-memory effective settings should all be on: %+v", eff)
	}
	if s.Effective(false).LowMemory != s.LowMemory {
		t.Fatal("standard effective should preserve stored values")
	}
}

func TestTimezoneValidation(t *testing.T) {
	s := settings.Default()
	for _, tz := range []string{"UTC", "Asia/Shanghai", "America/New_York"} {
		s.Timezone = tz
		if err := s.Validate(); err != nil {
			t.Fatalf("%s rejected: %v", tz, err)
		}
	}
	s.Timezone = "Mars/Olympus"
	if err := s.Validate(); err == nil {
		t.Fatal("unsupported timezone accepted")
	}
}

func TestArtworkValidation(t *testing.T) {
	s := settings.Default()
	s.Appearance.Artwork = "/media/artwork/test.png"
	if err := s.Validate(); err != nil {
		t.Fatal(err)
	}
	s.Appearance.Artwork = "https://example.com/art.png"
	if err := s.Validate(); err == nil {
		t.Fatal("external artwork url accepted")
	}
}

func TestLanguageValidation(t *testing.T) {
	s := settings.Default()
	for _, lang := range []string{"zh-CN", "en"} {
		s.Language = lang
		if err := s.Validate(); err != nil {
			t.Fatalf("%s rejected: %v", lang, err)
		}
	}
	s.Language = "fr"
	if err := s.Validate(); err == nil {
		t.Fatal("unsupported language accepted")
	}
	en := settings.DefaultForLanguage("en")
	if en.Language != "en" || !strings.Contains(en.PageInfo, "How to listen") {
		t.Fatalf("unexpected english defaults: %+v", en)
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
	if loaded.LibraryColumns.Version != 3 || loaded.LibraryColumns.Storage || loaded.LibraryColumns.AddedAt {
		t.Fatalf("legacy settings not upgraded: %+v", loaded.LibraryColumns)
	}
	if !loaded.LibraryColumns.Artist || !loaded.LibraryColumns.Album || !loaded.LibraryColumns.Bitrate || !loaded.LibraryColumns.Duration {
		t.Fatalf("legacy settings lost library columns: %+v", loaded.LibraryColumns)
	}
	if loaded.OriginalsColumns.Version != 1 || loaded.OriginalsColumns.Directory {
		t.Fatalf("originals columns not normalized: %+v", loaded.OriginalsColumns)
	}
	if loaded.Timezone != "UTC" {
		t.Fatalf("legacy timezone = %q", loaded.Timezone)
	}
}

func TestLoadMigratesVersionTwoLibraryColumns(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(ctx, filepath.Join(t.TempDir(), "tinymr.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	raw := `{"libraryColumns":{"version":2,"artist":true,"album":false,"bitrate":true,"duration":false,"addedAt":true,"storage":true}}`
	if _, err := st.DB.ExecContext(ctx, `INSERT INTO settings (key, value) VALUES (?, ?)`, settings.Key, raw); err != nil {
		t.Fatal(err)
	}
	loaded, err := settings.Load(ctx, st.DB)
	if err != nil {
		t.Fatal(err)
	}
	c := loaded.LibraryColumns
	if c.Version != 3 || !c.Artist || c.Album || !c.Bitrate || c.Duration || c.AddedAt || !c.Storage {
		t.Fatalf("version two columns not upgraded: %+v", c)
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

func TestShuffleSettingsDefaultsAndExplicitFalse(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(ctx, filepath.Join(t.TempDir(), "tinymr.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	if _, err := st.DB.ExecContext(ctx, `INSERT INTO settings (key, value) VALUES (?, ?)`, settings.Key, `{"brand":"Legacy"}`); err != nil {
		t.Fatal(err)
	}
	loaded, err := settings.Load(ctx, st.DB)
	if err != nil {
		t.Fatal(err)
	}
	if !loaded.ShuffleResetOnQueueChange || loaded.ShuffleAfter != 0 {
		t.Fatalf("legacy shuffle defaults = %+v", loaded)
	}
	loaded.ShuffleResetOnQueueChange = false
	loaded.ShuffleAfter = 7
	if err := settings.Save(ctx, st.DB, loaded); err != nil {
		t.Fatal(err)
	}
	again, err := settings.Load(ctx, st.DB)
	if err != nil {
		t.Fatal(err)
	}
	if again.ShuffleResetOnQueueChange || again.ShuffleAfter != 7 {
		t.Fatalf("explicit shuffle settings not preserved = %+v", again)
	}
	again.ShuffleAfter = -1
	if err := again.Validate(); err == nil {
		t.Fatal("negative shuffleAfter accepted")
	}
	again.ShuffleAfter = 10000
	if err := again.Validate(); err == nil {
		t.Fatal("shuffleAfter above 9999 accepted")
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
		func(s *settings.Settings) { s.Appearance.Favicon.Icon64 = "https://example.com/favicon.png" },
		func(s *settings.Settings) { s.OriginalsColumns.Version = 0 },
	}
	for i, mutate := range cases {
		s := settings.Default()
		mutate(&s)
		if err := s.Validate(); err == nil {
			t.Fatalf("case %d accepted invalid settings", i)
		}
	}
}

func TestStorageIDAllowsDigitsAfterFirstLetter(t *testing.T) {
	s := settings.Default()
	s.Storages = append(s.Storages, settings.Storage{ID: "nas_2", Type: "s3", Endpoint: "https://s3.example.com", Bucket: "bucket"})
	if err := s.Validate(); err != nil {
		t.Fatalf("valid storage id rejected: %v", err)
	}
	s.Storages[1].ID = "2nas"
	if err := s.Validate(); err == nil {
		t.Fatal("storage id starting with a digit accepted")
	}
}

func TestStorageWarningsForHTTPCredentials(t *testing.T) {
	webdav := settings.Storage{Type: "webdav", URL: "http://nas.local/dav", Username: "u", Password: "p"}
	if len(settings.StorageWarnings(webdav)) == 0 {
		t.Fatal("expected webdav http warning")
	}
	s3 := settings.Storage{Type: "s3", Endpoint: "http://s3.local", AccessKey: "a", SecretKey: "s"}
	if len(settings.StorageWarnings(s3)) == 0 {
		t.Fatal("expected s3 http warning")
	}
	if len(settings.StorageWarnings(settings.Storage{Type: "webdav", URL: "https://nas.local/dav", Username: "u"})) != 0 {
		t.Fatal("unexpected warning for https")
	}
}

func TestStorageValidationRejectsLocalTypeOnRemoteID(t *testing.T) {
	s := settings.Default()
	s.Storages = append(s.Storages, settings.Storage{ID: "remote", Type: "local"})
	if err := s.Validate(); err == nil {
		t.Fatal("accepted local type for remote id")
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
