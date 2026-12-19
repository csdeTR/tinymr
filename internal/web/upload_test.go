package web

import (
	"bytes"
	"encoding/json"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

type uploadPart struct {
	field string
	name  string
	data  []byte
}

func multipartUploadRequest(t *testing.T, path string, parts []uploadPart, cookie *http.Cookie) *http.Request {
	t.Helper()
	var buf bytes.Buffer
	mw := multipart.NewWriter(&buf)
	for _, part := range parts {
		writer, err := mw.CreateFormFile(part.field, part.name)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := writer.Write(part.data); err != nil {
			t.Fatal(err)
		}
	}
	if err := mw.Close(); err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest(http.MethodPost, path, &buf)
	req.Header.Set("Content-Type", mw.FormDataContentType())
	req.Header.Set("X-TMR-CSRF", "1")
	if cookie != nil {
		req.AddCookie(cookie)
	}
	return req
}

func TestUploadStreamsFilesAndDeduplicates(t *testing.T) {
	srv := newTestServer(t)
	admin := setupAdmin(t, srv)
	parts := []uploadPart{
		{field: "files", name: "first.mp3", data: []byte("first-audio")},
		{field: "file", name: "second.flac", data: []byte("second-audio")},
	}
	res := httptest.NewRecorder()
	srv.Handler().ServeHTTP(res, multipartUploadRequest(t, "/api/admin/upload", parts, admin))
	if res.Code != http.StatusOK {
		t.Fatalf("upload status = %d body=%s", res.Code, res.Body.String())
	}
	var body struct {
		Uploaded []string `json:"uploaded"`
	}
	if err := json.Unmarshal(res.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	if len(body.Uploaded) != 2 || body.Uploaded[0] != "first.mp3" || body.Uploaded[1] != "second.flac" {
		t.Fatalf("uploaded = %v", body.Uploaded)
	}
	if raw, err := os.ReadFile(filepath.Join(srv.cfg.DataDir, "incoming", "first.mp3")); err != nil || string(raw) != "first-audio" {
		t.Fatalf("first content = %q err=%v", raw, err)
	}
	res = httptest.NewRecorder()
	srv.Handler().ServeHTTP(res, multipartUploadRequest(t, "/api/admin/upload", []uploadPart{
		{field: "files", name: "first.mp3", data: []byte("duplicate")},
	}, admin))
	if res.Code != http.StatusOK {
		t.Fatalf("duplicate upload status = %d body=%s", res.Code, res.Body.String())
	}
	if err := json.Unmarshal(res.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	if len(body.Uploaded) != 1 || body.Uploaded[0] == "first.mp3" || !strings.HasPrefix(body.Uploaded[0], "first-") {
		t.Fatalf("duplicate uploaded = %v", body.Uploaded)
	}
}

func TestUploadRejectsUnsupportedTypeWithoutTempFiles(t *testing.T) {
	srv := newTestServer(t)
	admin := setupAdmin(t, srv)
	res := httptest.NewRecorder()
	srv.Handler().ServeHTTP(res, multipartUploadRequest(t, "/api/admin/upload", []uploadPart{
		{field: "files", name: "notes.txt", data: []byte("not audio")},
	}, admin))
	if res.Code != http.StatusBadRequest {
		t.Fatalf("status = %d body=%s", res.Code, res.Body.String())
	}
	leftovers, err := filepath.Glob(filepath.Join(srv.cfg.DataDir, "incoming", ".upload-*"))
	if err != nil {
		t.Fatal(err)
	}
	if len(leftovers) != 0 {
		t.Fatalf("temp files left: %v", leftovers)
	}
}

func TestUploadRejectsOversizedPart(t *testing.T) {
	srv := newTestServer(t)
	admin := setupAdmin(t, srv)
	srv.cfg.MaxUploadMB = 1
	res := httptest.NewRecorder()
	srv.Handler().ServeHTTP(res, multipartUploadRequest(t, "/api/admin/upload", []uploadPart{
		{field: "files", name: "large.mp3", data: bytes.Repeat([]byte{0x55}, 2<<20)},
	}, admin))
	if res.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("status = %d body=%s", res.Code, res.Body.String())
	}
	leftovers, err := filepath.Glob(filepath.Join(srv.cfg.DataDir, "incoming", ".upload-*"))
	if err != nil {
		t.Fatal(err)
	}
	if len(leftovers) != 0 {
		t.Fatalf("temp files left: %v", leftovers)
	}
}
