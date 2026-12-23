package remote

import (
	"bytes"
	"context"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"path"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/csdeTR/tinymr/internal/settings"
)

type webdavClient struct {
	base   *url.URL
	user   string
	pass   string
	client *http.Client

	dirMu sync.Mutex
	dirs  map[string]bool
}

func newWebDAV(st settings.Storage) (Client, error) {
	raw := strings.TrimSpace(st.URL)
	if raw == "" {
		return nil, errors.New("webdav url is required")
	}
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" || (u.Scheme != "http" && u.Scheme != "https") {
		return nil, errors.New("invalid webdav url")
	}
	if u.RawQuery != "" || u.Fragment != "" {
		return nil, errors.New("webdav url must not contain a query or fragment")
	}
	transport, err := newHTTPTransport(30 * time.Second)
	if err != nil {
		return nil, err
	}
	return &webdavClient{
		base:   u,
		user:   st.Username,
		pass:   st.Password,
		client: &http.Client{Transport: transport},
		dirs:   make(map[string]bool),
	}, nil
}

func (c *webdavClient) objectURL(key string) *url.URL {
	u := *c.base
	basePath := strings.TrimRight(c.base.Path, "/")
	trailing := strings.HasSuffix(key, "/")
	key = strings.Trim(key, "/")
	if key == "" {
		u.Path = basePath + "/"
	} else {
		u.Path = basePath + "/" + key
		if trailing {
			u.Path += "/"
		}
	}
	u.RawPath = ""
	u.RawQuery = ""
	u.Fragment = ""
	return &u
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
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	resp.Body.Close()
	switch resp.StatusCode {
	case http.StatusOK:
	case http.StatusMultiStatus:
		var ms davMultistatus
		if err := xml.Unmarshal(body, &ms); err != nil {
			return fmt.Errorf("webdav propfind: %w", err)
		}
		found := false
		for _, response := range ms.Responses {
			if key, _ := responsePath(c.base.Path, response); key == "" {
				found = true
				break
			}
		}
		if !found {
			return fmt.Errorf("%w: %s", ErrPathNotFound, c.objectURL("").String())
		}
	case http.StatusUnauthorized, http.StatusForbidden:
		return fmt.Errorf("%w: %s", ErrUnauthorized, c.objectURL("").String())
	case http.StatusNotFound:
		return fmt.Errorf("%w: %s", ErrPathNotFound, c.objectURL("").String())
	default:
		return &OpError{Op: "webdav propfind", Status: resp.StatusCode, Err: errors.New("connection failed")}
	}
	key := probeKey()
	probe := []byte("tinymr")
	if _, err := PutVerified(ctx, c, key, bytes.NewReader(probe), int64(len(probe)), "text/plain"); err != nil {
		return c.testWriteError(err)
	}
	cleanup := context.WithoutCancel(ctx)
	if err := c.Delete(cleanup, key); err != nil {
		return fmt.Errorf("delete test object: %w", err)
	}
	return nil
}

func (c *webdavClient) testWriteError(err error) error {
	var op *OpError
	if errors.As(err, &op) {
		switch op.Status {
		case http.StatusUnauthorized, http.StatusForbidden:
			return fmt.Errorf("%w: %v", ErrUnauthorized, err)
		case http.StatusNotFound, http.StatusConflict:
			return fmt.Errorf("%w: %v", ErrPathNotFound, err)
		}
	}
	return err
}

func (c *webdavClient) ensureDir(ctx context.Context, key string) error {
	if key == "" {
		return nil
	}
	c.dirMu.Lock()
	created := c.dirs[key]
	c.dirMu.Unlock()
	if created {
		return nil
	}
	req, err := http.NewRequestWithContext(ctx, "MKCOL", c.objectURL(key).String(), nil)
	if err != nil {
		return err
	}
	if c.user != "" || c.pass != "" {
		req.SetBasicAuth(c.user, c.pass)
	}
	resp, err := c.client.Do(req)
	if err != nil {
		return err
	}
	io.Copy(io.Discard, io.LimitReader(resp.Body, 1<<20))
	resp.Body.Close()
	switch resp.StatusCode {
	case http.StatusOK, http.StatusCreated, http.StatusNoContent, http.StatusMethodNotAllowed:
		c.dirMu.Lock()
		c.dirs[key] = true
		c.dirMu.Unlock()
		return nil
	default:
		return &OpError{Op: "webdav mkcol", Status: resp.StatusCode, Err: errors.New("cannot create directory")}
	}
}

