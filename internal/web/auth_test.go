package web

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/csdeTR/tinymr/internal/apptime"
	"github.com/csdeTR/tinymr/internal/settings"
)

func postJSON(t *testing.T, srv *Server, path string, body any, cookie *http.Cookie) *httptest.ResponseRecorder {
	t.Helper()
	raw, err := json.Marshal(body)
	if err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest(http.MethodPost, path, bytes.NewReader(raw))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-TMR-CSRF", "1")
	if cookie != nil {
		req.AddCookie(cookie)
	}
	rec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, req)
	return rec
}

func getJSON(t *testing.T, srv *Server, path string, cookie *http.Cookie) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(http.MethodGet, path, nil)
	if cookie != nil {
		req.AddCookie(cookie)
	}
	rec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, req)
	return rec
}

func TestSetupRejectsInvalidTimezone(t *testing.T) {
	srv := newTestServer(t)
	rec := postJSON(t, srv, "/api/admin/setup", setupRequest{
		Username: "admin", Password: "tinyradio", Timezone: "Mars/Olympus",
	}, nil)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("setup status = %d body=%s", rec.Code, rec.Body.String())
	}
}

func TestSetupLoginAccountFlow(t *testing.T) {
	t.Cleanup(func() { _ = apptime.Set("UTC") })
	srv := newTestServer(t)

	noCSRF := httptest.NewRequest(http.MethodPost, "/api/admin/setup", bytes.NewReader([]byte(`{}`)))
	rec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, noCSRF)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("setup without CSRF status = %d", rec.Code)
	}

	rec = postJSON(t, srv, "/api/admin/setup", setupRequest{
		Username: "admin",
		Password: "tinyradio",
		Brand:    "Test Radio",
		Language: "zh-CN",
		Timezone: "Asia/Shanghai",
		Storages: []settings.Storage{
			{ID: "local", Type: "local", Builtin: true},
			{ID: "dav", Name: "DAV", Type: "webdav", URL: "https://example.com/dav/"},
		},
		KeepOriginal:        true,
		KeepOriginalStorage: "dav",
	}, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("setup status = %d body=%s", rec.Code, rec.Body.String())
	}
	cookies := rec.Result().Cookies()
	if len(cookies) == 0 || cookies[0].Name != adminCookie {
		t.Fatal("admin cookie missing")
	}
	cookie := cookies[0]
	if !cookie.HttpOnly || cookie.SameSite != http.SameSiteLaxMode {
		t.Fatal("cookie attributes incorrect")
	}

	rec = postJSON(t, srv, "/api/admin/setup", setupRequest{Username: "other", Password: "anotherpass"}, nil)
	if rec.Code != http.StatusConflict {
		t.Fatalf("second setup status = %d", rec.Code)
	}

	rec = getJSON(t, srv, "/api/bootstrap", cookie)
	var bootstrap struct {
		Setup         bool           `json:"setup"`
		Authenticated bool           `json:"authenticated"`
		Username      string         `json:"username"`
		Settings      map[string]any `json:"settings"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &bootstrap); err != nil {
		t.Fatal(err)
	}
	if !bootstrap.Setup || !bootstrap.Authenticated || bootstrap.Username != "admin" || bootstrap.Settings["brand"] != "Test Radio" {
		t.Fatalf("unexpected bootstrap: %+v", bootstrap)
	}
	cfg, err := settings.Load(context.Background(), srv.store.DB)
	if err != nil {
		t.Fatal(err)
	}
	if !cfg.KeepOriginal || cfg.KeepOriginalStorage != "dav" || len(cfg.Storages) != 2 {
		t.Fatalf("setup settings = %+v", cfg)
	}
	if cfg.Timezone != "Asia/Shanghai" || apptime.Location().String() != "Asia/Shanghai" {
		t.Fatalf("setup timezone = %q location = %q", cfg.Timezone, apptime.Location())
	}

	rec = postJSON(t, srv, "/api/admin/login", loginRequest{Username: "admin", Password: "wrongpass"}, nil)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("wrong login status = %d", rec.Code)
	}

	rec = postJSON(t, srv, "/api/admin/account", accountRequest{
		CurrentPassword: "tinyradio",
		Username:        "owner",
		Password:        "newpassword",
	}, cookie)
	if rec.Code != http.StatusOK {
		t.Fatalf("account update status = %d body=%s", rec.Code, rec.Body.String())
	}
	rec = getJSON(t, srv, "/api/admin/session", cookie)
	var session struct {
		Username string `json:"username"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &session); err != nil {
		t.Fatal(err)
	}
	if session.Username != "owner" {
		t.Fatalf("session username after rename = %q", session.Username)
	}

	rec = postJSON(t, srv, "/api/admin/logout", map[string]bool{}, cookie)
	if rec.Code != http.StatusOK {
		t.Fatalf("logout status = %d", rec.Code)
	}

	rec = postJSON(t, srv, "/api/admin/login", loginRequest{Username: "owner", Password: "newpassword"}, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("login after change status = %d body=%s", rec.Code, rec.Body.String())
	}
}

