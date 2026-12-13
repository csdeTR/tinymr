package web

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/csdeTR/tinymr/internal/catalog"
	"github.com/csdeTR/tinymr/internal/config"
	"github.com/csdeTR/tinymr/internal/settings"
	"github.com/csdeTR/tinymr/internal/store"
)

func newResetTestServer(t *testing.T) *Server {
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
	return New(cfg, st)
}

func setupTestAdmin(t *testing.T, srv *Server, storages []settings.Storage) *http.Cookie {
	t.Helper()
	rec := postJSON(t, srv, "/api/admin/setup", setupRequest{
		Username: "admin",
		Password: "tinyradio",
		Brand:    "Reset Test",
		Language: "zh-CN",
		Storages: storages,
	}, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("setup status = %d body=%s", rec.Code, rec.Body.String())
	}
	cookies := rec.Result().Cookies()
	if len(cookies) == 0 {
		t.Fatal("admin cookie missing")
	}
	return cookies[0]
}

func seedResetContent(t *testing.T, srv *Server) {
	t.Helper()
	ctx := context.Background()
	dir, err := srv.catalog.CreateDir(ctx, nil, "A")
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UnixMilli()
	track := catalog.Track{
		ID: "t1", DirID: dir.ID, Title: "Song", DurationMS: 4000, Bitrate: 128,
		SampleRate: 48000, Channels: 2, SegmentCount: 1,
		Segments:    []catalog.Segment{{Name: "seg_00000.m4s", DurationMS: 4000}},
		LibraryPath: "A/t1", CreatedAt: now, UpdatedAt: now,
		OriginalName: "song.mp3", OriginalStorage: "local", OriginalKey: "t1/original.mp3",
	}
	if err := srv.catalog.CreateTrack(ctx, track); err != nil {
		t.Fatal(err)
	}
	if _, err := srv.catalog.CreatePlaylist(ctx, "List"); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{
		filepath.Join(srv.cfg.DataDir, "library", "A", "t1", "index.m3u8"),
		filepath.Join(srv.cfg.DataDir, "originals", "t1", "original.mp3"),
		filepath.Join(srv.cfg.DataDir, "incoming", "song.mp3"),
		filepath.Join(srv.cfg.DataDir, "assets", "custom.css"),
		filepath.Join(srv.cfg.DataDir, "tmp", "job.tmp"),
	} {
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte("x"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := srv.store.DB.ExecContext(ctx, `INSERT INTO queue_items (position, track_id, title) VALUES (0, 't1', 'Song')`); err != nil {
		t.Fatal(err)
	}
	if _, err := srv.store.DB.ExecContext(ctx, `UPDATE playhead SET track_id = 't1'`); err != nil {
		t.Fatal(err)
	}
}

func countRows(t *testing.T, srv *Server, table string) int {
	t.Helper()
	var n int
	if err := srv.store.DB.QueryRow(`SELECT COUNT(*) FROM ` + table).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func TestFactoryResetRejectsBadInput(t *testing.T) {
	srv := newResetTestServer(t)
	cookie := setupTestAdmin(t, srv, []settings.Storage{{ID: "local", Type: "local", Builtin: true}})
	seedResetContent(t, srv)

	rec := postJSON(t, srv, "/api/admin/factory-reset", map[string]any{
		"password": "tinyradio", "confirm": "reset",
	}, cookie)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("bad confirm status = %d", rec.Code)
	}
	rec = postJSON(t, srv, "/api/admin/factory-reset", map[string]any{
		"password": "wrong", "confirm": "RESET",
	}, cookie)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("bad password status = %d", rec.Code)
	}
	if got := countRows(t, srv, "tracks"); got != 1 {
		t.Fatalf("tracks after rejected reset = %d", got)
	}
	if _, err := os.Stat(filepath.Join(srv.cfg.DataDir, "library", "A", "t1", "index.m3u8")); err != nil {
		t.Fatalf("library file removed by rejected reset: %v", err)
	}
}

func TestFactoryResetClearsEverything(t *testing.T) {
	srv := newResetTestServer(t)
	cookie := setupTestAdmin(t, srv, []settings.Storage{{ID: "local", Type: "local", Builtin: true}})
	seedResetContent(t, srv)

	rec := postJSON(t, srv, "/api/admin/factory-reset", map[string]any{
		"password": "tinyradio", "confirm": "RESET", "purgeLocalOriginals": true,
	}, cookie)
	if rec.Code != http.StatusOK {
		t.Fatalf("reset status = %d body=%s", rec.Code, rec.Body.String())
	}
	for _, table := range []string{"tracks", "dirs", "playlists", "playlist_items", "queue_items", "history", "import_jobs", "settings", "sessions", "storage_retirements"} {
		if got := countRows(t, srv, table); got != 0 {
			t.Fatalf("%s rows after reset = %d", table, got)
		}
	}
	if got := countRows(t, srv, "playhead"); got != 1 {
		t.Fatalf("playhead rows = %d", got)
	}
	for _, name := range []string{"library", "originals", "incoming", "assets", "tmp"} {
		entries, err := os.ReadDir(filepath.Join(srv.cfg.DataDir, name))
		if err != nil {
			t.Fatalf("read %s: %v", name, err)
		}
		if len(entries) != 0 {
			t.Fatalf("%s not empty: %v", name, entries)
		}
	}
	if _, _, err := srv.store.AdminCredentials(context.Background()); err == nil {
		t.Fatal("admin credentials still readable after reset")
	}
	if len(rec.Result().Cookies()) == 0 || rec.Result().Cookies()[0].MaxAge >= 0 {
		t.Fatalf("cookie not cleared: %+v", rec.Result().Cookies())
	}
}

func TestFactoryResetKeepsOriginalsWhenNotPurged(t *testing.T) {
	srv := newResetTestServer(t)
	cookie := setupTestAdmin(t, srv, []settings.Storage{{ID: "local", Type: "local", Builtin: true}})
	seedResetContent(t, srv)

	rec := postJSON(t, srv, "/api/admin/factory-reset", map[string]any{
		"password": "tinyradio", "confirm": "RESET", "purgeLocalOriginals": false,
	}, cookie)
	if rec.Code != http.StatusOK {
		t.Fatalf("reset status = %d body=%s", rec.Code, rec.Body.String())
	}
	if _, err := os.Stat(filepath.Join(srv.cfg.DataDir, "originals", "t1", "original.mp3")); err != nil {
		t.Fatalf("originals should be kept: %v", err)
	}
	for _, name := range []string{"library", "incoming", "assets", "tmp"} {
		entries, err := os.ReadDir(filepath.Join(srv.cfg.DataDir, name))
		if err != nil {
			t.Fatalf("read %s: %v", name, err)
		}
		if len(entries) != 0 {
			t.Fatalf("%s not empty: %v", name, entries)
		}
	}
}

func TestFactoryResetRemoteFailureKeepsData(t *testing.T) {
	srv := newResetTestServer(t)
	cookie := setupTestAdmin(t, srv, []settings.Storage{
		{ID: "local", Type: "local", Builtin: true},
		{ID: "dav", Name: "DAV", Type: "webdav", URL: "http://127.0.0.1:1/dav/"},
	})
	seedResetContent(t, srv)

	rec := postJSON(t, srv, "/api/admin/factory-reset", map[string]any{
		"password": "tinyradio", "confirm": "RESET", "purgeRemoteOriginals": true,
	}, cookie)
	if rec.Code != http.StatusOK {
		t.Fatalf("remote failure status = %d body=%s", rec.Code, rec.Body.String())
	}
	var body struct {
		Warnings []string `json:"warnings"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	if len(body.Warnings) == 0 {
		t.Fatal("expected remote purge warning")
	}
	if got := countRows(t, srv, "tracks"); got != 0 {
		t.Fatalf("tracks after reset = %d", got)
	}
	if got := countRows(t, srv, "settings"); got != 0 {
		t.Fatalf("settings after reset = %d", got)
	}
	if _, err := os.Stat(filepath.Join(srv.cfg.DataDir, "library", "A", "t1", "index.m3u8")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("library file survived reset: %v", err)
	}
}
