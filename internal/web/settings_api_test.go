package web

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/csdeTR/tinymr/internal/apptime"
	"github.com/csdeTR/tinymr/internal/settings"
)

func setupAdmin(t *testing.T, srv *Server) *http.Cookie {
	t.Helper()
	rec := postJSON(t, srv, "/api/admin/setup", setupRequest{
		Username: "admin", Password: "tinyradio", Brand: "Test", Language: "zh-CN",
	}, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("setup status = %d body=%s", rec.Code, rec.Body.String())
	}
	return rec.Result().Cookies()[0]
}

func TestSettingsAcceptsLegacyLibraryDisplay(t *testing.T) {
	srv := newTestServer(t)
	admin := setupAdmin(t, srv)

	cfg := settings.Default()
	raw, err := json.Marshal(cfg)
	if err != nil {
		t.Fatal(err)
	}
	var body map[string]any
	if err := json.Unmarshal(raw, &body); err != nil {
		t.Fatal(err)
	}
	delete(body, "storages")
	body["libraryDisplay"] = map[string]any{"artist": true, "duration": true, "version": 1}
	raw, err = json.Marshal(body)
	if err != nil {
		t.Fatal(err)
	}
	req := jsonRequest("PATCH", "/api/admin/settings", raw, admin)
	res := httptest.NewRecorder()
	srv.Handler().ServeHTTP(res, req)
	if res.Code != http.StatusOK {
		t.Fatalf("settings PATCH status = %d body=%s", res.Code, res.Body.String())
	}
	var payload struct {
		Settings map[string]any `json:"settings"`
	}
	if err := json.Unmarshal(res.Body.Bytes(), &payload); err != nil {
		t.Fatal(err)
	}
	if _, ok := payload.Settings["libraryDisplay"]; ok {
		t.Fatalf("legacy libraryDisplay should be dropped: %v", payload.Settings["libraryDisplay"])
	}
}

func TestSettingsTimezone(t *testing.T) {
	t.Cleanup(func() { _ = apptime.Set("UTC") })
	srv := newTestServer(t)
	admin := setupAdmin(t, srv)

	res := httptest.NewRecorder()
	srv.Handler().ServeHTTP(res, jsonRequest(http.MethodPatch, "/api/admin/settings", []byte(`{"timezone":"Asia/Shanghai"}`), admin))
	if res.Code != http.StatusOK {
		t.Fatalf("timezone PATCH status = %d body=%s", res.Code, res.Body.String())
	}
	if got := apptime.Location().String(); got != "Asia/Shanghai" {
		t.Fatalf("location = %q", got)
	}

	res = httptest.NewRecorder()
	srv.Handler().ServeHTTP(res, jsonRequest(http.MethodPatch, "/api/admin/settings", []byte(`{"timezone":"Mars/Olympus"}`), admin))
	if res.Code != http.StatusBadRequest {
		t.Fatalf("invalid timezone status = %d body=%s", res.Code, res.Body.String())
	}
	if got := apptime.Location().String(); got != "Asia/Shanghai" {
		t.Fatalf("invalid timezone changed location to %q", got)
	}
}

