package config

import (
	"os"
	"path/filepath"
	"runtime"
	"testing"
)

func TestLoadCreatesDefaults(t *testing.T) {
	path := filepath.Join(t.TempDir(), "data", "config.json")
	cfg, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Listen != "0.0.0.0:6044" || cfg.DataDir != "data" || cfg.MaxUploadMB != 1024 {
		t.Fatalf("unexpected defaults: %+v", cfg)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if runtime.GOOS != "windows" && info.Mode().Perm() != 0o600 {
		t.Fatalf("config mode = %o, want 600", info.Mode().Perm())
	}
}

func TestLoadEnvironmentOverride(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.json")
	t.Setenv("TINYMR_LISTEN", "127.0.0.1:9000")
	t.Setenv("TINYMR_MAX_UPLOAD_MB", "64")
	cfg, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Listen != "127.0.0.1:9000" || cfg.MaxUploadMB != 64 {
		t.Fatalf("env override not applied: %+v", cfg)
	}
}

func TestLoadCorrectsExistingConfigPermissions(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("permissions are not enforced on windows")
	}
	path := filepath.Join(t.TempDir(), "config.json")
	if err := os.WriteFile(path, []byte("{}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := Load(path); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o600 {
		t.Fatalf("existing config mode = %o, want 600", info.Mode().Perm())
	}
}

func TestLoadRejectsInvalidEnvironmentValues(t *testing.T) {
	t.Setenv("TINYMR_MAX_UPLOAD_MB", "large")
	if _, err := Load(filepath.Join(t.TempDir(), "config.json")); err == nil {
		t.Fatal("invalid TINYMR_MAX_UPLOAD_MB accepted")
	}
	t.Setenv("TINYMR_MAX_UPLOAD_MB", "")
	t.Setenv("TINYMR_TRUST_PROXY", "sometimes")
	if _, err := Load(filepath.Join(t.TempDir(), "config.json")); err == nil {
		t.Fatal("invalid TINYMR_TRUST_PROXY accepted")
	}
}

func TestLoadWithBaseResolvesRelativeDataDir(t *testing.T) {
	base := t.TempDir()
	path := filepath.Join(base, "data", "config.json")
	cfg, err := LoadWithBase("", base)
	if err != nil {
		t.Fatal(err)
	}
	want := filepath.Join(base, "data")
	if cfg.DataDir != want {
		t.Fatalf("DataDir = %q, want %q", cfg.DataDir, want)
	}
	if _, err := os.Stat(path); err != nil {
		t.Fatal(err)
	}
	t.Setenv("TINYMR_DATA_DIR", "custom")
	cfg, err = LoadWithBase(path, base)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.DataDir != filepath.Join(base, "custom") {
		t.Fatalf("env relative DataDir = %q", cfg.DataDir)
	}
	absolute := filepath.Join(base, "absolute")
	t.Setenv("TINYMR_DATA_DIR", absolute)
	cfg, err = LoadWithBase(path, base)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.DataDir != absolute {
		t.Fatalf("env absolute DataDir = %q", cfg.DataDir)
	}
}

func TestEnsureDirsRestrictsPermissions(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("permissions are not enforced on windows")
	}
	root := filepath.Join(t.TempDir(), "data")
	cfg := Default()
	cfg.DataDir = root
	if err := cfg.EnsureDirs(); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{root, filepath.Join(root, "library"), filepath.Join(root, "tmp")} {
		info, err := os.Stat(path)
		if err != nil {
			t.Fatal(err)
		}
		if info.Mode().Perm() != 0o700 {
			t.Fatalf("%s mode = %o, want 700", path, info.Mode().Perm())
		}
	}
}

func TestValidateRejectsBadValues(t *testing.T) {
	cfg := Default()
	cfg.Listen = "bad"
	if err := cfg.Validate(); err == nil {
		t.Fatal("expected invalid listen address")
	}
	cfg = Default()
	cfg.LogLevel = "verbose"
	if err := cfg.Validate(); err == nil {
		t.Fatal("expected invalid log level")
	}
}
