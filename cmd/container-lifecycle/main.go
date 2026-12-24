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

	if err := cfg.validateBind(); err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}

	logger := slog.New(slog.NewJSONHandler(os.Stdout, nil))
	logger.Info("starting", slog.Any("config", cfg))

	docker, closeDocker, err := lifecycle.NewDockerClient()
	if err != nil {
		logger.Error("init docker client", "error", err)
		return 1
	}
	defer func() { _ = closeDocker() }()

	// Self-detection: an explicit SELF_CONTAINER_ID that cannot be
	// inspected fails startup; otherwise fall back to the hostname.
	detectCtx, detectCancel := context.WithTimeout(context.Background(), 5*time.Second)
	selfID, err := lifecycle.DetectSelfID(detectCtx, docker, cfg.SelfContainerID)
	detectCancel()
	if err != nil {
		logger.Error("self-detection failed", "error", err)
		return 1
	}
	if selfID == "" {
		logger.Warn("automatic self-protection inactive: could not detect own container ID; set SELF_CONTAINER_ID to enable self-protection")
	} else {
		logger.Info("self container detected", "self_id", selfID)
	}
	if len(cfg.DenyList) == 0 {
		logger.Warn("DENY_LIST is empty: only self-protection is active; consider listing critical infrastructure containers (reverse proxies, databases, VPNs, etc.)")
	}
	svc := lifecycle.NewService(docker, cfg.DenyList, selfID, lifecycle.WithLogger(logger))
	handler, err := server.NewHandler(svc, server.Config{
		AuthToken: cfg.AuthToken, AllowedOrigins: cfg.AllowedOrigins, Logger: logger, EnableExec: cfg.EnableExec,
	})
	if err != nil {
		logger.Error("init http handler", "error", err)
		return 1
	}

	httpServer := &http.Server{
		Addr: cfg.ListenAddr, Handler: handler,
		ReadHeaderTimeout: 5 * time.Second, IdleTimeout: 60 * time.Second,
		WriteTimeout: 0, // MCP streams / long updates must not be cut by WriteTimeout
	}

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
		// (a) Short-grace Shutdown only closes the listener / finishes idle
		// connections; it must not consume the drain budget waiting on an
		// in-flight update handler.
		// (b) Drain detached updates with a FRESH context, then exit 0 in all
		// non-fatal paths — never return while a detached update is still
		// within its drain budget merely because Shutdown timed out.
		logger.Info("shutting down")
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		if err := httpServer.Shutdown(shutdownCtx); err != nil {
			logger.Warn("http shutdown grace timed out; closing server", "error", err)
			_ = httpServer.Close()
		}
		cancel()
		drainCtx, drainCancel := context.WithTimeout(context.Background(), 10*time.Second)
		drained := svc.DrainDetached(drainCtx)
		drainCancel()
		if !drained {
			// A swap may be abandoned mid-flight (backup-renamed state
			// left for manual recovery); signal failure to supervisors
			// instead of exiting 0.
			logger.Error("detached update still running after shutdown timeout; exiting non-zero")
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
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		fmt.Fprintf(os.Stderr, "healthcheck: %s: status %d\n", url, resp.StatusCode)
		return 1
	}
	return 0
}