func TestSettingsMaskAndPlayPassword(t *testing.T) {
	srv := newTestServer(t)
	admin := setupAdmin(t, srv)

	rec := postJSON(t, srv, "/api/admin/storages", settings.Storage{
		ID: "remote", Name: "Remote", Type: "s3", AccessKey: "key", SecretKey: "top-secret",
		Endpoint: "https://example.com", Bucket: "bucket",
	}, admin)
	if rec.Code != http.StatusOK {
		t.Fatalf("storage POST status = %d body=%s", rec.Code, rec.Body.String())
	}
	rec = postJSON(t, srv, "/api/admin/settings", settings.Default(), admin)
	if rec.Code != http.StatusMethodNotAllowed {
		t.Fatalf("settings POST status = %d", rec.Code)
	}

	raw, _ := json.Marshal(settings.Default())
	var patchBody map[string]any
	_ = json.Unmarshal(raw, &patchBody)
	delete(patchBody, "storages")
	raw, _ = json.Marshal(patchBody)
	req := jsonRequest("PATCH", "/api/admin/settings", raw, admin)
	res := httptest.NewRecorder()
	srv.Handler().ServeHTTP(res, req)
	if res.Code != http.StatusOK {
		t.Fatalf("settings PATCH status = %d body=%s", res.Code, res.Body.String())
	}
	var payload struct {
		Settings        settings.Settings `json:"settings"`
		PlayPasswordSet bool              `json:"playPasswordSet"`
	}
	if err := json.Unmarshal(res.Body.Bytes(), &payload); err != nil {
		t.Fatal(err)
	}
	remote := findStorage(payload.Settings.Storages, "remote")
	if remote == nil || remote.SecretKey != "" || !remote.SecretSet {
		t.Fatalf("secret not masked: %+v", remote)
	}

	rec = postJSON(t, srv, "/api/admin/play-password", map[string]string{"password": "listenpass"}, admin)
	if rec.Code != http.StatusOK {
		t.Fatalf("set play password status = %d body=%s", rec.Code, rec.Body.String())
	}
	rec = getJSON(t, srv, "/api/admin/settings", admin)
	if err := json.Unmarshal(rec.Body.Bytes(), &payload); err != nil {
		t.Fatal(err)
	}
	if !payload.PlayPasswordSet || !payload.Settings.PlayPasswordOn {
		t.Fatalf("play password not enabled: %+v", payload)
	}

	rec = postJSON(t, srv, "/api/listen/ping", map[string]string{"mode": "live"}, nil)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("ping without password status = %d", rec.Code)
	}
	rec = postJSON(t, srv, "/api/listen/auth", map[string]string{"password": "listenpass"}, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("listen auth status = %d body=%s", rec.Code, rec.Body.String())
	}
	listenCookie := rec.Result().Cookies()[0]
	rec = postJSON(t, srv, "/api/listen/ping", map[string]string{"mode": "live"}, listenCookie)
	if rec.Code != http.StatusOK {
		t.Fatalf("ping status = %d body=%s", rec.Code, rec.Body.String())
	}

	rec = getJSON(t, srv, "/api/admin/listeners", admin)
	var listeners struct {
		Listeners []Listener `json:"listeners"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &listeners); err != nil {
		t.Fatal(err)
	}
	if len(listeners.Listeners) != 1 {
		t.Fatalf("listeners = %+v", listeners.Listeners)
	}
	id := listeners.Listeners[0].ID
	rec = postJSON(t, srv, "/api/admin/listeners/"+id+"/disconnect", map[string]bool{}, admin)
	if rec.Code != http.StatusOK {
		t.Fatalf("disconnect status = %d", rec.Code)
	}
	rec = postJSON(t, srv, "/api/listen/ping", map[string]string{"mode": "live"}, listenCookie)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("ping after disconnect status = %d", rec.Code)
	}

	bad := settings.Default()
	bad.PlayPasswordOn = false
	bad.CacheSeconds = 10
	bad.CacheExtended = false
	raw, _ = json.Marshal(bad)
	patchBody = map[string]any{}
	_ = json.Unmarshal(raw, &patchBody)
	delete(patchBody, "storages")
	raw, _ = json.Marshal(patchBody)
	req = jsonRequest("PATCH", "/api/admin/settings", raw, admin)
	res = httptest.NewRecorder()
	srv.Handler().ServeHTTP(res, req)
	if res.Code != http.StatusBadRequest {
		t.Fatalf("invalid settings status = %d body=%s", res.Code, res.Body.String())
	}
	rec = getJSON(t, srv, "/api/admin/settings", admin)
	if err := json.Unmarshal(rec.Body.Bytes(), &payload); err != nil {
		t.Fatal(err)
	}
	if !payload.PlayPasswordSet || !payload.Settings.PlayPasswordOn {
		t.Fatalf("invalid save cleared play password: %+v", payload)
	}

	req = jsonRequest("DELETE", "/api/admin/play-password", nil, admin)
	res = httptest.NewRecorder()
	srv.Handler().ServeHTTP(res, req)
	if res.Code != http.StatusOK {
		t.Fatalf("disable play password status = %d body=%s", res.Code, res.Body.String())
	}
}

func TestSettingsPartialPatchKeepsFields(t *testing.T) {
	srv := newTestServer(t)
	admin := setupAdmin(t, srv)
	req := jsonRequest("PATCH", "/api/admin/settings", []byte(`{"brand":"Renamed"}`), admin)
	res := httptest.NewRecorder()
	srv.Handler().ServeHTTP(res, req)
	if res.Code != http.StatusOK {
		t.Fatalf("patch status = %d body=%s", res.Code, res.Body.String())
	}
	var payload struct {
		Settings settings.Settings `json:"settings"`
	}
	if err := json.Unmarshal(res.Body.Bytes(), &payload); err != nil {
		t.Fatal(err)
	}
	if payload.Settings.Brand != "Renamed" || payload.Settings.CacheSeconds != 180 || payload.Settings.Dock.Active.BgAlpha != 0.72 {
		t.Fatalf("partial patch lost defaults: %+v", payload.Settings)
	}
	if !payload.Settings.LibraryColumns.Artist || payload.Settings.LibraryColumns.AddedAt || payload.Settings.LibraryColumns.Version != 3 {
		t.Fatalf("partial patch lost library columns: %+v", payload.Settings.LibraryColumns)
	}
	if !payload.Settings.OriginalsColumns.FileName || payload.Settings.OriginalsColumns.Directory {
		t.Fatalf("partial patch lost originals columns: %+v", payload.Settings.OriginalsColumns)
	}
}

func TestSettingsLibraryColumns(t *testing.T) {
	srv := newTestServer(t)
	admin := setupAdmin(t, srv)
	req := jsonRequest("PATCH", "/api/admin/settings", []byte(`{"libraryColumns":{"version":3,"artist":true,"album":false,"bitrate":true,"duration":true,"addedAt":false,"storage":true}}`), admin)
	res := httptest.NewRecorder()
	srv.Handler().ServeHTTP(res, req)
	if res.Code != http.StatusOK {
		t.Fatalf("patch status = %d body=%s", res.Code, res.Body.String())
	}
	var payload struct {
		Settings settings.Settings `json:"settings"`
	}
	if err := json.Unmarshal(res.Body.Bytes(), &payload); err != nil {
		t.Fatal(err)
	}
	c := payload.Settings.LibraryColumns
	if c.Version != 3 || !c.Artist || c.Album || !c.Bitrate || !c.Duration || c.AddedAt || !c.Storage {
		t.Fatalf("library columns not saved: %+v", c)
	}
}

func TestSettingsOriginalsColumnsAndFavicon(t *testing.T) {
	srv := newTestServer(t)
	admin := setupAdmin(t, srv)
	body := `{"originalsColumns":{"version":1,"fileName":true,"artist":false,"album":false,"size":true,"directory":true,"addedAt":false},` +
		`"appearance":{"favicon":{"icon64":"/media/icon/a.png","icon128":"/media/icon/b.ico"}}}`
	req := jsonRequest("PATCH", "/api/admin/settings", []byte(body), admin)
	res := httptest.NewRecorder()
	srv.Handler().ServeHTTP(res, req)
	if res.Code != http.StatusOK {
		t.Fatalf("patch status = %d body=%s", res.Code, res.Body.String())
	}
	var payload struct {
		Settings settings.Settings `json:"settings"`
	}
	if err := json.Unmarshal(res.Body.Bytes(), &payload); err != nil {
		t.Fatal(err)
	}
	cols := payload.Settings.OriginalsColumns
	if cols.Version != 1 || !cols.FileName || cols.Artist || cols.Album || !cols.Size || !cols.Directory || cols.AddedAt {
		t.Fatalf("originals columns not saved: %+v", cols)
	}
	icon := payload.Settings.Appearance.Favicon
	if icon.Icon64 != "/media/icon/a.png" || icon.Icon128 != "/media/icon/b.ico" || icon.Icon300 != "" {
		t.Fatalf("favicon not saved: %+v", icon)
	}

	bad := jsonRequest("PATCH", "/api/admin/settings", []byte(`{"appearance":{"favicon":{"icon64":"https://example.com/a.png"}}}`), admin)
	res = httptest.NewRecorder()
	srv.Handler().ServeHTTP(res, bad)
	if res.Code != http.StatusBadRequest {
		t.Fatalf("invalid favicon status = %d body=%s", res.Code, res.Body.String())
	}
}

func TestSettingsCacheExtended(t *testing.T) {
	srv := newTestServer(t)
	admin := setupAdmin(t, srv)

	patch := func(body string) *httptest.ResponseRecorder {
		req := jsonRequest("PATCH", "/api/admin/settings", []byte(body), admin)
		res := httptest.NewRecorder()
		srv.Handler().ServeHTTP(res, req)
		return res
	}
	res := patch(`{"cacheSeconds":3601,"cacheExtended":true}`)
	if res.Code != http.StatusBadRequest {
		t.Fatalf("3601 status = %d body=%s", res.Code, res.Body.String())
	}
	res = patch(`{"cacheSeconds":601,"cacheExtended":true}`)
	if res.Code != http.StatusOK {
		t.Fatalf("601 with extended status = %d body=%s", res.Code, res.Body.String())
	}
	var payload struct {
		Settings settings.Settings `json:"settings"`
	}
	if err := json.Unmarshal(res.Body.Bytes(), &payload); err != nil {
		t.Fatal(err)
	}
	if payload.Settings.CacheSeconds != 601 || !payload.Settings.CacheExtended {
		t.Fatalf("extended cache not saved: %+v", payload.Settings)
	}

	// 旧页面只会发送 cacheSeconds，超过 600 时按扩展窗口兼容。
	res = patch(`{"cacheSeconds":1800}`)
	if res.Code != http.StatusOK {
		t.Fatalf("legacy cache payload status = %d body=%s", res.Code, res.Body.String())
	}
	if err := json.Unmarshal(res.Body.Bytes(), &payload); err != nil {
		t.Fatal(err)
	}
	if payload.Settings.CacheSeconds != 1800 || !payload.Settings.CacheExtended {
		t.Fatalf("legacy cache payload not accepted: %+v", payload.Settings)
	}
}

func TestPingTracksListeners(t *testing.T) {
	srv := newTestServer(t)
	admin := setupAdmin(t, srv)
	rec := postJSON(t, srv, "/api/listen/ping", map[string]string{"mode": "cache"}, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("ping status = %d body=%s", rec.Code, rec.Body.String())
	}
	cookies := rec.Result().Cookies()
	if len(cookies) == 0 || cookies[0].Name != listenCookie {
		t.Fatal("listen cookie missing")
	}
	for i := 0; i < 3; i++ {
		time.Sleep(time.Millisecond)
		rec = postJSON(t, srv, "/api/listen/ping", map[string]string{"mode": "live"}, cookies[0])
		if rec.Code != http.StatusOK {
			t.Fatalf("repeat ping status = %d", rec.Code)
		}
	}
	rec = getJSON(t, srv, "/api/admin/listeners", admin)
	var payload struct {
		Listeners []Listener `json:"listeners"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &payload); err != nil {
		t.Fatal(err)
	}
	if len(payload.Listeners) != 1 || payload.Listeners[0].Mode != "live" {
		t.Fatalf("presence not updated: %+v", payload.Listeners)
	}
}

