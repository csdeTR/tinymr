package main

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/csdeTR/tinymr/internal/apptime"
	"github.com/csdeTR/tinymr/internal/auth"
	"github.com/csdeTR/tinymr/internal/config"
	"github.com/csdeTR/tinymr/internal/instance"
	"github.com/csdeTR/tinymr/internal/lowmem"
	"github.com/csdeTR/tinymr/internal/maintenance"
	"github.com/csdeTR/tinymr/internal/settings"
	"github.com/csdeTR/tinymr/internal/store"
	"github.com/csdeTR/tinymr/internal/web"
)

var version = "1.0.3"

type exitError struct {
	code int
	err  error
}

func (e *exitError) Error() string { return e.err.Error() }

func main() {
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, "tinymr:", err)
		var exit *exitError
		if errors.As(err, &exit) {
			os.Exit(exit.code)
		}
		os.Exit(1)
	}
}

func run() error {
	baseDir := executableDir()
	fs := flag.NewFlagSet("tinymr", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	configPath := fs.String("config", defaultConfigPath(baseDir), "path to config.json")
	reset := fs.Bool("reset", false, "reset all data and return to initial setup")
	resetAccess := fs.Bool("reset-access", false, "reset admin credentials to admin/admin123")
	lowMemory := fs.Bool("low-memory", false, "force low-memory mode")
	noLowMemory := fs.Bool("no-low-memory", false, "force standard mode")
	healthcheck := fs.Bool("healthcheck", false, "check the configured listen address and exit")
	if err := fs.Parse(os.Args[1:]); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			printUsage(os.Stdout)
			return nil
		}
		printUsage(os.Stderr)
		return &exitError{code: 2, err: err}
	}
	lowSet, noLowSet := false, false
	fs.Visit(func(f *flag.Flag) {
		switch f.Name {
		case "low-memory":
			lowSet = true
		case "no-low-memory":
			noLowSet = true
		}
	})
	if rest := fs.Args(); len(rest) > 0 {
		if len(rest) == 1 && rest[0] == "help" {
			printUsage(os.Stdout)
			return nil
		}
		printUsage(os.Stderr)
		return &exitError{code: 2, err: fmt.Errorf("unknown argument: %s", rest[0])}
	}
	if *reset && *resetAccess {
		return &exitError{code: 2, err: errors.New("-reset and -reset-access cannot be used together")}
	}

	cfg, err := config.LoadWithBase(*configPath, baseDir)
	if err != nil {
		return err
	}
	slog.SetDefault(slog.New(newLogHandler(parseLevel(cfg.LogLevel))))
	if *healthcheck {
		return runHealthcheck(cfg)
	}

	maintenanceCommand := *reset || *resetAccess
	decision, err := resolveRuntimeMode(lowSet, *lowMemory, noLowSet, *noLowMemory, maintenanceCommand)
	if err != nil {
		return &exitError{code: exitConfig, err: err}
	}
	lowMode := decision.Mode == lowmem.ModeLow
	memoryLimit := lowmem.MemoryLimitFor(decision.MemoryBytes)
	if lowMode {
		lowmem.Apply(memoryLimit)
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	signals := make(chan os.Signal, 2)
	signal.Notify(signals, syscall.SIGINT, syscall.SIGTERM)
	defer signal.Stop(signals)
	go func() {
		<-signals
		cancel()
		<-signals
		slog.Warn("second signal, exiting immediately")
		os.Exit(1)
	}()

	if maintenanceCommand {
		if err := cfg.EnsureDirs(); err != nil {
			return err
		}
		lock, err := instance.Acquire(cfg.DataDir)
		if err != nil {
			return err
		}
		defer lock.Close()
		if err := maintenance.CheckStopped(ctx, cfg); err != nil {
			return err
		}
		st, err := store.OpenWithOptions(ctx, cfg.DBPath(), store.Options{LowMemory: lowMode})
		if err != nil {
			return err
		}
		defer st.Close()
		if *reset {
			return runReset(ctx, cfg, st)
		}
		stored, err := settings.Load(ctx, st.DB)
		if err != nil {
			return fmt.Errorf("load settings: %w", err)
		}
		params := auth.DefaultParams
		if lowMode || stored.LowMemory.WeakPasswordHash {
			params = auth.WeakParams
		}
		return runResetAccess(ctx, st, params)
	}

	if err := cfg.EnsureDirs(); err != nil {
		return err
	}
	lock, err := instance.Acquire(cfg.DataDir)
	if err != nil {
		return err
	}
	defer lock.Close()

	toolStatus := web.ProbeTools(ctx, cfg.FFmpeg, cfg.FFprobe)
	for _, name := range []string{"ffmpeg", "ffprobe"} {
		status, _ := toolStatus[name].(map[string]any)
		if ok, _ := status["ok"].(bool); !ok {
			slog.Warn("media tool unavailable", "tool", name, "path", status["path"], "error", status["error"])
		}
	}

	st, stored, err := openRuntimeStore(ctx, cfg.DBPath(), lowMode)
	if err != nil {
		return err
	}
	defer st.Close()
	eff := stored.EffectiveLowMemory(lowMode)
	if eff.LimitGoMemory && !lowMode {
		lowmem.Apply(memoryLimit)
	}
	passwordParams, err := handlePasswordBudget(ctx, st, lowMode, stored)
	if err != nil {
		return err
	}
	if changed, err := maintenance.EnsurePlayPasswordConsistent(ctx, st); err != nil {
		slog.Warn("check play password consistency", "error", err)
	} else if changed {
		slog.Warn("play password was enabled without a stored hash, disabled automatically")
	}
	if err := apptime.Set(stored.Timezone); err != nil {
		slog.Warn("invalid stored timezone", "timezone", stored.Timezone, "error", err)
		_ = apptime.Set("UTC")
	}

	srv := web.NewWithOptions(cfg, st, web.Options{
		LowMemory:        lowMode,
		MemoryLimitBytes: decision.MemoryBytes,
		AuthParams:       passwordParams,
		FreeOSMemory:     eff.LimitGoMemory,
		ToolStatus:       toolStatus,
		Version:          version,
	})
	if lowMode {
		slog.Info("low-memory mode enabled",
			"reason", decision.Source,
			"mem_mb", decision.MemoryBytes>>20,
			"argon2_memory_kib", auth.WeakParams.Memory,
			"gomemlimit_mb", memoryLimit>>20,
			"gogc", 50,
			"ffmpeg_threads", 1,
			"workers", 1,
		)
	}
	if err := srv.Start(ctx); err != nil {
		return err
	}
	server := &http.Server{
		Addr:              cfg.Listen,
		Handler:           srv.Handler(),
		ReadHeaderTimeout: 10 * time.Second,
		IdleTimeout:       120 * time.Second,
		BaseContext: func(net.Listener) context.Context {
			return ctx
		},
	}

	errCh := make(chan error, 1)
	go func() {
		slog.Info("tinymr listening", "addr", cfg.Listen, "data", cfg.DataDir, "low_memory", lowMode)
		if err := server.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			errCh <- err
		}
	}()

	select {
	case err := <-errCh:
		return err
	case <-ctx.Done():
	}

	shutdownCtx, cancelShutdown := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancelShutdown()
	done := make(chan struct{})
	go func() {
		var wg sync.WaitGroup
		wg.Add(2)
		go func() {
			defer wg.Done()
			if err := server.Shutdown(shutdownCtx); err != nil {
				slog.Warn("http shutdown timed out", "error", err)
			}
		}()
		go func() {
			defer wg.Done()
			srv.Close()
		}()
		wg.Wait()
		close(done)
	}()
	select {
	case <-done:
	case <-shutdownCtx.Done():
		slog.Warn("shutdown budget exhausted, closing remaining connections")
		_ = server.Close()
	}
	slog.Info("tinymr stopped")
	return nil
}

