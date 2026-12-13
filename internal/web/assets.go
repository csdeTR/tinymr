package web

import (
	"bufio"
	"context"
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"image"
	_ "image/jpeg"
	_ "image/png"
	"io"
	"mime/multipart"
	"net"
	"net/http"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"strings"
	"time"
)

var assetKinds = map[string][]string{
	"font":     {".woff2", ".woff", ".ttf", ".otf"},
	"bg-dark":  {".webp", ".png", ".jpg", ".jpeg"},
	"bg-light": {".webp", ".png", ".jpg", ".jpeg"},
	"bg-play":  {".webp", ".png", ".jpg", ".jpeg"},
	"bg-admin": {".webp", ".png", ".jpg", ".jpeg"},
	"icon":     {".png", ".ico"},
	"artwork":  {".png", ".jpg", ".jpeg"},
}

func (s *Server) handleAssetUpload(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		methodNotAllowed(w)
		return
	}
	kind := strings.TrimPrefix(r.URL.Path, "/api/admin/assets/")
	if kind == "font-url" {
		s.handleFontURL(w, r)
		return
	}
	exts, ok := assetKinds[kind]
	if !ok {
		writeError(w, http.StatusNotFound, "unknown_asset_kind", "未知的素材类型。")
		return
	}
	maxBytes := int64(64 << 20)
	if kind == "artwork" {
		maxBytes = 8 << 20
	}
	r.Body = http.MaxBytesReader(w, r.Body, maxBytes)
	if err := r.ParseMultipartForm(8 << 20); err != nil {
		writeError(w, http.StatusRequestEntityTooLarge, "upload_too_large", fmt.Sprintf("素材超过 %d MB 限制。", maxBytes>>20))
		return
	}
	header, file, err := firstUploadedFile(r)
	if err != nil {
		writeError(w, http.StatusBadRequest, "no_files", "未收到文件。")
		return
	}
	defer file.Close()
	ext := strings.ToLower(filepath.Ext(header.Filename))
	allowed := false
	for _, want := range exts {
		if ext == want {
			allowed = true
			break
		}
	}
	if !allowed {
		writeError(w, http.StatusBadRequest, "unsupported_type", "文件类型不受支持。")
		return
	}
	dir := filepath.Join(s.cfg.DataDir, "assets", kind)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		writeErrorDetail(w, http.StatusInternalServerError, "asset_failed", "创建素材目录失败。", err.Error())
		return
	}
	name, err := randomAssetName(ext)
	if err != nil {
		writeErrorDetail(w, http.StatusInternalServerError, "asset_failed", "生成素材名失败。", err.Error())
		return
	}
	target := filepath.Join(dir, name)
	tmp, err := os.CreateTemp(dir, ".asset-*")
	if err != nil {
		writeErrorDetail(w, http.StatusInternalServerError, "asset_failed", "保存素材失败。", err.Error())
		return
	}
	tmpName := tmp.Name()
	defer os.Remove(tmpName)
	if _, err := io.Copy(tmp, file); err != nil {
		tmp.Close()
		writeError(w, http.StatusBadRequest, "upload_too_large", "素材超过大小限制。")
		return
	}
	if err := tmp.Close(); err != nil {
		writeErrorDetail(w, http.StatusInternalServerError, "asset_failed", "保存素材失败。", err.Error())
		return
	}
	if err := os.Chmod(tmpName, 0o644); err != nil {
		writeErrorDetail(w, http.StatusInternalServerError, "asset_failed", "保存素材失败。", err.Error())
		return
	}
	if kind == "artwork" {
		img, err := os.Open(tmpName)
		if err != nil {
			writeErrorDetail(w, http.StatusInternalServerError, "asset_failed", "保存素材失败。", err.Error())
			return
		}
		cfg, format, decodeErr := image.DecodeConfig(img)
		img.Close()
		extOK := (ext == ".png" && format == "png") || ((ext == ".jpg" || ext == ".jpeg") && format == "jpeg")
		if decodeErr != nil || !extOK {
			writeError(w, http.StatusBadRequest, "invalid_image", "图片文件无效。")
			return
		}
		if cfg.Width > 1000 || cfg.Height > 1000 {
			writeError(w, http.StatusBadRequest, "artwork_too_large", "专辑图片不能超过 1000x1000。")
			return
		}
	}
	if err := os.Rename(tmpName, target); err != nil {
		writeErrorDetail(w, http.StatusInternalServerError, "asset_failed", "保存素材失败。", err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"url":  "/media/" + kind + "/" + name,
		"kind": kind,
	})
}