func findStorage(storages []settings.Storage, id string) *settings.Storage {
	for i := range storages {
		if storages[i].ID == id {
			return &storages[i]
		}
	}
	return nil
}

func jsonRequest(method, path string, body []byte, cookie *http.Cookie) *http.Request {
	var reader io.Reader
	if body != nil {
		reader = bytes.NewReader(body)
	}
	req := httptest.NewRequest(method, path, reader)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-TMR-CSRF", "1")
	if cookie != nil {
		req.AddCookie(cookie)
	}
	return req
}

func TestSettingsRejectsStorageKeyCaseInsensitive(t *testing.T) {
	srv := newTestServer(t)
	admin := setupAdmin(t, srv)
	for _, key := range []string{"storages", "Storages", "STORAGES"} {
		body, _ := json.Marshal(map[string]any{key: []any{}})
		rec := httptest.NewRecorder()
		srv.Handler().ServeHTTP(rec, jsonRequest("PATCH", "/api/admin/settings", body, admin))
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("%s status=%d body=%s", key, rec.Code, rec.Body.String())
		}
		var payload struct {
			Error struct {
				Code string `json:"code"`
			} `json:"error"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &payload); err != nil {
			t.Fatal(err)
		}
		if payload.Error.Code != "storages_managed_separately" {
			t.Fatalf("%s error code=%q", key, payload.Error.Code)
		}
	}
}
