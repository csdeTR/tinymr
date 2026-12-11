package remote

import (
	"context"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"path"
	"strconv"
	"strings"
	"time"

	"github.com/csdeTR/tinymr/internal/settings"
)

type webdavClient struct {
	base   *url.URL
	user   string
	pass   string
	client *http.Client
}

func newWebDAV(st settings.Storage) (Client, error) {
	raw := strings.TrimSpace(st.URL)
	if raw == "" {
		return nil, errors.New("webdav url is required")
	}
	u, err := url.Parse(raw)
	if err != nil || u.Scheme == "" || u.Host == "" {
		return nil, errors.New("invalid webdav url")
	}
	return &webdavClient{base: u, user: st.Username, pass: st.Password, client: &http.Client{Timeout: 60 * time.Second}}, nil
}

func (c *webdavClient) objectURL(key string) *url.URL {
	u := *c.base
	basePath := strings.TrimRight(c.base.Path, "/")
	if key == "" {
		u.Path = basePath + "/"
		return &u
	}
	u.Path = basePath + "/" + escapeKey(key)
	return &u
}

func escapeKey(key string) string {
	parts := strings.Split(strings.Trim(key, "/"), "/")
	for i := range parts {
		parts[i] = url.PathEscape(parts[i])
	}
	return strings.Join(parts, "/")
}

func (c *webdavClient) request(ctx context.Context, method string, key string, body io.Reader, size int64) (*http.Response, error) {
	req, err := http.NewRequestWithContext(ctx, method, c.objectURL(key).String(), body)
	if err != nil {
		return nil, err
	}
	if size >= 0 {
		req.ContentLength = size
	}
	if c.user != "" || c.pass != "" {
		req.SetBasicAuth(c.user, c.pass)
	}
	return c.client.Do(req)
}

func (c *webdavClient) Test(ctx context.Context) error {
	ctx, cancel := testContext(ctx)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, "PROPFIND", c.objectURL("").String(), nil)
	if err != nil {
		return err
	}
	req.Header.Set("Depth", "0")
	if c.user != "" || c.pass != "" {
		req.SetBasicAuth(c.user, c.pass)
	}
	resp, err := c.client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	io.Copy(io.Discard, io.LimitReader(resp.Body, 1<<20))
	if resp.StatusCode == http.StatusOK || resp.StatusCode == http.StatusMultiStatus {
		return nil
	}
	return fmt.Errorf("webdav returned status %d", resp.StatusCode)
}

func (c *webdavClient) Put(ctx context.Context, key string, body io.Reader, size int64, contentType string) error {
	parts := strings.Split(strings.Trim(key, "/"), "/")
	for i := 1; i < len(parts); i++ {
		c.mkcol(ctx, strings.Join(parts[:i], "/"))
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPut, c.objectURL(key).String(), body)
	if err != nil {
		return err
	}
	req.ContentLength = size
	if contentType != "" {
		req.Header.Set("Content-Type", contentType)
	}
	if c.user != "" || c.pass != "" {
		req.SetBasicAuth(c.user, c.pass)
	}
	resp, err := c.client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	io.Copy(io.Discard, io.LimitReader(resp.Body, 1<<20))
	if resp.StatusCode >= 200 && resp.StatusCode < 300 {
		return nil
	}
	return fmt.Errorf("webdav put returned status %d", resp.StatusCode)
}

func (c *webdavClient) mkcol(ctx context.Context, key string) {
	req, err := http.NewRequestWithContext(ctx, "MKCOL", c.objectURL(key).String(), nil)
	if err != nil {
		return
	}
	if c.user != "" || c.pass != "" {
		req.SetBasicAuth(c.user, c.pass)
	}
	resp, err := c.client.Do(req)
	if err != nil {
		return
	}
	defer resp.Body.Close()
	io.Copy(io.Discard, io.LimitReader(resp.Body, 1<<20))
}

func (c *webdavClient) Get(ctx context.Context, key string) (io.ReadCloser, int64, error) {
	resp, err := c.request(ctx, http.MethodGet, key, nil, -1)
	if err != nil {
		return nil, 0, err
	}
	if resp.StatusCode != http.StatusOK {
		resp.Body.Close()
		return nil, 0, fmt.Errorf("webdav get returned status %d", resp.StatusCode)
	}
	return resp.Body, resp.ContentLength, nil
}

