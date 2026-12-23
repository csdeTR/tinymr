package remote

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/csdeTR/tinymr/internal/settings"
)

type fakeDAV struct {
	mu          sync.Mutex
	objects     map[string][]byte
	mkcol       int
	failHead    bool
	corruptRead bool
}

func (f *fakeDAV) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	key := strings.TrimPrefix(r.URL.Path, "/dav/")
	switch r.Method {
	case "MKCOL":
		f.mkcol++
		w.WriteHeader(http.StatusCreated)
	case "PROPFIND":
		depth := r.Header.Get("Depth")
		if key == "" {
			w.Header().Set("Content-Type", "application/xml")
			w.WriteHeader(http.StatusMultiStatus)
			fmt.Fprintf(w, `<?xml version="1.0"?><d:multistatus xmlns:d="DAV:"><d:response><d:href>/dav/</d:href><d:propstat><d:prop><d:getcontentlength>0</d:getcontentlength></d:prop></d:propstat></d:response></d:multistatus>`)
			return
		}
		if depth == "0" {
			body, ok := f.objects[key]
			if !ok {
				http.NotFound(w, r)
				return
			}
			w.Header().Set("Content-Type", "application/xml")
			w.WriteHeader(http.StatusMultiStatus)
			fmt.Fprintf(w, `<?xml version="1.0"?><d:multistatus xmlns:d="DAV:"><d:response><d:href>/dav/%s</d:href><d:propstat><d:prop><d:getcontentlength>%d</d:getcontentlength></d:prop></d:propstat></d:response></d:multistatus>`, xmlEscape(key), len(body))
			return
		}
		var keys []string
		for k := range f.objects {
			if strings.HasPrefix(k, key) {
				keys = append(keys, k)
			}
		}
		sort.Strings(keys)
		var b strings.Builder
		b.WriteString(`<?xml version="1.0"?><d:multistatus xmlns:d="DAV:">`)
		for _, k := range keys {
			b.WriteString(`<d:response><d:href>/dav/` + xmlEscape(k) + `</d:href><d:propstat><d:prop><d:getcontentlength>` + fmt.Sprint(len(f.objects[k])) + `</d:getcontentlength><d:getlastmodified>` + time.Now().UTC().Format(http.TimeFormat) + `</d:getlastmodified></d:prop></d:propstat></d:response>`)
		}
		b.WriteString(`</d:multistatus>`)
		w.Header().Set("Content-Type", "application/xml")
		w.WriteHeader(http.StatusMultiStatus)
		io.WriteString(w, b.String())
	case http.MethodPut:
		body, _ := io.ReadAll(r.Body)
		f.objects[key] = body
		w.WriteHeader(http.StatusCreated)
	case http.MethodGet:
		body, ok := f.objects[key]
		if !ok {
			http.NotFound(w, r)
			return
		}
		if f.corruptRead && len(body) > 0 {
			body = append([]byte(nil), body...)
			body[len(body)-1] ^= 0xff
		}
		w.Header().Set("Content-Length", fmt.Sprint(len(body)))
		w.WriteHeader(http.StatusOK)
		w.Write(body)
	case http.MethodHead:
		if f.failHead {
			w.WriteHeader(http.StatusMethodNotAllowed)
			return
		}
		body, ok := f.objects[key]
		if !ok {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Length", fmt.Sprint(len(body)))
		w.Header().Set("Last-Modified", time.Now().UTC().Format(http.TimeFormat))
		w.WriteHeader(http.StatusOK)
	case http.MethodDelete:
		delete(f.objects, key)
		w.WriteHeader(http.StatusNoContent)
	default:
		w.WriteHeader(http.StatusMethodNotAllowed)
	}
}

func xmlEscape(s string) string {
	var b bytes.Buffer
	xml.EscapeText(&b, []byte(s))
	return b.String()
}

func TestAttemptBudgetBounds(t *testing.T) {
	if got := AttemptBudget(0); got != 2*time.Minute {
		t.Fatalf("empty budget = %v", got)
	}
	if got := AttemptBudget(10 << 20); got != 2*time.Minute+10*time.Second {
		t.Fatalf("10MiB budget = %v", got)
	}
	if got := AttemptBudget(1 << 40); got != 6*time.Hour {
		t.Fatalf("large budget = %v", got)
	}
}