func TestSetupEnglishDefaultPageInfo(t *testing.T) {
	srv := newTestServer(t)
	rec := postJSON(t, srv, "/api/admin/setup", setupRequest{
		Username: "admin",
		Password: "tinyradio",
		Brand:    "English Radio",
		Language: "en",
	}, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("setup status = %d body=%s", rec.Code, rec.Body.String())
	}
	cfg, err := settings.Load(context.Background(), srv.store.DB)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Language != "en" || !strings.Contains(cfg.PageInfo, "How to listen") {
		t.Fatalf("english setup settings = %+v", cfg)
	}
}

func TestOriginMismatchRejected(t *testing.T) {
	srv := newTestServer(t)
	raw := []byte(`{"username":"admin","password":"tinyradio"}`)
	req := httptest.NewRequest(http.MethodPost, "/api/admin/setup", bytes.NewReader(raw))
	req.Header.Set("X-TMR-CSRF", "1")
	req.Header.Set("Origin", "https://evil.example")
	rec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, req)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("status = %d", rec.Code)
	}
}

func TestOriginUsesForwardedHostAndSecureCookie(t *testing.T) {
	srv := newTestServer(t)
	srv.cfg.TrustProxy = true
	raw := []byte(`{"username":"admin","password":"tinyradio","language":"zh-CN"}`)
	req := httptest.NewRequest(http.MethodPost, "/api/admin/setup", bytes.NewReader(raw))
	req.Host = "127.0.0.1:6044"
	req.Header.Set("X-TMR-CSRF", "1")
	req.Header.Set("Origin", "https://radio.example")
	req.Header.Set("X-Forwarded-Host", "radio.example")
	req.Header.Set("X-Forwarded-Proto", "https")
	rec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d body=%s", rec.Code, rec.Body.String())
	}
	cookies := rec.Result().Cookies()
	if len(cookies) == 0 || !cookies[0].Secure || !cookies[0].HttpOnly {
		t.Fatalf("cookies = %+v", cookies)
	}
}

func TestClientIPUsesLastForwardedHop(t *testing.T) {
	req := httptest.NewRequest(http.MethodGet, "/", nil)
	req.RemoteAddr = "10.0.0.1:1234"
	req.Header.Set("X-Forwarded-For", "fake, 203.0.113.9")
	if got := clientIP(req, true); got != "203.0.113.9" {
		t.Fatalf("trusted client ip = %q", got)
	}
	if got := clientIP(req, false); got != "10.0.0.1" {
		t.Fatalf("untrusted client ip = %q", got)
	}
}

func TestParseToolVersion(t *testing.T) {
	version, major, minor := parseToolVersion("ffmpeg version 7.1.5-0+deb13u1 Copyright (c) FFmpeg developers")
	if version != "7.1.5" || major != 7 || minor != 1 {
		t.Fatalf("got %s %d %d", version, major, minor)
	}
}
