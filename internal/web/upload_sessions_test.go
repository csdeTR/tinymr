package web

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
)

func uploadChunkRequest(method, path string, body []byte, cookie *http.Cookie) *http.Request {
	req := httptest.NewRequest(method, path, bytes.NewReader(body))
	req.Header.Set("X-TMR-CSRF", "1")
	req.Header.Set("Content-Type", "application/octet-stream")
	if cookie != nil {
		req.AddCookie(cookie)
	}
	return req
}

func TestChunkedUploadResumeAndComplete(t *testing.T) {
	srv := newTestServer(t)
	admin := setupAdmin(t, srv)

	size := int64(9 << 20)
	chunk := int64(4 << 20)
	body, _ := json.Marshal(map[string]any{
		"fileName":    "resume.mp3",
		"sizeBytes":   size,
		"chunkSize":   chunk,
		"fingerprint": "resume.mp3:9:1",
	})
	res := httptest.NewRecorder()
	srv.Handler().ServeHTTP(res, jsonRequest("POST", "/api/admin/upload/session", body, admin))
	if res.Code != http.StatusOK {
		t.Fatalf("create status=%d body=%s", res.Code, res.Body.String())
	}
	var created struct {
		ID          string `json:"id"`
		TotalChunks int    `json:"totalChunks"`
	}
	if err := json.Unmarshal(res.Body.Bytes(), &created); err != nil {
		t.Fatal(err)
	}
	if created.TotalChunks != 3 {
		t.Fatalf("totalChunks=%d", created.TotalChunks)
	}
	last := bytes.Repeat([]byte{0x33}, int(1<<20))
	res = httptest.NewRecorder()
	srv.Handler().ServeHTTP(res, uploadChunkRequest("PUT", "/api/admin/upload/session/"+created.ID+"/chunk?index=2", last, admin))
	if res.Code != http.StatusOK {
		t.Fatalf("last chunk status=%d body=%s", res.Code, res.Body.String())
	}
	res = httptest.NewRecorder()
	srv.Handler().ServeHTTP(res, uploadChunkRequest("GET", "/api/admin/upload/session/"+created.ID, nil, admin))
	if res.Code != http.StatusOK {
		t.Fatalf("get status=%d body=%s", res.Code, res.Body.String())
	}
	var status struct {
		Received []int `json:"received"`
	}
	if err := json.Unmarshal(res.Body.Bytes(), &status); err != nil {
		t.Fatal(err)
	}
	if len(status.Received) != 1 || status.Received[0] != 2 {
		t.Fatalf("received=%v", status.Received)
	}
	first := bytes.Repeat([]byte{0x11}, int(chunk))
	second := bytes.Repeat([]byte{0x22}, int(chunk))
	for _, item := range []struct {
		index int
		data  []byte
	}{{0, first}, {1, second}, {0, first}} {
		res = httptest.NewRecorder()
		path := "/api/admin/upload/session/" + created.ID + "/chunk?index=" + string(rune('0'+item.index))
		srv.Handler().ServeHTTP(res, uploadChunkRequest("PUT", path, item.data, admin))
		if res.Code != http.StatusOK {
			t.Fatalf("chunk %d status=%d body=%s", item.index, res.Code, res.Body.String())
		}
	}
	res = httptest.NewRecorder()
	srv.Handler().ServeHTTP(res, jsonRequest("POST", "/api/admin/upload/session/"+created.ID+"/complete", []byte(`{}`), admin))
	if res.Code != http.StatusOK {
		t.Fatalf("complete status=%d body=%s", res.Code, res.Body.String())
	}
	incoming := filepath.Join(srv.cfg.DataDir, "incoming", "resume.mp3")
	info, err := os.Stat(incoming)
	if err != nil || info.Size() != size {
		t.Fatalf("incoming stat=%v size=%d", err, info.Size())
	}
	raw, err := os.ReadFile(incoming)
	if err != nil {
		t.Fatal(err)
	}
	if raw[0] != 0x11 || raw[len(raw)-1] != 0x33 {
		t.Fatalf("content order wrong: first=%x last=%x", raw[0], raw[len(raw)-1])
	}
}

func TestChunkedUploadRejectsInvalidSessionID(t *testing.T) {
	srv := newTestServer(t)
	admin := setupAdmin(t, srv)
	res := httptest.NewRecorder()
	srv.Handler().ServeHTTP(res, uploadChunkRequest("GET", "/api/admin/upload/session/../etc", nil, admin))
	if res.Code != http.StatusNotFound {
		t.Fatalf("invalid id status=%d", res.Code)
	}
}