func TestPutVerifiedReadsBackAndRejectsCorruption(t *testing.T) {
	fake := &fakeDAV{objects: map[string][]byte{}}
	srv := httptest.NewServer(fake)
	defer srv.Close()
	client, err := New(settings.Storage{ID: "dav", Type: "webdav", URL: srv.URL + "/dav/", Username: "u", Password: "p"})
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	payload := []byte("verified bytes")
	sum := sha256.Sum256(payload)
	got, err := PutVerified(ctx, client, "originals/t1/a.mp3", bytes.NewReader(payload), int64(len(payload)), "audio/mpeg")
	if err != nil {
		t.Fatalf("put verified: %v", err)
	}
	if got != hex.EncodeToString(sum[:]) {
		t.Fatalf("sha = %q", got)
	}
	fake.mu.Lock()
	fake.corruptRead = true
	fake.mu.Unlock()
	if _, err := PutVerified(ctx, client, "originals/t1/b.mp3", bytes.NewReader(payload), int64(len(payload)), "audio/mpeg"); err == nil {
		t.Fatal("corrupted readback accepted")
	}
	fake.mu.Lock()
	_, exists := fake.objects["originals/t1/b.mp3"]
	fake.mu.Unlock()
	if exists {
		t.Fatal("corrupted target was not deleted")
	}
}

func TestWebDAVRoundTrip(t *testing.T) {
	fake := &fakeDAV{objects: map[string][]byte{}}
	srv := httptest.NewServer(fake)
	defer srv.Close()
	st := settings.Storage{ID: "dav", Type: "webdav", URL: srv.URL + "/dav/", Username: "u", Password: "p"}
	client, err := New(st)
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	if err := client.Test(ctx); err != nil {
		t.Fatalf("test: %v", err)
	}
	payload := []byte("original bytes")
	if err := client.Put(ctx, "originals/t1/song.wav", bytes.NewReader(payload), int64(len(payload)), "audio/wav"); err != nil {
		t.Fatalf("put: %v", err)
	}
	rc, size, err := client.Get(ctx, "originals/t1/song.wav")
	if err != nil {
		t.Fatalf("get: %v", err)
	}
	body, _ := io.ReadAll(rc)
	rc.Close()
	if size != int64(len(payload)) || !bytes.Equal(body, payload) {
		t.Fatalf("get mismatch size=%d body=%q", size, body)
	}
	obj, err := client.Stat(ctx, "originals/t1/song.wav")
	if err != nil || obj.Size != int64(len(payload)) {
		t.Fatalf("stat: %+v %v", obj, err)
	}
	list, err := client.List(ctx, "originals/")
	if err != nil {
		t.Fatalf("list: %v", err)
	}
	if len(list) != 1 || list[0].Key != "originals/t1/song.wav" {
		t.Fatalf("list: %+v", list)
	}
	if err := client.Delete(ctx, "originals/t1/song.wav"); err != nil {
		t.Fatalf("delete: %v", err)
	}
	if _, _, err := client.Get(ctx, "originals/t1/song.wav"); err == nil {
		t.Fatal("expected missing object error")
	}
}

func TestWebDAVInvalidURL(t *testing.T) {
	if _, err := New(settings.Storage{Type: "webdav", URL: "not-a-url"}); err == nil {
		t.Fatal("expected error")
	}
}

func TestNormalizeEndpoint(t *testing.T) {
	cases := []struct {
		in     string
		host   string
		secure bool
		ok     bool
	}{
		{"https://s3.example.com", "s3.example.com", true, true},
		{"http://127.0.0.1:9000", "127.0.0.1:9000", false, true},
		{"s3.example.com", "s3.example.com", true, true},
		{"https://s3.example.com/bucket", "", false, false},
		{"https://s3.example.com/?x=1", "", false, false},
		{"ftp://s3.example.com", "", false, false},
		{"", "", false, false},
	}
	for _, c := range cases {
		host, secure, err := normalizeEndpoint(c.in)
		if c.ok != (err == nil) || host != c.host || secure != c.secure {
			t.Fatalf("%q: host=%q secure=%v err=%v", c.in, host, secure, err)
		}
	}
}

func TestWebDAVTestTimeout(t *testing.T) {
	old := testTimeout
	testTimeout = 200 * time.Millisecond
	defer func() { testTimeout = old }()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		<-r.Context().Done()
	}))
	defer srv.Close()
	client, err := New(settings.Storage{ID: "dav", Type: "webdav", URL: srv.URL})
	if err != nil {
		t.Fatal(err)
	}
	start := time.Now()
	if err := client.Test(context.Background()); err == nil {
		t.Fatal("expected timeout")
	}
	if elapsed := time.Since(start); elapsed > 2*time.Second {
		t.Fatalf("timeout took %s", elapsed)
	}
}

func TestWebDAVURLEncoding(t *testing.T) {
	client, err := newWebDAV(settings.Storage{Type: "webdav", URL: "http://nas.local/dav/"})
	if err != nil {
		t.Fatal(err)
	}
	raw := client.(*webdavClient).objectURL("originals/t1/My Song 你好#1.mp3").String()
	if strings.Contains(raw, "%2520") || strings.Contains(raw, "%25E4") {
		t.Fatalf("path was double encoded: %s", raw)
	}
	if !strings.Contains(raw, "My%20Song") || !strings.Contains(raw, "%23") {
		t.Fatalf("path was not encoded correctly: %s", raw)
	}
}

