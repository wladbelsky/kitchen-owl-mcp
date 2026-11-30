// Command kitchenowl-mcp is an MCP server for self-hosted KitchenOwl.
//
// Usage:
//
//	kitchenowl-mcp [serve]     run the Streamable HTTP server (default)
//	kitchenowl-mcp stdio       run over stdin/stdout (local clients)
//	kitchenowl-mcp healthcheck probe the local HTTP server (for Docker HEALTHCHECK)
//	kitchenowl-mcp version     print the version
//
// Configuration is read from environment variables, see README.md.
package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	_ "time/tzdata" // the distroless image has no zoneinfo; honour TZ anyway

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/wladbelsky/kitchen-owl-mcp/internal/config"
	"github.com/wladbelsky/kitchen-owl-mcp/internal/kitchenowl"
	"github.com/wladbelsky/kitchen-owl-mcp/internal/server"
)

// version is set at build time via -ldflags "-X main.version=...".
var version = "dev"

func main() {
	cmd := "serve"
	if len(os.Args) > 1 {
		cmd = os.Args[1]
	}
	var err error
	switch cmd {
	case "serve", "http":
		err = serve()
	case "stdio":
		err = stdio()
	case "healthcheck":
		err = healthcheck()
	case "version", "--version", "-v":
		fmt.Println(version)
	case "help", "--help", "-h":
		fmt.Println("usage: kitchenowl-mcp [serve|stdio|healthcheck|version]\nConfiguration via environment variables, see https://github.com/wladbelsky/kitchen-owl-mcp")
	default:
		err = fmt.Errorf("unknown command %q (use serve, stdio, healthcheck or version)", cmd)
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "kitchenowl-mcp:", err)
		os.Exit(1)
	}
}

func newLogger(cfg *config.Config) *slog.Logger {
	opts := &slog.HandlerOptions{Level: cfg.LogLevel}
	// always log to stderr: stdout is the protocol channel in stdio mode
	if cfg.LogFormat == "json" {
		return slog.New(slog.NewJSONHandler(os.Stderr, opts))
	}
	return slog.New(slog.NewTextHandler(os.Stderr, opts))
}

func serve() error {
	cfg, err := config.Load(config.ModeHTTP)
	if err != nil {
		return fmt.Errorf("invalid configuration:\n%w", err)
	}
	log := newLogger(cfg)
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	app, err := server.New(ctx, cfg, log, version)
	if err != nil {
		return err
	}
	defer func() { _ = app.Close() }()
	if app.OAuth() != nil {
		go app.OAuth().RunJanitor(ctx, time.Hour)
	}

	// warn early (but do not fail) if KitchenOwl is unreachable
	go func() {
		hctx, cancel := context.WithTimeout(ctx, 10*time.Second)
		defer cancel()
		if h, err := server.KitchenOwlClient(cfg, version).Health(hctx); err != nil {
			log.Warn("KitchenOwl is not reachable yet; check KITCHENOWL_URL (use the web/front container, port 8080)", "url", cfg.KitchenOwlURL, "err", err)
		} else {
			log.Info("connected to KitchenOwl", "url", cfg.KitchenOwlURL, "backend_version", h.Version)
		}
	}()

	srv := &http.Server{
		Addr:              cfg.ListenAddr,
		Handler:           app.Handler(),
		ReadHeaderTimeout: 10 * time.Second,
		ReadTimeout:       60 * time.Second,
		IdleTimeout:       120 * time.Second,
		MaxHeaderBytes:    64 << 10,
	}
	errCh := make(chan error, 1)
	go func() { errCh <- srv.ListenAndServe() }()
	log.Info("kitchenowl-mcp listening", "version", version, "addr", cfg.ListenAddr,
		"oauth", cfg.OAuthEnabled, "static_token", cfg.APIToken != "", "public_url", cfg.PublicURL)

	select {
	case err := <-errCh:
		if !errors.Is(err, http.ErrServerClosed) {
			return err
		}
	case <-ctx.Done():
		log.Info("shutting down")
		sctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		return srv.Shutdown(sctx)
	}
	return nil
}

func stdio() error {
	cfg, err := config.Load(config.ModeStdio)
	if err != nil {
		return fmt.Errorf("invalid configuration:\n%w", err)
	}
	log := newLogger(cfg)
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	client := server.KitchenOwlClient(cfg, version).WithToken(cfg.KitchenOwlToken)
	s := server.NewMCPServer(cfg, version, func(context.Context, *mcp.CallToolRequest) (*kitchenowl.Client, error) {
		return client, nil
	})
	log.Debug("serving MCP over stdio", "kitchenowl", cfg.KitchenOwlURL)
	return s.Run(ctx, &mcp.StdioTransport{})
}

func healthcheck() error {
	addr := os.Getenv("MCP_LISTEN_ADDR")
	if addr == "" {
		addr = config.DefaultListenAddr
	}
	c := &http.Client{Timeout: 3 * time.Second}
	resp, err := c.Get(server.HealthURL(addr)) //nolint:gosec,noctx // probes our own local listen address
	if err != nil {
		return err
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("unhealthy: HTTP %d", resp.StatusCode)
	}
	return nil
}
