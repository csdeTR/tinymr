package web

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"runtime"
	"testing"

	"github.com/csdeTR/tinymr/internal/config"
	"github.com/csdeTR/tinymr/internal/settings"
	"github.com/csdeTR/tinymr/internal/store"
)

func newLowMemoryTestServer(t *testing.T) *Server {
	t.Helper()
	ctx := context.Background()
	dataDir := t.TempDir()
	st, err := store.Open(ctx, filepath.Join(dataDir, "tinymr.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	cfg := config.Default()
	cfg.DataDir = dataDir
	if err := cfg.EnsureDirs(); err != nil {
		t.Fatal(err)
	}
	return NewWithOptions(cfg, st, Options{LowMemory: true, MemoryLimitBytes: 64 << 20})
}

func TestLowMemorySettingsAreLocked(t *testing.T) {
	srv := newLowMemoryTestServer(t)
	admin := setupAdmin(t, srv)
	res := httptest.NewRecorder()
	srv.Handler().ServeHTTP(res, jsonRequest(http.MethodPatch, "/api/admin/settings", []byte(`{
		"lowMemory": {
			"sequentialImport": false,
			"weakPasswordHash": false,
			"limitGoMemory": false,
			"ffmpegSingleThread": false,
			"serialUploads": false,
			"compactSqlite": false
		},
		"brand": "Locked"
	}`), admin))
	if res.Code != http.StatusOK {
		t.Fatalf("PATCH status = %d body=%s", res.Code, res.Body.String())
	}
	var payload struct {
		Settings  settings.Settings `json:"settings"`
		LowMemory struct {
			Active           bool   `json:"active"`
			MemoryLimitBytes uint64 `json:"memoryLimitBytes"`
		} `json:"lowMemory"`
	}
	if err := json.Unmarshal(res.Body.Bytes(), &payload); err != nil {
		t.Fatal(err)
	}
	lm := payload.Settings.LowMemory
	if !lm.SequentialImport || !lm.WeakPasswordHash || !lm.LimitGoMemory || !lm.FFmpegSingleThread || !lm.SerialUploads || !lm.CompactSQLite {
		t.Fatalf("effective low-memory settings = %+v", lm)
	}
	if !payload.LowMemory.Active || payload.LowMemory.MemoryLimitBytes != 64<<20 {
		t.Fatalf("low-memory meta = %+v", payload.LowMemory)
	}
	stored, err := settings.Load(context.Background(), srv.store.DB)
	if err != nil {
		t.Fatal(err)
	}
	if stored.LowMemory != (settings.LowMemorySettings{}) {
		t.Fatalf("stored preferences overwritten: %+v", stored.LowMemory)
	}
	if stored.Brand != "Locked" {
		t.Fatalf("brand = %q", stored.Brand)
	}
}

func TestLowMemoryHealthAndBootstrap(t *testing.T) {
	srv := newLowMemoryTestServer(t)
	rec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/health", nil))
	var health struct {
		LowMemory bool `json:"lowMemory"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &health); err != nil {
		t.Fatal(err)
	}
	if !health.LowMemory {
		t.Fatal("health lowMemory = false")
	}
	admin := setupAdmin(t, srv)
	srv.version = "1.0.3-test"
	rec = getJSON(t, srv, "/api/bootstrap", admin)
	var boot struct {
		Version   string `json:"version"`
		Arch      string `json:"arch"`
		LowMemory struct {
			Active           bool   `json:"active"`
			MemoryLimitBytes uint64 `json:"memoryLimitBytes"`
		} `json:"lowMemory"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &boot); err != nil {
		t.Fatal(err)
	}
	if !boot.LowMemory.Active || boot.LowMemory.MemoryLimitBytes != 64<<20 {
		t.Fatalf("bootstrap lowMemory = %+v", boot.LowMemory)
	}
	if boot.Version != "1.0.3-test" || boot.Arch != runtime.GOARCH {
		t.Fatalf("bootstrap version=%q arch=%q", boot.Version, boot.Arch)
	}
}