func TestWebDAVPutCreatesDirsOnce(t *testing.T) {
	fake := &fakeDAV{objects: map[string][]byte{}}
	srv := httptest.NewServer(fake)
	defer srv.Close()
	client, err := New(settings.Storage{Type: "webdav", URL: srv.URL + "/dav/"})
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	for _, key := range []string{"originals/t1/a.mp3", "originals/t1/b.mp3"} {
		body := bytes.NewReader([]byte("audio"))
		if err := client.Put(ctx, key, body, 5, "audio/mpeg"); err != nil {
			t.Fatal(err)
		}
	}
	if fake.mkcol != 2 {
		t.Fatalf("mkcol calls = %d, want 2", fake.mkcol)
	}
}

func TestWebDAVStatFallsBackToPropfind(t *testing.T) {
	fake := &fakeDAV{objects: map[string][]byte{"originals/t1/song.wav": []byte("1234567")}, failHead: true}
	srv := httptest.NewServer(fake)
	defer srv.Close()
	client, err := New(settings.Storage{Type: "webdav", URL: srv.URL + "/dav/"})
	if err != nil {
		t.Fatal(err)
	}
	obj, err := client.Stat(context.Background(), "originals/t1/song.wav")
	if err != nil {
		t.Fatal(err)
	}
	if obj.Size != 7 {
		t.Fatalf("size = %d, want 7", obj.Size)
	}
}

func TestWebDAVTestWritesAndDeletes(t *testing.T) {
	fake := &fakeDAV{objects: map[string][]byte{}}
	srv := httptest.NewServer(fake)
	defer srv.Close()
	client, err := New(settings.Storage{Type: "webdav", URL: srv.URL + "/dav/"})
	if err != nil {
		t.Fatal(err)
	}
	if err := client.Test(context.Background()); err != nil {
		t.Fatal(err)
	}
	fake.mu.Lock()
	defer fake.mu.Unlock()
	for key := range fake.objects {
		if strings.Contains(key, ".tinymr-test") {
			t.Fatalf("probe left behind: %s", key)
		}
	}
	if fake.mkcol == 0 {
		t.Fatal("test did not create originals collection")
	}
}

func TestWebDAVMissingRootIsReported(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.Method {
		case "PROPFIND":
			w.Header().Set("Content-Type", "application/xml")
			w.WriteHeader(http.StatusMultiStatus)
			io.WriteString(w, `<?xml version="1.0"?><d:multistatus xmlns:d="DAV:"></d:multistatus>`)
		case "MKCOL":
			w.WriteHeader(http.StatusCreated)
		case "PUT":
			w.WriteHeader(http.StatusCreated)
		case "DELETE":
			w.WriteHeader(http.StatusNoContent)
		default:
			w.WriteHeader(http.StatusMethodNotAllowed)
		}
	}))
	defer srv.Close()
	client, err := New(settings.Storage{Type: "webdav", URL: srv.URL + "/missing/"})
	if err != nil {
		t.Fatal(err)
	}
	err = client.Test(context.Background())
	if !errors.Is(err, ErrPathNotFound) {
		t.Fatalf("Test error = %v, want ErrPathNotFound", err)
	}
}

func TestWebDAVUnauthorizedIsReported(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusUnauthorized)
	}))
	defer srv.Close()
	client, err := New(settings.Storage{Type: "webdav", URL: srv.URL + "/dav/"})
	if err != nil {
		t.Fatal(err)
	}
	err = client.Test(context.Background())
	if !errors.Is(err, ErrUnauthorized) {
		t.Fatalf("Test error = %v, want ErrUnauthorized", err)
	}
}

func TestWebDAVListBeyondFourMiB(t *testing.T) {
	const count = 30000
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "PROPFIND" {
			w.WriteHeader(http.StatusMethodNotAllowed)
			return
		}
		w.Header().Set("Content-Type", "application/xml")
		w.WriteHeader(http.StatusMultiStatus)
		io.WriteString(w, `<?xml version="1.0"?><d:multistatus xmlns:d="DAV:">`)
		for i := 0; i < count; i++ {
			fmt.Fprintf(w, `<d:response><d:href>/dav/originals/t1/file-%05d-with-a-long-name-to-grow-the-response.bin</d:href><d:propstat><d:prop><d:getcontentlength>1</d:getcontentlength></d:prop></d:propstat></d:response>`, i)
		}
		io.WriteString(w, `</d:multistatus>`)
	}))
	defer srv.Close()
	client, err := New(settings.Storage{Type: "webdav", URL: srv.URL + "/dav/"})
	if err != nil {
		t.Fatal(err)
	}
	objects, err := client.List(context.Background(), "originals/")
	if err != nil {
		t.Fatal(err)
	}
	if len(objects) != count {
		t.Fatalf("objects = %d, want %d", len(objects), count)
	}
}

