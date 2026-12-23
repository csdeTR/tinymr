package web

import (
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io/fs"
	"log/slog"
	"net/http"
	"path"
	"strings"
	"sync"
	"time"

	"github.com/csdeTR/tinymr/internal/auth"
	"github.com/csdeTR/tinymr/internal/catalog"
	"github.com/csdeTR/tinymr/internal/config"
	"github.com/csdeTR/tinymr/internal/library"
	"github.com/csdeTR/tinymr/internal/lowmem"
	"github.com/csdeTR/tinymr/internal/remote"
	"github.com/csdeTR/tinymr/internal/settings"
	"github.com/csdeTR/tinymr/internal/store"
	"github.com/csdeTR/tinymr/internal/timeline"
	"github.com/csdeTR/tinymr/internal/transcode"
	"github.com/csdeTR/tinymr/internal/transfer"
	webassets "github.com/csdeTR/tinymr/web"
)

type Options struct {
	LowMemory        bool
	MemoryLimitBytes uint64
	AuthParams       auth.Params
	Gate             *lowmem.Gate
	TransferWorkers  int
	RemoteOptions    remote.Options
	FreeOSMemory     bool
	ToolStatus       map[string]any
	Version          string
}

type Server struct {
	cfg              config.Config
	store            *store.Store
	catalog          *catalog.Catalog
	library          *library.Manager
	transcode        *transcode.Service
	transfers        *transfer.Queue
	engine           *timeline.Engine
	passwordParams   auth.Params
	lowMemory        bool
	memoryLimitBytes uint64
	listeners        *listenerTokens
	presence         *Presence
	loginLimiter     *auth.Limiter
	setupLimiter     *auth.Limiter
	envLimiter       *auth.Limiter
	listenLimiter    *auth.Limiter
	pingLimiter      *auth.Limiter
	reauthLimiter    *auth.Limiter
	playback         *playbackHub
	uploadLocks      sync.Map
	uploadLocksMu    sync.Mutex
	uploadSweepMu    sync.Mutex
	toolStatus       map[string]any
	version          string
	handler          http.Handler

	lifecycleMu     sync.Mutex
	resetMu         sync.Mutex
	storageTests    sync.Map
	indexOnce       sync.Once
	indexBody       []byte
	rootCtx         context.Context
	serviceCancel   context.CancelFunc
	servicesStarted bool
}

func New(cfg config.Config, st *store.Store) *Server {
	return NewWithOptions(cfg, st, Options{})
}