func firstUploadedFile(r *http.Request) (*multipart.FileHeader, multipart.File, error) {
	if r.MultipartForm == nil {
		return nil, nil, http.ErrMissingFile
	}
	headers := append([]*multipart.FileHeader{}, r.MultipartForm.File["file"]...)
	headers = append(headers, r.MultipartForm.File["files"]...)
	if len(headers) == 0 {
		return nil, nil, http.ErrMissingFile
	}
	file, err := headers[0].Open()
	if err != nil {
		return nil, nil, err
	}
	return headers[0], file, nil
}

func randomAssetName(ext string) (string, error) {
	var raw [8]byte
	if _, err := rand.Read(raw[:]); err != nil {
		return "", err
	}
	return hex.EncodeToString(raw[:]) + ext, nil
}

func (s *Server) handleMedia(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		methodNotAllowed(w)
		return
	}
	clean := path.Clean(strings.TrimPrefix(r.URL.Path, "/media/"))
	if clean == "." || clean == "" || strings.HasPrefix(clean, "..") || strings.Contains(clean, "/../") {
		http.NotFound(w, r)
		return
	}
	parts := strings.Split(clean, "/")
	if len(parts) != 2 {
		http.NotFound(w, r)
		return
	}
	if _, ok := assetKinds[parts[0]]; !ok {
		http.NotFound(w, r)
		return
	}
	target := filepath.Join(s.cfg.DataDir, "assets", parts[0], parts[1])
	info, err := os.Stat(target)
	if err != nil || info.IsDir() {
		http.NotFound(w, r)
		return
	}
	f, err := os.Open(target)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	defer f.Close()
	w.Header().Set("Cache-Control", "public, max-age=31536000, immutable")
	w.Header().Set("Content-Type", contentTypeFor(target))
	http.ServeContent(w, r, info.Name(), info.ModTime(), f)
}

func (s *Server) handleFontURL(w http.ResponseWriter, r *http.Request) {
	var body struct {
		URL string `json:"url"`
	}
	if !decodeJSON(w, r, &body) {
		return
	}
	parsed, err := url.Parse(strings.TrimSpace(body.URL))
	if err != nil || (parsed.Scheme != "http" && parsed.Scheme != "https") || parsed.Host == "" {
		writeError(w, http.StatusBadRequest, "invalid_url", "字体 URL 无效。")
		return
	}
	if !publicHost(parsed.Hostname()) {
		writeError(w, http.StatusBadRequest, "invalid_url", "不允许访问本机或私有地址。")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 30*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, parsed.String(), nil)
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid_url", "字体 URL 无效。")
		return
	}
	resp, err := publicFontClient().Do(req)
	if err != nil {
		writeError(w, http.StatusBadGateway, "font_fetch_failed", "下载字体失败。")
		return
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		writeError(w, http.StatusBadGateway, "font_fetch_failed", "字体服务器返回异常状态。")
		return
	}
	reader := bufio.NewReader(resp.Body)
	head, err := reader.Peek(4)
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid_font", "无法识别字体文件。")
		return
	}
	ext := fontExtension(head)
	if ext == "" {
		writeError(w, http.StatusBadRequest, "invalid_font", "无法识别字体文件。")
		return
	}
	dir := filepath.Join(s.cfg.DataDir, "assets", "font")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		writeErrorDetail(w, http.StatusInternalServerError, "asset_failed", "保存字体失败。", err.Error())
		return
	}
	name, err := randomAssetName(ext)
	if err != nil {
		writeErrorDetail(w, http.StatusInternalServerError, "asset_failed", "保存字体失败。", err.Error())
		return
	}
	tmp, err := os.CreateTemp(dir, ".asset-*")
	if err != nil {
		writeErrorDetail(w, http.StatusInternalServerError, "asset_failed", "保存字体失败。", err.Error())
		return
	}
	tmpName := tmp.Name()
	defer os.Remove(tmpName)
	written, err := io.Copy(tmp, io.LimitReader(reader, 64<<20+1))
	if err != nil {
		tmp.Close()
		writeError(w, http.StatusBadGateway, "font_fetch_failed", "下载字体失败。")
		return
	}
	if written > 64<<20 {
		tmp.Close()
		writeError(w, http.StatusRequestEntityTooLarge, "font_too_large", "字体超过 64MB 限制。")
		return
	}
	if err := tmp.Close(); err != nil {
		writeErrorDetail(w, http.StatusInternalServerError, "asset_failed", "保存字体失败。", err.Error())
		return
	}
	if err := os.Chmod(tmpName, 0o644); err != nil {
		writeErrorDetail(w, http.StatusInternalServerError, "asset_failed", "保存字体失败。", err.Error())
		return
	}
	if err := os.Rename(tmpName, filepath.Join(dir, name)); err != nil {
		writeErrorDetail(w, http.StatusInternalServerError, "asset_failed", "保存字体失败。", err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"url": "/media/font/" + name})
}

