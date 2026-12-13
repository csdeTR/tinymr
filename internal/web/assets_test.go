package web

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestFontExtension(t *testing.T) {
	cases := map[string]string{
		"wOF2":                     ".woff2",
		"wOFF":                     ".woff",
		"OTTO":                     ".otf",
		string([]byte{0, 1, 0, 0}): ".ttf",
		"junk":                     "",
	}
	for head, want := range cases {
		if got := fontExtension([]byte(head)); got != want {
			t.Fatalf("%q: got %q want %q", head, got, want)
		}
	}
}

func TestPublicHostRejectsPrivate(t *testing.T) {
	for _, host := range []string{"", "localhost", "127.0.0.1", "10.1.2.3", "192.168.1.1", "::1", "fe80::1"} {
		if publicHost(host) {
			t.Fatalf("host %q should be rejected", host)
		}
	}
}

func TestFontURLRejectsLoopback(t *testing.T) {
	srv := newTestServer(t)
	req := httptest.NewRequest(http.MethodPost, "/api/admin/assets/font-url", strings.NewReader(`{"url":"http://127.0.0.1:9/font.woff2"}`))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	srv.handleFontURL(rec, req)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("loopback font url status = %d body=%s", rec.Code, rec.Body.String())
	}
}

func TestIconAssetKindAndContentType(t *testing.T) {
	exts := assetKinds["icon"]
	if len(exts) != 2 || exts[0] != ".png" || exts[1] != ".ico" {
		t.Fatalf("icon asset kinds = %v", exts)
	}
	if got := contentTypeFor("favicon.ico"); got != "image/x-icon" {
		t.Fatalf("ico content type = %q", got)
	}
}