func readPrompt(reader *bufio.Reader, prompt string) (string, error) {
	fmt.Print(prompt)
	line, err := reader.ReadString('\n')
	if err != nil && strings.TrimSpace(line) == "" {
		return "", err
	}
	return strings.TrimSpace(line), nil
}

func runReset(ctx context.Context, cfg config.Config, st *store.Store) error {
	reader := bufio.NewReader(os.Stdin)
	fmt.Println("警告：恢复出厂会删除管理员、会话、设置、存储配置、播放列表、队列与全部音频。")
	confirm, err := readPrompt(reader, "请输入 RESET 确认：")
	if err != nil {
		return err
	}
	if confirm != "RESET" {
		return errors.New("reset cancelled")
	}
	remote, err := readPrompt(reader, "是否同时清理远端源文件？[y/N]：")
	if err != nil {
		return err
	}
	purgeRemote := strings.EqualFold(remote, "y") || strings.EqualFold(remote, "yes")
	report, err := maintenance.Reset(ctx, cfg, st, maintenance.ResetOptions{
		PurgeLocalOriginals:  true,
		PurgeRemoteOriginals: purgeRemote,
	})
	if err != nil {
		return err
	}
	for _, warning := range report.Warnings {
		fmt.Println("警告：" + warning)
	}
	if report.RemoteFailed > 0 {
		fmt.Printf("远端源文件删除失败 %d 个，本地数据已清空。\n", report.RemoteFailed)
	}
	fmt.Println("已恢复初始状态，请重新启动服务完成初始化。")
	return nil
}