func NewWithOptions(cfg config.Config, st *store.Store, opts Options) *Server {
	if opts.AuthParams.Memory == 0 {
		opts.AuthParams = auth.DefaultParams
	}
	if opts.LowMemory {
		if opts.Gate == nil {
			opts.Gate = lowmem.NewGate(true)
		}
		if opts.TransferWorkers == 0 {
			opts.TransferWorkers = 1
		}
		if opts.RemoteOptions.PartSize == 0 {
			opts.RemoteOptions.PartSize = 8 << 20
		}
		if opts.RemoteOptions.NumThreads == 0 {
			opts.RemoteOptions.NumThreads = 1
		}
	}
	cat := catalog.New(st)
	newRemote := func(storage settings.Storage) (remote.Client, error) {
		return remote.NewWithOptions(storage, opts.RemoteOptions)
	}
	transfers := transfer.New(transfer.Config{
		DataDir:   cfg.DataDir,
		Store:     st,
		Catalog:   cat,
		Workers:   opts.TransferWorkers,
		Gate:      opts.Gate,
		LowMemory: opts.LowMemory,
		NewRemote: newRemote,
	})
	service := transcode.New(transcode.Config{
		DataDir:      cfg.DataDir,
		FFmpeg:       cfg.FFmpeg,
		FFprobe:      cfg.FFprobe,
		LowMemory:    opts.LowMemory,
		FreeOSMemory: opts.FreeOSMemory,
	}, st, cat)
	service.SetTransferQueue(transfers)
	service.SetResourceGate(opts.Gate)
	engine := timeline.New(st.DB, cat)
	service.SetCacheWindowGuard(engine)
	service.SetAudioReplacedHook(func(trackID string) {
		engine.InvalidateTimeline(context.Background(), []string{trackID})
	})
	manager := library.New(cfg.DataDir, st, cat)
	manager.SetTransferQueue(transfers)
	toolStatus := opts.ToolStatus
	if toolStatus == nil {
		toolStatus = map[string]any{}
	}
	s := &Server{
		cfg:              cfg,
		store:            st,
		catalog:          cat,
		library:          manager,
		transcode:        service,
		transfers:        transfers,
		engine:           engine,
		passwordParams:   opts.AuthParams,
		lowMemory:        opts.LowMemory,
		memoryLimitBytes: opts.MemoryLimitBytes,
		listeners:        newListenerTokens(),
		presence:         NewPresence(),
		loginLimiter:     auth.NewLimiter(5, 5),
		setupLimiter:     auth.NewLimiter(3, 3),
		envLimiter:       auth.NewLimiter(10, 10),
		listenLimiter:    auth.NewLimiter(10, 10),
		pingLimiter:      auth.NewLimiter(600, 200),
		reauthLimiter:    auth.NewLimiter(5, 5),
		playback:         newPlaybackHub(),
		toolStatus:       toolStatus,
		version:          opts.Version,
	}
	s.handler = s.securityHeaders(s.recoverer(s.requestDeadlines(http.HandlerFunc(s.route))))
	return s
}

func (s *Server) requestDeadlines(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		limit := 30 * time.Second
		if strings.HasPrefix(r.URL.Path, "/api/admin/upload") || strings.HasPrefix(r.URL.Path, "/api/admin/assets/") ||
			(strings.HasPrefix(r.URL.Path, "/api/admin/tracks/") && strings.HasSuffix(r.URL.Path, "/original/prepare")) {
			limit = 2 * time.Hour
		}
		if r.URL.Path == "/api/listen/events" {
			next.ServeHTTP(w, r)
			return
		}
		controller := http.NewResponseController(w)
		if err := controller.SetReadDeadline(time.Now().Add(limit)); err == nil {
			defer func() { _ = controller.SetReadDeadline(time.Time{}) }()
		}
		next.ServeHTTP(w, r)
	})
}

func (s *Server) Handler() http.Handler {
	return s.handler
}

func (s *Server) Start(ctx context.Context) error {
	s.lifecycleMu.Lock()
	s.rootCtx = ctx
	serviceCtx, cancel := context.WithCancel(ctx)
	s.serviceCancel = cancel
	s.lifecycleMu.Unlock()
	if err := s.transfers.Start(serviceCtx); err != nil {
		cancel()
		return err
	}
	if err := s.transcode.Start(serviceCtx); err != nil {
		cancel()
		s.transfers.Stop()
		return err
	}
	if err := s.engine.Start(serviceCtx); err != nil {
		cancel()
		s.transcode.Stop()
		s.transfers.Stop()
		return err
	}
	s.lifecycleMu.Lock()
	s.servicesStarted = true
	s.lifecycleMu.Unlock()
	if err := s.library.Recover(serviceCtx); err != nil {
		cancel()
		return err
	}
	s.library.StartSweeper(serviceCtx)
	s.startSessionSweeper(serviceCtx)
	s.startUploadSessionSweeper(serviceCtx)
	return nil
}

func (s *Server) startSessionSweeper(ctx context.Context) {
	go func() {
		ticker := time.NewTicker(time.Hour)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				_ = s.store.DeleteExpiredSessions(ctx, time.Now().UnixMilli())
			}
		}
	}()
}

func (s *Server) Close() {
	s.stopServices()
}

