package web

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"

	"github.com/csdeTR/tinymr/internal/settings"
)

func insertPendingDelete(t *testing.T, srv *Server, trackID, storageID, key string) int64 {
	t.Helper()
	res, err := srv.store.DB.Exec(`INSERT INTO pending_remote_deletes
		(track_id, title, storage_id, object_key, last_error, created_at, updated_at)
		VALUES (?, ?, ?, ?, '', 1, 1)`, trackID, "Track "+trackID, storageID, key)
	if err != nil {
		t.Fatal(err)
	}
	id, err := res.LastInsertId()
	if err != nil {
		t.Fatal(err)
	}
	return id
}

func pendingDeleteCount(t *testing.T, srv *Server) int {
	t.Helper()
	var count int
	if err := srv.store.DB.QueryRow(`SELECT COUNT(*) FROM pending_remote_deletes`).Scan(&count); err != nil {
		t.Fatal(err)
	}
	return count
}

func TestStorageCleanupRetryAndForce(t *testing.T) {
	srv := newTestServer(t)
	var deleted []string
	dav := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodDelete {
			deleted = append(deleted, r.URL.Path)
			w.WriteHeader(http.StatusNoContent)
			return
		}
		w.WriteHeader(http.StatusNotFound)
	}))
	defer dav.Close()

	cfg := settings.Default()
	cfg.Storages = append(cfg.Storages, settings.Storage{ID: "dav", Type: "webdav", URL: dav.URL})
	if err := settings.Save(context.Background(), srv.store.DB, cfg); err != nil {
		t.Fatal(err)
	}

	okID := insertPendingDelete(t, srv, "ok", "dav", "originals/ok/original.mp3")
	missingID := insertPendingDelete(t, srv, "missing", "gone", "originals/missing/original.mp3")
	forceID := insertPendingDelete(t, srv, "force", "dav", "originals/force/")

	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/", nil)
	srv.handleStorageCleanup(rec, req, []string{strconv.FormatInt(okID, 10), "retry"})
	if rec.Code != http.StatusOK {
		t.Fatalf("retry status = %d body %s", rec.Code, rec.Body.String())
	}
	if pendingDeleteCount(t, srv) != 2 {
		t.Fatalf("retry did not remove record")
	}
	found := false
	for _, path := range deleted {
		if strings.Contains(path, "originals/ok/original.mp3") {
			found = true
		}
	}
	if !found {
		t.Fatalf("remote delete not called: %v", deleted)
	}

	rec = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodPost, "/", nil)
	srv.handleStorageCleanup(rec, req, []string{strconv.FormatInt(missingID, 10), "retry"})
	if rec.Code != http.StatusConflict {
		t.Fatalf("missing storage status = %d body %s", rec.Code, rec.Body.String())
	}
	var lastError string
	if err := srv.store.DB.QueryRow(`SELECT last_error FROM pending_remote_deletes WHERE id = ?`, missingID).Scan(&lastError); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(lastError, "不存在") {
		t.Fatalf("last_error = %q", lastError)
	}

	rec = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodDelete, "/", nil)
	srv.handleStorageCleanup(rec, req, []string{strconv.FormatInt(forceID, 10)})
	if rec.Code != http.StatusOK {
		t.Fatalf("force status = %d body %s", rec.Code, rec.Body.String())
	}
	if pendingDeleteCount(t, srv) != 1 {
		t.Fatalf("force did not remove record")
	}
}