func fontExtension(head []byte) string {
	if len(head) < 4 {
		return ""
	}
	switch string(head[:4]) {
	case "wOF2":
		return ".woff2"
	case "wOFF":
		return ".woff"
	case "OTTO":
		return ".otf"
	}
	if head[0] == 0 && head[1] == 1 && head[2] == 0 && head[3] == 0 {
		return ".ttf"
	}
	return ""
}

func publicHost(host string) bool {
	if host == "" || strings.EqualFold(host, "localhost") {
		return false
	}
	if ip := net.ParseIP(host); ip != nil {
		return publicAddr(ip)
	}
	addrs, err := net.LookupIP(host)
	if err != nil || len(addrs) == 0 {
		return false
	}
	for _, ip := range addrs {
		if !publicAddr(ip) {
			return false
		}
	}
	return true
}

func publicAddr(ip net.IP) bool {
	return !(ip.IsLoopback() || ip.IsPrivate() || ip.IsLinkLocalUnicast() || ip.IsUnspecified() || ip.IsMulticast())
}

func publicFontClient() *http.Client {
	dialer := &net.Dialer{Timeout: 10 * time.Second, KeepAlive: 30 * time.Second}
	transport := &http.Transport{
		Proxy:                 nil,
		DialContext:           publicDialContext(dialer),
		TLSHandshakeTimeout:   10 * time.Second,
		ResponseHeaderTimeout: 15 * time.Second,
	}
	return &http.Client{
		Transport: transport,
		Timeout:   30 * time.Second,
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			if len(via) >= 3 {
				return fmt.Errorf("too many redirects")
			}
			if req.URL.Scheme != "http" && req.URL.Scheme != "https" {
				return fmt.Errorf("redirect scheme is not allowed")
			}
			if !publicHost(req.URL.Hostname()) {
				return fmt.Errorf("redirect target is not public")
			}
			return nil
		},
	}
}

func publicDialContext(dialer *net.Dialer) func(context.Context, string, string) (net.Conn, error) {
	return func(ctx context.Context, network, addr string) (net.Conn, error) {
		host, port, err := net.SplitHostPort(addr)
		if err != nil {
			return nil, err
		}
		addresses, err := net.DefaultResolver.LookupIPAddr(ctx, host)
		if err != nil || len(addresses) == 0 {
			return nil, fmt.Errorf("resolve %s failed", host)
		}
		var lastErr error
		for _, address := range addresses {
			if !publicAddr(address.IP) {
				continue
			}
			conn, err := dialer.DialContext(ctx, network, net.JoinHostPort(address.IP.String(), port))
			if err == nil {
				return conn, nil
			}
			lastErr = err
		}
		if lastErr == nil {
			lastErr = fmt.Errorf("no public address for %s", host)
		}
		return nil, lastErr
	}
}
