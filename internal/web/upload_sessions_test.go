package web

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"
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
	res = httptest.NewRecorder()
	srv.Handler().ServeHTTP(res, jsonRequest("POST", "/api/admin/upload/session/"+created.ID+"/complete", []byte(`{}`), admin))
	if res.Code != http.StatusOK {
		t.Fatalf("repeated complete status=%d body=%s", res.Code, res.Body.String())
	}
}

func TestChunkedUploadRejectsExtraByteWithoutAdvancing(t *testing.T) {
	srv := newTestServer(t)
	admin := setupAdmin(t, srv)
	body, _ := json.Marshal(map[string]any{
		"fileName": "extra.mp3", "sizeBytes": 9 << 20, "chunkSize": 4 << 20, "fingerprint": "extra:1",
	})
	res := httptest.NewRecorder()
	srv.Handler().ServeHTTP(res, jsonRequest("POST", "/api/admin/upload/session", body, admin))
	if res.Code != http.StatusOK {
		t.Fatalf("create status=%d body=%s", res.Code, res.Body.String())
	}
	var created struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal(res.Body.Bytes(), &created); err != nil {
		t.Fatal(err)
	}
	tooLong := bytes.Repeat([]byte{0x44}, int(4<<20)+1)
	res = httptest.NewRecorder()
	srv.Handler().ServeHTTP(res, uploadChunkRequest("PUT", "/api/admin/upload/session/"+created.ID+"/chunk?index=0", tooLong, admin))
	if res.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("extra byte status=%d body=%s", res.Code, res.Body.String())
	}
	chunk := bytes.Repeat([]byte{0x11}, int(4<<20))
	res = httptest.NewRecorder()
	srv.Handler().ServeHTTP(res, uploadChunkRequest("PUT", "/api/admin/upload/session/"+created.ID+"/chunk?index=0", chunk, admin))
	if res.Code != http.StatusOK {
		t.Fatalf("retry chunk status=%d body=%s", res.Code, res.Body.String())
	}
	res = httptest.NewRecorder()
	srv.Handler().ServeHTTP(res, uploadChunkRequest("GET", "/api/admin/upload/session/"+created.ID, nil, admin))
	if res.Code != http.StatusOK {
		t.Fatalf("status query=%d body=%s", res.Code, res.Body.String())
	}
	var status struct {
		Received      []int `json:"received"`
		ReceivedBytes int64 `json:"receivedBytes"`
	}
	if err := json.Unmarshal(res.Body.Bytes(), &status); err != nil {
		t.Fatal(err)
	}
	if len(status.Received) != 1 || status.Received[0] != 0 {
		t.Fatalf("received=%v", status.Received)
	}
	if status.ReceivedBytes != 4<<20 {
		t.Fatalf("received bytes=%d", status.ReceivedBytes)
	}
	info, err := os.Stat(srv.uploadSessionPath(created.ID))
	if err != nil {
		t.Fatal(err)
	}
	if info.Size() != 9<<20 {
		t.Fatalf("part size=%d", info.Size())
	}
}

func TestChunkedUploadSerialLimit(t *testing.T) {
	srv := newTestServer(t)
	srv.lowMemory = true
	admin := setupAdmin(t, srv)
	create := func(name, fingerprint string) int {
		body, _ := json.Marshal(map[string]any{
			"fileName": name, "sizeBytes": 1 << 20, "chunkSize": 4 << 20, "fingerprint": fingerprint,
		})
		res := httptest.NewRecorder()
		srv.Handler().ServeHTTP(res, jsonRequest("POST", "/api/admin/upload/session", body, admin))
		return res.Code
	}
	if code := create("first.mp3", "first:1"); code != http.StatusOK {
		t.Fatalf("first status=%d", code)
	}
	if code := create("second.mp3", "second:1"); code != http.StatusTooManyRequests {
		t.Fatalf("second status=%d", code)
	}
}

func TestUploadSweeperFinishesCompletingSession(t *testing.T) {
	srv := newTestServer(t)
	admin := setupAdmin(t, srv)
	body, _ := json.Marshal(map[string]any{
		"fileName": "sweep.mp3", "sizeBytes": 3, "chunkSize": 4 << 20, "fingerprint": "sweep:1",
	})
	res := httptest.NewRecorder()
	srv.Handler().ServeHTTP(res, jsonRequest("POST", "/api/admin/upload/session", body, admin))
	if res.Code != http.StatusOK {
		t.Fatalf("create status=%d body=%s", res.Code, res.Body.String())
	}
	var created struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal(res.Body.Bytes(), &created); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	finalName := "sweep-final.mp3"
	if err := srv.store.MarkUploadSessionCompleting(ctx, created.ID, finalName, time.Now().UnixMilli()); err != nil {
		t.Fatal(err)
	}
	target := filepath.Join(srv.cfg.DataDir, "incoming", finalName)
	if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(target, []byte("abc"), 0o644); err != nil {
		t.Fatal(err)
	}
	srv.cleanupUploadSessions(ctx)
	session, err := srv.store.UploadSession(ctx, created.ID)
	if err != nil {
		t.Fatal(err)
	}
	if session.State != "done" {
		t.Fatalf("state=%s", session.State)
	}
}

func TestCompleteRecoversCompletingSession(t *testing.T) {
	srv := newTestServer(t)
	admin := setupAdmin(t, srv)
	body, _ := json.Marshal(map[string]any{
		"fileName": "recover.mp3", "sizeBytes": 3, "chunkSize": 4 << 20, "fingerprint": "recover:1",
	})
	res := httptest.NewRecorder()
	srv.Handler().ServeHTTP(res, jsonRequest("POST", "/api/admin/upload/session", body, admin))
	if res.Code != http.StatusOK {
		t.Fatalf("create status=%d body=%s", res.Code, res.Body.String())
	}
	var created struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal(res.Body.Bytes(), &created); err != nil {
		t.Fatal(err)
	}
	res = httptest.NewRecorder()
	srv.Handler().ServeHTTP(res, uploadChunkRequest("PUT", "/api/admin/upload/session/"+created.ID+"/chunk?index=0", []byte("abc"), admin))
	if res.Code != http.StatusOK {
		t.Fatalf("chunk status=%d body=%s", res.Code, res.Body.String())
	}
	ctx := context.Background()
	finalName := "recover.mp3"
	if err := srv.store.MarkUploadSessionCompleting(ctx, created.ID, finalName, time.Now().UnixMilli()); err != nil {
		t.Fatal(err)
	}
	res = httptest.NewRecorder()
	srv.Handler().ServeHTTP(res, jsonRequest("POST", "/api/admin/upload/session/"+created.ID+"/complete", []byte(`{}`), admin))
	if res.Code != http.StatusOK {
		t.Fatalf("complete status=%d body=%s", res.Code, res.Body.String())
	}
	session, err := srv.store.UploadSession(ctx, created.ID)
	if err != nil {
		t.Fatal(err)
	}
	if session.State != "done" || session.FinalName != finalName {
		t.Fatalf("session=%+v", session)
	}
	if _, err := os.Stat(filepath.Join(srv.cfg.DataDir, "incoming", finalName)); err != nil {
		t.Fatal(err)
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