func (s *Server) stopServices() bool {
	s.lifecycleMu.Lock()
	started := s.servicesStarted
	s.servicesStarted = false
	cancel := s.serviceCancel
	s.serviceCancel = nil
	s.lifecycleMu.Unlock()
	var wg sync.WaitGroup
	wg.Add(4)
	go func() {
		defer wg.Done()
		s.transcode.Stop()
	}()
	go func() {
		defer wg.Done()
		s.transfers.Stop()
	}()
	go func() {
		defer wg.Done()
		s.engine.Shutdown()
	}()
	go func() {
		defer wg.Done()
		s.playback.Close()
	}()
	if cancel != nil {
		cancel()
	}
	wg.Wait()
	return started
}

func (s *Server) restartServices(ctx context.Context) error {
	s.lifecycleMu.Lock()
	root := s.rootCtx
	if root == nil {
		root = ctx
	}
	serviceCtx, cancel := context.WithCancel(root)
	s.serviceCancel = cancel
	s.lifecycleMu.Unlock()
	if err := s.transfers.Start(serviceCtx); err != nil {
		cancel()
		return err
	}
	if err := s.transcode.Start(serviceCtx); err != nil {
		cancel()
		s.transfers.Stop()
		return err
	}
	if err := s.engine.Start(serviceCtx); err != nil {
		cancel()
		s.transcode.Stop()
		s.transfers.Stop()
		return err
	}
	s.lifecycleMu.Lock()
	s.servicesStarted = true
	s.lifecycleMu.Unlock()
	if err := s.library.Recover(serviceCtx); err != nil {
		cancel()
		return err
	}
	s.library.StartSweeper(serviceCtx)
	s.startSessionSweeper(serviceCtx)
	s.startUploadSessionSweeper(serviceCtx)
	return nil
}

func (s *Server) route(w http.ResponseWriter, r *http.Request) {
	switch {
	case r.URL.Path == "/api/health":
		s.handleHealth(w, r)
	case r.URL.Path == "/api/bootstrap":
		s.handleBootstrap(w, r)
	case r.URL.Path == "/api/setup/env":
		s.handleSetupEnv(w, r)
	case r.URL.Path == "/api/setup/storage/test":
		s.handleSetupStorageTest(w, r)
	case r.URL.Path == "/api/now":
		s.handleNow(w, r)
	case r.URL.Path == "/api/history":
		s.handleHistory(w, r)
	case r.URL.Path == "/api/listen/auth":
		s.handleListenAuth(w, r)
	case r.URL.Path == "/api/listen/ping":
		s.handleListenPing(w, r)
	case r.URL.Path == "/api/listen/events":
		s.handleListenEvents(w, r)
	case r.URL.Path == "/api/listen/leave":
		s.handleListenLeave(w, r)
	case strings.HasPrefix(r.URL.Path, "/api/stream/"):
		s.handleStream(w, r)
	case strings.HasPrefix(r.URL.Path, "/api/segment/"):
		s.handleSegment(w, r)
	case strings.HasPrefix(r.URL.Path, "/media/"):
		s.handleMedia(w, r)
	case strings.HasPrefix(r.URL.Path, "/api/admin"):
		if !s.checkCSRF(w, r) {
			return
		}
		s.handleAdmin(w, r)
	case r.URL.Path == "/":
		s.serveIndex(w, r)
	case r.URL.Path == "/play" || r.URL.Path == "/play/":
		http.Redirect(w, r, "/", http.StatusMovedPermanently)
	case r.URL.Path == "/favicon.ico":
		w.WriteHeader(http.StatusNoContent)
	case r.URL.Path == "/admin" || r.URL.Path == "/admin/" || strings.HasPrefix(r.URL.Path, "/admin/"):
		s.serveIndex(w, r)
	case strings.HasPrefix(r.URL.Path, "/api/"):
		writeError(w, http.StatusNotFound, "not_found", "接口不存在。")
	default:
		s.serveStatic(w, r)
	}
}

