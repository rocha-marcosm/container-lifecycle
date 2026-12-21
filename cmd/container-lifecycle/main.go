package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/rocha-marcosm/container-lifecycle/internal/lifecycle"
	"github.com/rocha-marcosm/container-lifecycle/internal/server"
)

func main() { os.Exit(run()) }

func run() int {
	healthcheck := flag.Bool("healthcheck", false, "probe GET /healthz on LISTEN_ADDR (normalized to loopback) and exit 0/1")
	flag.Parse()

	cfg, err := loadConfig()
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	if *healthcheck {
		return runHealthcheck(cfg.ListenAddr)
	}

	logger := slog.New(slog.NewJSONHandler(os.Stdout, nil))
	logger.Info("starting", slog.Any("config", cfg))
	if cfg.AuthToken == "" && !isLoopbackAddr(cfg.ListenAddr) {
		logger.Warn("AUTH_TOKEN unset on non-loopback bind; /mcp is unauthenticated", "listen_addr", cfg.ListenAddr)
	}

	docker, closeDocker, err := lifecycle.NewDockerClient()
	if err != nil {
		logger.Error("init docker client", "error", err)
		return 1
	}
	defer closeDocker()

	// Self-detection: an explicit SELF_CONTAINER_ID that cannot be
	// inspected fails startup; otherwise fall back to the hostname.
	selfID, err := lifecycle.DetectSelfID(context.Background(), docker, cfg.SelfContainerID)
	if err != nil {
		logger.Error("self-detection failed", "error", err)
		return 1
	}
	if selfID == "" {
		logger.Warn("automatic self-protection inactive: could not detect own container ID; set SELF_CONTAINER_ID to enable self-protection")
	} else {
		logger.Info("self container detected", "self_id", selfID)
	}
	svc := lifecycle.NewService(docker, cfg.DenyList, selfID, lifecycle.WithLogger(logger))
	handler, err := server.NewHandler(svc, server.Config{
		AuthToken: cfg.AuthToken, AllowedOrigins: cfg.AllowedOrigins, Logger: logger,
	})
	if err != nil {
		logger.Error("init http handler", "error", err)
		return 1
	}

	httpServer := &http.Server{Addr: cfg.ListenAddr, Handler: handler, WriteTimeout: 0}

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	errCh := make(chan error, 1)
	go func() { errCh <- httpServer.ListenAndServe() }()

	select {
	case err := <-errCh:
		if err != nil && !errors.Is(err, http.ErrServerClosed) {
			logger.Error("http server", "error", err)
			return 1
		}
		return 0
	case <-ctx.Done():
		// Basic graceful shutdown for now; ticket #4 adds draining the
		// lifecycle WaitGroup for detached updates alongside this.
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		logger.Info("shutting down")
		if err := httpServer.Shutdown(shutdownCtx); err != nil {
			logger.Error("http shutdown", "error", err)
			return 1
		}
		return 0
	}
}

// runHealthcheck GETs the normalized /healthz URL with a 2s timeout and
// returns 0 only on HTTP 200.
func runHealthcheck(listenAddr string) int {
	url, err := healthcheckURL(listenAddr)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	client := &http.Client{Timeout: 2 * time.Second}
	resp, err := client.Get(url)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		fmt.Fprintf(os.Stderr, "healthcheck: %s: status %d\n", url, resp.StatusCode)
		return 1
	}
	return 0
}