func (c *webdavClient) clearDirs(key string) {
	parts := strings.Split(strings.Trim(key, "/"), "/")
	c.dirMu.Lock()
	for i := 1; i < len(parts); i++ {
		delete(c.dirs, strings.Join(parts[:i], "/"))
	}
	c.dirMu.Unlock()
}

func (c *webdavClient) Put(ctx context.Context, key string, body io.Reader, size int64, contentType string) error {
	parts := strings.Split(strings.Trim(key, "/"), "/")
	for i := 1; i < len(parts); i++ {
		if err := c.ensureDir(ctx, strings.Join(parts[:i], "/")); err != nil {
			return err
		}
	}
	err := c.put(ctx, key, body, size, contentType)
	var op *OpError
	if errors.As(err, &op) && op.Status == http.StatusConflict {
		if seeker, ok := body.(io.Seeker); ok {
			if _, seekErr := seeker.Seek(0, io.SeekStart); seekErr == nil {
				c.clearDirs(key)
				for i := 1; i < len(parts); i++ {
					if err := c.ensureDir(ctx, strings.Join(parts[:i], "/")); err != nil {
						return err
					}
				}
				return c.put(ctx, key, body, size, contentType)
			}
		}
	}
	return err
}

func (c *webdavClient) put(ctx context.Context, key string, body io.Reader, size int64, contentType string) error {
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
	detail, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
	resp.Body.Close()
	if resp.StatusCode >= 200 && resp.StatusCode < 300 {
		return nil
	}
	message := strings.TrimSpace(string(detail))
	if message == "" {
		message = "upload failed"
	}
	return &OpError{Op: "webdav put", Status: resp.StatusCode, Err: errors.New(message)}
}

func (c *webdavClient) Get(ctx context.Context, key string) (io.ReadCloser, int64, error) {
	resp, err := c.request(ctx, http.MethodGet, key, nil, -1)
	if err != nil {
		return nil, 0, err
	}
	if resp.StatusCode == http.StatusNotFound {
		resp.Body.Close()
		return nil, 0, ErrNotFound
	}
	if resp.StatusCode != http.StatusOK {
		resp.Body.Close()
		return nil, 0, &OpError{Op: "webdav get", Status: resp.StatusCode, Err: errors.New("download failed")}
	}
	return resp.Body, resp.ContentLength, nil
}

type davMultistatus struct {
	Responses []davResponse `xml:"response"`
}

type davResponse struct {
	Href      string        `xml:"href"`
	Propstats []davPropstat `xml:"propstat"`
}

type davPropstat struct {
	Prop   davProp `xml:"prop"`
	Status string  `xml:"status"`
}

type davResourceType struct {
	Collection []struct{} `xml:"collection"`
}

type davProp struct {
	Length       string          `xml:"getcontentlength"`
	Modified     string          `xml:"getlastmodified"`
	ResourceType davResourceType `xml:"resourcetype"`
}

