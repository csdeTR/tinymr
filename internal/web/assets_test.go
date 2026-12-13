package web

import (
	"bytes"
	"image"
	"image/color"
	"image/png"
	"mime/multipart"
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
	if got := contentTypeFor("art.jpg"); got != "image/jpeg" {
		t.Fatalf("jpg content type = %q", got)
	}
}

func TestArtworkDimensions(t *testing.T) {
	srv := newTestServer(t)
	for _, tc := range []struct {
		width, height int
		want          int
	}{
		{1000, 1000, http.StatusOK},
		{1001, 1000, http.StatusBadRequest},
		{1000, 1001, http.StatusBadRequest},
	} {
		var buf bytes.Buffer
		mw := multipart.NewWriter(&buf)
		part, err := mw.CreateFormFile("file", "art.png")
		if err != nil {
			t.Fatal(err)
		}
		if _, err := part.Write(testPNG(t, tc.width, tc.height)); err != nil {
			t.Fatal(err)
		}
		if err := mw.Close(); err != nil {
			t.Fatal(err)
		}
		req := httptest.NewRequest(http.MethodPost, "/api/admin/assets/artwork", &buf)
		req.Header.Set("Content-Type", mw.FormDataContentType())
		rec := httptest.NewRecorder()
		srv.handleAssetUpload(rec, req)
		if rec.Code != tc.want {
			t.Fatalf("%dx%d status = %d body=%s", tc.width, tc.height, rec.Code, rec.Body.String())
		}
	}
}

func testPNG(t *testing.T, width, height int) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, width, height))
	img.Set(0, 0, color.RGBA{R: 255, A: 255})
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}
