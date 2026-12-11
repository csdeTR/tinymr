package remote

import (
	"bytes"
	"context"
	"encoding/xml"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/csdeTR/tinymr/internal/settings"
)

type fakeDAV struct {
	mu      sync.Mutex
	objects map[string][]byte
}

func (f *fakeDAV) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	key := strings.TrimPrefix(r.URL.Path, "/dav/")
	switch r.Method {
	case "PROPFIND":
		depth := r.Header.Get("Depth")
		if depth == "0" || key == "" {
			w.Header().Set("Content-Type", "application/xml")
			w.WriteHeader(http.StatusMultiStatus)
			fmt.Fprintf(w, `<?xml version="1.0"?><d:multistatus xmlns:d="DAV:"><d:response><d:href>/dav/</d:href><d:propstat><d:prop><d:getcontentlength>0</d:getcontentlength></d:prop></d:propstat></d:response></d:multistatus>`)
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
		w.Header().Set("Content-Length", fmt.Sprint(len(body)))
		w.WriteHeader(http.StatusOK)
		w.Write(body)
	case http.MethodHead:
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