func runHealthcheck(cfg config.Config) error {
	host, port, err := net.SplitHostPort(cfg.Listen)
	if err != nil {
		return fmt.Errorf("parse listen address: %w", err)
	}
	switch host {
	case "", "0.0.0.0":
		host = "127.0.0.1"
	case "::":
		host = "::1"
	}
	url := "http://" + net.JoinHostPort(host, port) + "/api/health"
	client := &http.Client{Timeout: 3 * time.Second}
	resp, err := client.Get(url)
	if err != nil {
		return fmt.Errorf("healthcheck %s: %w", url, err)
	}
	defer resp.Body.Close()
	var body struct {
		OK  bool   `json:"ok"`
		App string `json:"app"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&body); err != nil {
		return fmt.Errorf("healthcheck %s: invalid response: %w", url, err)
	}
	if resp.StatusCode != http.StatusOK || !body.OK || body.App != "tinymr" {
		return fmt.Errorf("healthcheck %s: status %d, app %q", url, resp.StatusCode, body.App)
	}
	return nil
}

func runResetAccess(ctx context.Context, st *store.Store, params auth.Params) error {
	reader := bufio.NewReader(os.Stdin)
	fmt.Println("该操作会把管理员重置为 admin/admin123，清除收听密码并注销所有管理会话，其他数据保留。")
	confirm, err := readPrompt(reader, "继续？[y/N]：")
	if err != nil {
		return err
	}
	if !strings.EqualFold(confirm, "y") && !strings.EqualFold(confirm, "yes") {
		return errors.New("reset access cancelled")
	}
	if err := maintenance.ResetAccessWithOptions(ctx, st, maintenance.ResetAccessOptions{
		Username: "admin",
		Password: "admin123",
		Params:   params,
	}); err != nil {
		return err
	}
	fmt.Println("管理员已重置为 admin/admin123，收听密码已清除，请登录后立即修改密码。")
	return nil
}

func printUsage(w io.Writer) {
	fmt.Fprintln(w, "Usage: tinymr [options]")
	fmt.Fprintln(w, "  -config string")
	fmt.Fprintln(w, "\tpath to config.json (default <binary dir>/data/config.json)")
	fmt.Fprintln(w, "  -reset")
	fmt.Fprintln(w, "\treset all data and return to initial setup")
	fmt.Fprintln(w, "  -reset-access")
	fmt.Fprintln(w, "\treset admin credentials to admin/admin123")
	fmt.Fprintln(w, "  -low-memory")
	fmt.Fprintln(w, "\tforce low-memory mode")
	fmt.Fprintln(w, "  -no-low-memory")
	fmt.Fprintln(w, "\tforce standard mode")
	fmt.Fprintln(w, "  -healthcheck")
	fmt.Fprintln(w, "\tcheck the configured listen address and exit")
	fmt.Fprintln(w, "  -h, --help, help")
	fmt.Fprintln(w, "\tshow this help")
}

func executableDir() string {
	exe, err := os.Executable()
	if err != nil || strings.TrimSpace(exe) == "" {
		return "."
	}
	if resolved, err := filepath.EvalSymlinks(exe); err == nil {
		exe = resolved
	} else if abs, err := filepath.Abs(exe); err == nil {
		exe = abs
	}
	return filepath.Dir(exe)
}

func defaultConfigPath(baseDir string) string {
	if v := strings.TrimSpace(os.Getenv("TINYMR_CONFIG")); v != "" {
		if filepath.IsAbs(v) {
			return v
		}
		return filepath.Join(baseDir, v)
	}
	return filepath.Join(baseDir, "data", "config.json")
}

func parseLevel(value string) slog.Level {
	switch value {
	case "debug":
		return slog.LevelDebug
	case "warn":
		return slog.LevelWarn
	case "error":
		return slog.LevelError
	default:
		return slog.LevelInfo
	}
}

func newLogHandler(level slog.Level) slog.Handler {
	return slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{
		Level: level,
		ReplaceAttr: func(_ []string, a slog.Attr) slog.Attr {
			if a.Key == slog.TimeKey && a.Value.Kind() == slog.KindTime {
				a.Value = slog.TimeValue(a.Value.Time().In(apptime.Location()))
			}
			return a
		},
	})
}