func (c *webdavClient) Stat(ctx context.Context, key string) (Object, error) {
	resp, err := c.request(ctx, http.MethodHead, key, nil, -1)
	if err != nil {
		return Object{}, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return Object{}, fmt.Errorf("webdav head returned status %d", resp.StatusCode)
	}
	size, _ := strconv.ParseInt(resp.Header.Get("Content-Length"), 10, 64)
	modified, _ := http.ParseTime(resp.Header.Get("Last-Modified"))
	return Object{Key: key, Size: size, Modified: modified}, nil
}

type davMultistatus struct {
	Responses []davResponse `xml:"response"`
}

type davResponse struct {
	Href      string        `xml:"href"`
	Propstats []davPropstat `xml:"propstat"`
}

type davPropstat struct {
	Prop davProp `xml:"prop"`
}

type davResourceType struct {
	Collection []struct{} `xml:"collection"`
}

type davProp struct {
	Length       string          `xml:"getcontentlength"`
	Modified     string          `xml:"getlastmodified"`
	ResourceType davResourceType `xml:"resourcetype"`
}

func (c *webdavClient) List(ctx context.Context, prefix string) ([]Object, error) {
	seenDirs := make(map[string]bool)
	seenFiles := make(map[string]bool)
	return c.listRecursive(ctx, prefix, seenDirs, seenFiles, 0)
}

func (c *webdavClient) listRecursive(ctx context.Context, prefix string, seenDirs, seenFiles map[string]bool, depth int) ([]Object, error) {
	if depth > 32 {
		return nil, errors.New("webdav directory depth exceeds limit")
	}
	cleanPrefix := strings.Trim(strings.TrimSpace(prefix), "/")
	if cleanPrefix != "" && seenDirs[cleanPrefix] {
		return nil, nil
	}
	if cleanPrefix != "" {
		seenDirs[cleanPrefix] = true
	}
	req, err := http.NewRequestWithContext(ctx, "PROPFIND", c.objectURL(cleanPrefix+"/").String(), nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Depth", "1")
	if c.user != "" || c.pass != "" {
		req.SetBasicAuth(c.user, c.pass)
	}
	resp, err := c.client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusMultiStatus && resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("webdav propfind returned status %d", resp.StatusCode)
	}
	var ms davMultistatus
	if err := xml.NewDecoder(io.LimitReader(resp.Body, 4<<20)).Decode(&ms); err != nil {
		return nil, err
	}
	basePath := strings.TrimRight(c.base.Path, "/") + "/"
	out := make([]Object, 0, len(ms.Responses))
	for _, r := range ms.Responses {
		href := r.Href
		parsed, err := url.Parse(href)
		if err == nil && parsed.Path != "" {
			href = parsed.Path
		}
		isDir := strings.HasSuffix(href, "/")
		for _, ps := range r.Propstats {
			if len(ps.Prop.ResourceType.Collection) > 0 {
				isDir = true
			}
		}
		key, err := url.PathUnescape(strings.TrimPrefix(href, basePath))
		if err != nil {
			continue
		}
		key = strings.Trim(key, "/")
		if key == "" || key == cleanPrefix {
			continue
		}
		if isDir {
			children, err := c.listRecursive(ctx, key, seenDirs, seenFiles, depth+1)
			if err != nil {
				return nil, err
			}
			out = append(out, children...)
			continue
		}
		if seenFiles[key] {
			continue
		}
		seenFiles[key] = true
		obj := Object{Key: key}
		for _, ps := range r.Propstats {
			if ps.Prop.Length != "" {
				obj.Size, _ = strconv.ParseInt(ps.Prop.Length, 10, 64)
			}
			if ps.Prop.Modified != "" {
				if t, err := http.ParseTime(ps.Prop.Modified); err == nil {
					obj.Modified = t
				}
			}
		}
		out = append(out, obj)
	}
	return out, nil
}

func (c *webdavClient) Delete(ctx context.Context, key string) error {
	resp, err := c.request(ctx, http.MethodDelete, key, nil, -1)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
	if resp.StatusCode == http.StatusNotFound || (resp.StatusCode >= 200 && resp.StatusCode < 300) {
		c.pruneOriginalCollection(ctx, key)
		return nil
	}
	detail := strings.TrimSpace(string(body))
	if detail != "" {
		return fmt.Errorf("webdav delete returned status %d: %s", resp.StatusCode, detail)
	}
	return fmt.Errorf("webdav delete returned status %d", resp.StatusCode)
}

func (c *webdavClient) pruneOriginalCollection(ctx context.Context, key string) {
	if !strings.HasPrefix(key, "originals/") {
		return
	}
	parent := path.Dir(key)
	if parent == "." || parent == "originals" || parent == "/" {
		return
	}
	resp, err := c.request(ctx, http.MethodDelete, parent, nil, -1)
	if err != nil {
		return
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
}