func TestWebDAVDirectoryListingKeepsTrailingSlash(t *testing.T) {
	var seen string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seen = r.URL.Path
		if r.URL.Path == "/dav/originals" {
			http.Redirect(w, r, "/dav/originals/", http.StatusMovedPermanently)
			return
		}
		if r.Method != "PROPFIND" || r.URL.Path != "/dav/originals/" {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/xml")
		w.WriteHeader(http.StatusMultiStatus)
		io.WriteString(w, `<?xml version="1.0" encoding="utf-8"?>
<D:multistatus xmlns:D="DAV:">
  <D:response><D:href>/dav/originals/</D:href><D:propstat><D:prop><D:resourcetype><D:collection/></D:resourcetype></D:prop><D:status>HTTP/1.1 200 OK</D:status></D:propstat></D:response>
</D:multistatus>`)
	}))
	defer srv.Close()
	client, err := New(settings.Storage{ID: "dav", Type: "webdav", URL: srv.URL + "/dav/"})
	if err != nil {
		t.Fatal(err)
	}
	items, err := client.List(context.Background(), "originals/")
	if err != nil {
		t.Fatalf("list: %v (last path %q)", err, seen)
	}
	if len(items) != 0 {
		t.Fatalf("unexpected items: %+v", items)
	}
	if seen != "/dav/originals/" {
		t.Fatalf("listing used path %q", seen)
	}
}

func TestWebDAVResponsePathDecodesOnce(t *testing.T) {
	cases := []struct{ href, want string }{
		{"/dav/originals/t1/a%2520b.mp3", "originals/t1/a%20b.mp3"},
		{"/dav/originals/t1/%E4%BD%A0%E5%A5%BD.mp3", "originals/t1/你好.mp3"},
	}
	for _, c := range cases {
		key, isDir := responsePath("/dav", davResponse{Href: c.href})
		if key != c.want || isDir {
			t.Fatalf("href %q -> %q dir=%v, want %q", c.href, key, isDir, c.want)
		}
	}
}

func TestWebDAVRealEndpoint(t *testing.T) {
	raw := strings.TrimSpace(os.Getenv("TINYMR_DAV_URL"))
	if raw == "" {
		t.Skip("set TINYMR_DAV_URL, TINYMR_DAV_USER and TINYMR_DAV_PASS to run against a real WebDAV server")
	}
	client, err := New(settings.Storage{
		ID: "real", Type: "webdav", URL: raw,
		Username: os.Getenv("TINYMR_DAV_USER"), Password: os.Getenv("TINYMR_DAV_PASS"),
	})
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	if err := client.Test(ctx); err != nil {
		t.Fatalf("test connection: %v", err)
	}
	key := fmt.Sprintf("originals/tinymr-test-%d/hello world 你好.mp3", time.Now().UnixNano())
	payload := []byte("tinymr webdav probe")
	t.Cleanup(func() {
		_ = client.Delete(context.WithoutCancel(ctx), key)
	})
	if err := client.Put(ctx, key, bytes.NewReader(payload), int64(len(payload)), "audio/mpeg"); err != nil {
		t.Fatalf("put: %v", err)
	}
	rc, size, err := client.Get(ctx, key)
	if err != nil {
		t.Fatalf("get: %v", err)
	}
	body, err := io.ReadAll(rc)
	rc.Close()
	if err != nil || size != int64(len(payload)) || !bytes.Equal(body, payload) {
		t.Fatalf("get mismatch size=%d err=%v body=%q", size, err, body)
	}
	objects, err := client.List(ctx, "originals/")
	if err != nil {
		t.Fatalf("list: %v", err)
	}
	found := false
	for _, object := range objects {
		if object.Key == key {
			found = true
			break
		}
	}
	if !found {
		t.Fatalf("uploaded key %q not listed", key)
	}
	if err := client.Delete(ctx, key); err != nil {
		t.Fatalf("delete: %v", err)
	}
}

func TestNewWithOptionsCarriesS3Tuning(t *testing.T) {
	client, err := NewWithOptions(settings.Storage{
		Type: "s3", Endpoint: "https://s3.example.com", Bucket: "bucket",
		AccessKey: "access", SecretKey: "secret",
	}, Options{PartSize: 8 << 20, NumThreads: 1})
	if err != nil {
		t.Fatal(err)
	}
	s3 := client.(*s3Client)
	if s3.opts.PartSize != 8<<20 || s3.opts.NumThreads != 1 {
		t.Fatalf("options = %+v", s3.opts)
	}
}
