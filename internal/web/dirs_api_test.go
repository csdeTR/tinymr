package web

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
)

func TestDirectoryAPIParentConstraints(t *testing.T) {
	srv := newTestServer(t)
	admin := setupAdmin(t, srv)

	rec := postJSON(t, srv, "/api/admin/dirs", map[string]any{"name": "RootOnly"}, admin)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("root create status = %d body=%s", rec.Code, rec.Body.String())
	}
	var errBody struct {
		Error struct {
			Code string `json:"code"`
		} `json:"error"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &errBody); err != nil {
		t.Fatal(err)
	}
	if errBody.Error.Code != "dir_parent_required" {
		t.Fatalf("root create code = %q", errBody.Error.Code)
	}

	rec = postJSON(t, srv, "/api/admin/dirs", map[string]any{"name": "BadParent", "parentId": 99999}, admin)
	if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), `"dir_parent_invalid"`) {
		t.Fatalf("missing parent status = %d body=%s", rec.Code, rec.Body.String())
	}

	rec = getJSON(t, srv, "/api/admin/dirs", admin)
	var dirs struct {
		Dirs []struct {
			ID     int64 `json:"id"`
			System bool  `json:"system"`
		} `json:"dirs"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &dirs); err != nil {
		t.Fatal(err)
	}
	var defaultID int64
	for _, dir := range dirs.Dirs {
		if dir.System {
			defaultID = dir.ID
		}
	}
	if defaultID == 0 {
		t.Fatal("system directory missing")
	}
	rec = postJSON(t, srv, "/api/admin/dirs", map[string]any{"name": "Child", "parentId": defaultID}, admin)
	if rec.Code != http.StatusOK {
		t.Fatalf("child create status = %d body=%s", rec.Code, rec.Body.String())
	}
	var created struct {
		Dir struct {
			ID int64 `json:"id"`
		} `json:"dir"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &created); err != nil {
		t.Fatal(err)
	}
	req := jsonRequest(http.MethodPatch, "/api/admin/dirs/"+strconv.FormatInt(created.Dir.ID, 10), []byte(`{"name":"Child","parentId":null}`), admin)
	rec = httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, req)
	if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), `"dir_parent_required"`) {
		t.Fatalf("move to root status = %d body=%s", rec.Code, rec.Body.String())
	}
}