func (s *Server) handleAdmin(w http.ResponseWriter, r *http.Request) {
	if strings.HasPrefix(r.URL.Path, "/api/admin/assets/") {
		if _, _, ok := s.requireAdmin(w, r); !ok {
			return
		}
		s.handleAssetUpload(w, r)
		return
	}
	switch r.URL.Path {
	case "/api/admin/setup":
		s.handleSetup(w, r)
	case "/api/admin/login":
		s.handleLogin(w, r)
	case "/api/admin/logout":
		s.handleLogout(w, r)
	case "/api/admin/session":
		s.handleSession(w, r)
	case "/api/admin/account":
		s.handleAccount(w, r)
	case "/api/admin/factory-reset":
		if _, _, ok := s.requireAdmin(w, r); !ok {
			return
		}
		s.handleFactoryReset(w, r)
	case "/api/admin/settings":
		s.handleSettings(w, r)
	case "/api/admin/play-password":
		s.handlePlayPassword(w, r)
	default:
		if _, _, ok := s.requireAdmin(w, r); !ok {
			return
		}
		s.handleAdminData(w, r)
	}
}

func (s *Server) handleHealth(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		methodNotAllowed(w)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":        true,
		"app":       "tinymr",
		"time":      time.Now().UnixMilli(),
		"lowMemory": s.lowMemory,
		"tools":     s.toolStatus,
	})
}

func (s *Server) serveIndex(w http.ResponseWriter, r *http.Request) {
	s.serveContent(w, r, "index.html", "text/html; charset=utf-8", s.indexDocument())
}

func (s *Server) indexDocument() []byte {
	s.indexOnce.Do(func() {
		body, err := fs.ReadFile(webassets.FS, "index.html")
		if err != nil {
			s.indexBody = []byte("<!doctype html><title>Tiny MusicRadio</title>")
			return
		}
		html := string(body)
		for _, name := range []string{"/app.css", "/i18n.js", "/vendor/Sortable.min.js", "/vendor/hls.min.js", "/app.js"} {
			asset, err := fs.ReadFile(webassets.FS, strings.TrimPrefix(name, "/"))
			if err != nil {
				continue
			}
			sum := sha256.Sum256(asset)
			version := hex.EncodeToString(sum[:4])
			html = strings.ReplaceAll(html, `"`+name+`"`, `"`+name+`?v=`+version+`"`)
		}
		s.indexBody = []byte(html)
	})
	return s.indexBody
}

func (s *Server) serveStatic(w http.ResponseWriter, r *http.Request) {
	name := strings.TrimPrefix(path.Clean(r.URL.Path), "/")
	if name == "" || name == "." {
		name = "index.html"
	}
	if strings.HasPrefix(name, "..") {
		http.NotFound(w, r)
		return
	}
	s.serveEmbedded(w, r, name, "")
}

func (s *Server) serveEmbedded(w http.ResponseWriter, r *http.Request, name, contentType string) {
	body, err := fs.ReadFile(webassets.FS, name)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	s.serveContent(w, r, name, contentType, body)
}

func (s *Server) serveContent(w http.ResponseWriter, r *http.Request, name, contentType string, body []byte) {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		methodNotAllowed(w)
		return
	}
	if contentType == "" {
		contentType = contentTypeFor(name)
	}
	sum := sha256.Sum256(body)
	etag := `"` + hex.EncodeToString(sum[:16]) + `"`
	w.Header().Set("ETag", etag)
	compressible := isCompressible(contentType)
	if compressible {
		w.Header().Set("Vary", "Accept-Encoding")
	}
	if r.URL.Query().Get("v") != "" && !strings.HasPrefix(contentType, "text/html") {
		w.Header().Set("Cache-Control", "public, max-age=31536000, immutable")
	} else {
		w.Header().Set("Cache-Control", "no-cache")
	}
	if match := r.Header.Get("If-None-Match"); match != "" && strings.Contains(match, etag) {
		w.WriteHeader(http.StatusNotModified)
		return
	}
	payload := body
	if compressible && len(body) > 1024 && acceptsGzip(r.Header.Get("Accept-Encoding")) {
		var buf bytes.Buffer
		zw := gzip.NewWriter(&buf)
		if _, err := zw.Write(body); err != nil {
			http.Error(w, "compression failed", http.StatusInternalServerError)
			return
		}
		if err := zw.Close(); err != nil {
			http.Error(w, "compression failed", http.StatusInternalServerError)
			return
		}
		payload = buf.Bytes()
		w.Header().Set("Content-Encoding", "gzip")
	}
	w.Header().Set("Content-Type", contentType)
	w.Header().Set("Content-Length", fmt.Sprintf("%d", len(payload)))
	if r.Method == http.MethodHead {
		w.WriteHeader(http.StatusOK)
		return
	}
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(payload)
}

