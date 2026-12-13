package web

import (
	"context"
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"testing"
)

func TestImportDeleteRecycleConflict(t *testing.T) {
	srv := newTestServer(t)
	admin := setupAdmin(t, srv)
	incoming := filepath.Join(srv.cfg.DataDir, "incoming")
	if err := os.MkdirAll(incoming, 0o755); err != nil {
		t.Fatal(err)
	}
	current := filepath.Join(incoming, "a.mp3")
	failed := filepath.Join(incoming, "a.mp3.failed")
	if err := os.WriteFile(current, []byte("new"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(failed, []byte("old"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := srv.store.DB.ExecContext(context.Background(), `INSERT INTO import_jobs
		(id, source_path, original_name, status, progress, size_bytes, created_at, updated_at)
		VALUES ('fail-conflict', ?, 'a.mp3', 'failed', 0, 1, 1, 1)`, failed); err != nil {
		t.Fatal(err)
	}
	rec := postJSON(t, srv, "/api/admin/import/delete", map[string]any{
		"ids": []string{"fail-conflict"}, "mode": "recycle",
	}, admin)
	if rec.Code != http.StatusConflict {
		t.Fatalf("status = %d body=%s", rec.Code, rec.Body.String())
	}
	var body struct {
		Error struct {
			Code string `json:"code"`
		} `json:"error"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	if body.Error.Code != "recycle_target_exists" {
		t.Fatalf("code = %q", body.Error.Code)
	}
	content, err := os.ReadFile(current)
	if err != nil {
		t.Fatal(err)
	}
	if string(content) != "new" {
		t.Fatalf("existing file overwritten: %q", content)
	}
	if _, err := os.Stat(failed); err != nil {
		t.Fatalf("failed source removed: %v", err)
	}
}
