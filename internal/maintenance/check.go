package maintenance

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"time"

	"github.com/csdeTR/tinymr/internal/config"
)

func CheckStopped(ctx context.Context, cfg config.Config) error {
	ln, err := net.Listen("tcp", cfg.Listen)
	if err == nil {
		_ = ln.Close()
		return nil
	}

	host, port, splitErr := net.SplitHostPort(cfg.Listen)
	if splitErr != nil {
		return fmt.Errorf("listen address %s is in use", cfg.Listen)
	}
	probeHost := host
	switch host {
	case "", "0.0.0.0":
		probeHost = "127.0.0.1"
	case "::":
		probeHost = "::1"
	}
	probeCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(probeCtx, http.MethodGet, "http://"+net.JoinHostPort(probeHost, port)+"/api/health", nil)
	if err != nil {
		return fmt.Errorf("listen address %s is in use", cfg.Listen)
	}
	client := &http.Client{Timeout: 1500 * time.Millisecond}
	resp, err := client.Do(req)
	if err != nil {
		return fmt.Errorf("listen address %s is in use", cfg.Listen)
	}
	defer resp.Body.Close()
	var body struct {
		OK  bool   `json:"ok"`
		App string `json:"app"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&body); err != nil {
		return fmt.Errorf("port %s is in use by another service", port)
	}
	if body.OK && body.App == "tinymr" {
		return fmt.Errorf("tinymr is already running at %s", cfg.Listen)
	}
	return fmt.Errorf("port %s is in use by another service", port)
}