func acceptsGzip(header string) bool {
	for _, part := range strings.Split(header, ",") {
		fields := strings.Split(strings.TrimSpace(part), ";")
		if !strings.EqualFold(strings.TrimSpace(fields[0]), "gzip") {
			continue
		}
		disabled := false
		for _, param := range fields[1:] {
			if strings.TrimSpace(param) == "q=0" {
				disabled = true
			}
		}
		return !disabled
	}
	return false
}

func isCompressible(contentType string) bool {
	return strings.HasPrefix(contentType, "text/") ||
		strings.HasPrefix(contentType, "application/json") ||
		strings.HasPrefix(contentType, "application/javascript") ||
		strings.HasPrefix(contentType, "image/svg")
}

func contentTypeFor(name string) string {
	switch path.Ext(name) {
	case ".html":
		return "text/html; charset=utf-8"
	case ".css":
		return "text/css; charset=utf-8"
	case ".js":
		return "text/javascript; charset=utf-8"
	case ".json":
		return "application/json; charset=utf-8"
	case ".webp":
		return "image/webp"
	case ".svg":
		return "image/svg+xml"
	case ".png":
		return "image/png"
	case ".jpg", ".jpeg":
		return "image/jpeg"
	case ".ico":
		return "image/x-icon"
	case ".ttf":
		return "font/ttf"
	case ".woff2":
		return "font/woff2"
	case ".woff":
		return "font/woff"
	case ".otf":
		return "font/otf"
	default:
		return "application/octet-stream"
	}
}

func (s *Server) securityHeaders(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("X-Frame-Options", "DENY")
		h.Set("Referrer-Policy", "same-origin")
		h.Set("Content-Security-Policy", "default-src 'self'; script-src 'self'; worker-src 'self' blob:; style-src 'self' 'unsafe-inline'; img-src 'self' data: blob: https:; font-src 'self' data: https:; connect-src 'self'; media-src 'self' blob:; object-src 'none'; base-uri 'none'; frame-ancestors 'none'")
		if strings.HasPrefix(r.URL.Path, "/api/") {
			h.Set("Cache-Control", "no-store")
		}
		next.ServeHTTP(w, r)
	})
}

func (s *Server) recoverer(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer func() {
			if rec := recover(); rec != nil {
				slog.Error("request panic", "path", r.URL.Path, "panic", rec)
				writeError(w, http.StatusInternalServerError, "internal", "服务器内部错误。")
			}
		}()
		next.ServeHTTP(w, r)
	})
}

func writeJSON(w http.ResponseWriter, status int, value any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(value)
}

func writeError(w http.ResponseWriter, status int, code, message string) {
	writeErrorDetail(w, status, code, message, "")
}

func writeErrorDetail(w http.ResponseWriter, status int, code, message, detail string) {
	errBody := map[string]string{"code": code, "message": message}
	if detail != "" {
		errBody["detail"] = detail
	}
	writeJSON(w, status, map[string]any{"error": errBody})
}

func methodNotAllowed(w http.ResponseWriter) {
	writeError(w, http.StatusMethodNotAllowed, "method_not_allowed", "请求方法不允许。")
}
