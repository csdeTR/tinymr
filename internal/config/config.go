package config

import (
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

const DefaultPath = "data/config.json"

type Config struct {
	Listen      string `json:"listen"`
	DataDir     string `json:"data_dir"`
	FFmpeg      string `json:"ffmpeg"`
	FFprobe     string `json:"ffprobe"`
	LogLevel    string `json:"log_level"`
	TrustProxy  bool   `json:"trust_proxy"`
	MaxUploadMB int64  `json:"max_upload_mb"`
}

func Default() Config {
	return Config{
		Listen:      "0.0.0.0:6044",
		DataDir:     "data",
		FFmpeg:      "ffmpeg",
		FFprobe:     "ffprobe",
		LogLevel:    "info",
		TrustProxy:  false,
		MaxUploadMB: 1024,
	}
}

func Load(path string) (Config, error) {
	return LoadWithBase(path, "")
}

func LoadWithBase(path, baseDir string) (Config, error) {
	if path == "" {
		if baseDir != "" {
			path = filepath.Join(baseDir, "data", "config.json")
		} else {
			path = DefaultPath
		}
	}

	cfg := Default()
	data, err := os.ReadFile(path)
	switch {
	case err == nil:
		if err := json.Unmarshal(data, &cfg); err != nil {
			return Config{}, fmt.Errorf("parse %s: %w", path, err)
		}
	case errors.Is(err, os.ErrNotExist):
		if err := write(path, cfg); err != nil {
			return Config{}, err
		}
	default:
		return Config{}, fmt.Errorf("read %s: %w", path, err)
	}

	applyEnv(&cfg)
	if baseDir != "" && !filepath.IsAbs(cfg.DataDir) {
		cfg.DataDir = filepath.Clean(filepath.Join(baseDir, cfg.DataDir))
	}
	if err := cfg.Validate(); err != nil {
		return Config{}, err
	}
	return cfg, nil
}

func write(path string, cfg Config) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return fmt.Errorf("create config directory: %w", err)
	}
	data, err := json.MarshalIndent(cfg, "", "  ")
	if err != nil {
		return err
	}
	data = append(data, '\n')
	if err := os.WriteFile(path, data, 0o600); err != nil {
		return fmt.Errorf("write %s: %w", path, err)
	}
	return nil
}

func applyEnv(cfg *Config) {
	if v := strings.TrimSpace(os.Getenv("TINYMR_LISTEN")); v != "" {
		cfg.Listen = v
	}
	if v := strings.TrimSpace(os.Getenv("TINYMR_DATA_DIR")); v != "" {
		cfg.DataDir = v
	}
	if v := strings.TrimSpace(os.Getenv("TINYMR_FFMPEG")); v != "" {
		cfg.FFmpeg = v
	}
	if v := strings.TrimSpace(os.Getenv("TINYMR_FFPROBE")); v != "" {
		cfg.FFprobe = v
	}
	if v := strings.TrimSpace(os.Getenv("TINYMR_LOG_LEVEL")); v != "" {
		cfg.LogLevel = v
	}
	if v := strings.TrimSpace(os.Getenv("TINYMR_MAX_UPLOAD_MB")); v != "" {
		if n, err := strconv.ParseInt(v, 10, 64); err == nil {
			cfg.MaxUploadMB = n
		}
	}
	if v := strings.TrimSpace(os.Getenv("TINYMR_TRUST_PROXY")); v != "" {
		cfg.TrustProxy = v == "1" || strings.EqualFold(v, "true")
	}
}

func (c Config) Validate() error {
	if _, _, err := net.SplitHostPort(c.Listen); err != nil {
		return fmt.Errorf("invalid listen address: %w", err)
	}
	if strings.TrimSpace(c.DataDir) == "" {
		return errors.New("data_dir is required")
	}
	if strings.TrimSpace(c.FFmpeg) == "" || strings.TrimSpace(c.FFprobe) == "" {
		return errors.New("ffmpeg and ffprobe are required")
	}
	switch c.LogLevel {
	case "debug", "info", "warn", "error":
	default:
		return fmt.Errorf("invalid log_level %q", c.LogLevel)
	}
	if c.MaxUploadMB < 1 || c.MaxUploadMB > 10240 {
		return fmt.Errorf("max_upload_mb must be between 1 and 10240")
	}
	return nil
}

func (c Config) EnsureDirs() error {
	if err := os.MkdirAll(c.DataDir, 0o700); err != nil {
		return fmt.Errorf("create data dir: %w", err)
	}
	if err := os.Chmod(c.DataDir, 0o700); err != nil {
		return fmt.Errorf("restrict data dir: %w", err)
	}
	for _, name := range []string{"incoming", "library", "originals", "assets", "tmp"} {
		dir := filepath.Join(c.DataDir, name)
		if err := os.MkdirAll(dir, 0o700); err != nil {
			return fmt.Errorf("create %s: %w", name, err)
		}
		if err := os.Chmod(dir, 0o700); err != nil {
			return fmt.Errorf("restrict %s: %w", name, err)
		}
	}
	return nil
}

func (c Config) DBPath() string {
	return filepath.Join(c.DataDir, "tinymr.db")
}