func (c *webdavClient) propfindStat(ctx context.Context, key string) (Object, error) {
	req, err := http.NewRequestWithContext(ctx, "PROPFIND", c.objectURL(strings.Trim(key, "/")).String(), nil)
	if err != nil {
		return Object{}, err
	}
	req.Header.Set("Depth", "0")
	if c.user != "" || c.pass != "" {
		req.SetBasicAuth(c.user, c.pass)
	}
	resp, err := c.client.Do(req)
	if err != nil {
		return Object{}, err
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusNotFound {
		return Object{}, ErrNotFound
	}
	if resp.StatusCode != http.StatusMultiStatus && resp.StatusCode != http.StatusOK {
		return Object{}, &OpError{Op: "webdav propfind", Status: resp.StatusCode, Err: errors.New("stat failed")}
	}
	var ms davMultistatus
	if err := xml.NewDecoder(resp.Body).Decode(&ms); err != nil {
		return Object{}, err
	}
	for _, r := range ms.Responses {
		obj := objectFromResponse(key, r)
		if obj.Key != "" {
			return obj, nil
		}
	}
	return Object{}, ErrNotFound
}

func (c *webdavClient) Stat(ctx context.Context, key string) (Object, error) {
	resp, err := c.request(ctx, http.MethodHead, key, nil, -1)
	if err != nil {
		return Object{}, err
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusNotFound {
		return Object{}, ErrNotFound
	}
	if resp.StatusCode != http.StatusOK {
		if resp.StatusCode == http.StatusMethodNotAllowed || resp.StatusCode == http.StatusNotImplemented {
			return c.propfindStat(ctx, key)
		}
		return Object{}, &OpError{Op: "webdav head", Status: resp.StatusCode, Err: errors.New("stat failed")}
	}
	rawLength := resp.Header.Get("Content-Length")
	size, parseErr := strconv.ParseInt(rawLength, 10, 64)
	if rawLength == "" || parseErr != nil {
		return c.propfindStat(ctx, key)
	}
	modified, _ := http.ParseTime(resp.Header.Get("Last-Modified"))
	return Object{Key: key, Size: size, Modified: modified}, nil
}

func (c *webdavClient) List(ctx context.Context, prefix string) ([]Object, error) {
	seenDirs := make(map[string]bool)
	seenFiles := make(map[string]bool)
	objects, err := c.listRecursive(ctx, prefix, seenDirs, seenFiles, 0)
	if err != nil {
		return nil, err
	}
	sort.Slice(objects, func(i, j int) bool { return objects[i].Key < objects[j].Key })
	return objects, nil
}

func (c *webdavClient) listDir(ctx context.Context, prefix string) ([]string, []Object, error) {
	target := ""
	if prefix != "" {
		target = prefix + "/"
	}
	req, err := http.NewRequestWithContext(ctx, "PROPFIND", c.objectURL(target).String(), nil)
	if err != nil {
		return nil, nil, err
	}
	req.Header.Set("Depth", "1")
	if c.user != "" || c.pass != "" {
		req.SetBasicAuth(c.user, c.pass)
	}
	resp, err := c.client.Do(req)
	if err != nil {
		return nil, nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusMultiStatus && resp.StatusCode != http.StatusOK {
		return nil, nil, &OpError{Op: "webdav propfind", Status: resp.StatusCode, Err: errors.New("list failed")}
	}
	var dirs []string
	var files []Object
	decoder := xml.NewDecoder(resp.Body)
	for {
		token, err := decoder.Token()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return nil, nil, err
		}
		start, ok := token.(xml.StartElement)
		if !ok || start.Name.Local != "response" {
			continue
		}
		var response davResponse
		if err := decoder.DecodeElement(&response, &start); err != nil {
			return nil, nil, err
		}
		key, isDir := responsePath(c.base.Path, response)
		if key == "" || key == prefix {
			continue
		}
		if prefix != "" && key != prefix && !strings.HasPrefix(key, prefix+"/") {
			continue
		}
		if isDir {
			dirs = append(dirs, key)
			continue
		}
		files = append(files, objectFromResponse(key, response))
	}
	return dirs, files, nil
}

func responsePath(basePath string, response davResponse) (string, bool) {
	href := response.Href
	isDir := strings.HasSuffix(href, "/")
	if parsed, err := url.Parse(href); err == nil && parsed.Path != "" {
		href = parsed.Path
	}
	for _, ps := range response.Propstats {
		if len(ps.Prop.ResourceType.Collection) > 0 {
			isDir = true
		}
	}
	base := strings.TrimRight(basePath, "/")
	if base != "" {
		if strings.HasPrefix(href, base+"/") {
			href = href[len(base):]
		} else if href == base {
			href = ""
		}
	}
	return strings.Trim(href, "/"), isDir
}

func objectFromResponse(key string, response davResponse) Object {
	obj := Object{Key: strings.Trim(key, "/")}
	for _, ps := range response.Propstats {
		if ps.Status != "" && !strings.Contains(ps.Status, "200") {
			continue
		}
		if ps.Prop.Length != "" {
			obj.Size, _ = strconv.ParseInt(ps.Prop.Length, 10, 64)
		}
		if ps.Prop.Modified != "" {
			if t, err := http.ParseTime(ps.Prop.Modified); err == nil {
				obj.Modified = t
			}
		}
	}
	return obj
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
	dirs, files, err := c.listDir(ctx, cleanPrefix)
	if err != nil {
		return nil, err
	}
	out := make([]Object, 0, len(files))
	for _, file := range files {
		if seenFiles[file.Key] {
			continue
		}
		seenFiles[file.Key] = true
		out = append(out, file)
	}
	for _, dir := range dirs {
		children, err := c.listRecursive(ctx, dir, seenDirs, seenFiles, depth+1)
		if err != nil {
			return nil, err
		}
		out = append(out, children...)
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
	if detail == "" {
		detail = "delete failed"
	}
	return &OpError{Op: "webdav delete", Status: resp.StatusCode, Err: errors.New(detail)}
}

func (c *webdavClient) pruneOriginalCollection(ctx context.Context, key string) {
	if !strings.HasPrefix(key, "originals/") {
		return
	}
	parent := path.Dir(key)
	if parent == "." || parent == "originals" || parent == "/" {
		return
	}
	objects, err := c.List(ctx, parent+"/")
	if err != nil || len(objects) > 0 {
		return
	}
	resp, err := c.request(ctx, http.MethodDelete, parent, nil, -1)
	if err != nil {
		return
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
}
