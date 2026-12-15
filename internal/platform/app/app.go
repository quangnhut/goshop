// Package app is the lifecycle shared by every GoShop binary: subcommands,
// signals, logging, tracing, health checks, metrics and graceful shutdown.
package app

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/prometheus/client_golang/prometheus/promhttp"

	"github.com/quangnhut/goshop/internal/platform/config"
	"github.com/quangnhut/goshop/internal/platform/telemetry"
)

const (
	// ShutdownTimeout bounds how long in-flight work may take to finish. It has to stay
	// below the Kubernetes terminationGracePeriodSeconds.
	ShutdownTimeout = 20 * time.Second
	defaultOpsAddr  = ":9090"
	probeTimeout    = 2 * time.Second
)

// Check reports whether a dependency is usable.
type Check func(context.Context) error

// Health answers the readiness probe.
type Health struct {
	checks atomic.Pointer[map[string]Check]
}

// Ready marks the process ready, provided that checks keep passing.
func (h *Health) Ready(checks map[string]Check) { h.checks.Store(&checks) }

func (h *Health) readyz(w http.ResponseWriter, r *http.Request) {
	checks := h.checks.Load()
	if checks == nil {
		http.Error(w, "starting", http.StatusServiceUnavailable)
		return
	}
	ctx, cancel := context.WithTimeout(telemetry.Untraced(r.Context()), probeTimeout)
	defer cancel()
	for name, check := range *checks {
		if err := check(ctx); err != nil {
			slog.WarnContext(ctx, "readiness check failed", "check", name, "error", err)
			http.Error(w, name+" unavailable", http.StatusServiceUnavailable)
			return
		}
	}
	_, _ = fmt.Fprintln(w, "ok")
}

// Command is a one-off task such as "migrate".
type Command func(ctx context.Context, args []string) error

// Main runs a binary. Without arguments it calls serve, which has to return once ctx
// is cancelled. Otherwise it runs the command named by the first argument.
func Main(name string, serve func(context.Context, *Health) error, commands map[string]Command) {
	var level slog.Level
	_ = level.UnmarshalText([]byte(os.Getenv("LOG_LEVEL"))) // unset or invalid means info
	slog.SetDefault(telemetry.NewLogger(os.Stdout, name, level))

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	err := run(ctx, name, serve, commands)
	stop()
	if err != nil {
		slog.Error("exiting", "error", err)
		os.Exit(1)
	}
}

func run(ctx context.Context, name string, serve func(context.Context, *Health) error, commands map[string]Command) error {
	var env config.Env
	opsAddr := env.String("OPS_ADDR", defaultOpsAddr)
	if len(os.Args) > 1 {
		if os.Args[1] == "healthcheck" {
			return healthcheck(ctx, opsAddr)
		}
		cmd, ok := commands[os.Args[1]]
		if !ok {
			return fmt.Errorf("unknown command %q", os.Args[1])
		}
		return cmd(ctx, os.Args[2:])
	}

	flush, err := telemetry.SetupTracing(ctx, name)
	if err != nil {
		return err
	}
	health := &Health{}
	ops := &http.Server{Addr: opsAddr, Handler: opsHandler(health), ReadHeaderTimeout: 5 * time.Second}
	ln, err := (&net.ListenConfig{}).Listen(ctx, "tcp", opsAddr)
	if err != nil {
		return fmt.Errorf("listen on ops address: %w", err)
	}
	go func() {
		if err := ops.Serve(ln); !errors.Is(err, http.ErrServerClosed) {
			slog.Error("ops server stopped", "error", err)
		}
	}()
	slog.Info("starting", "ops_addr", opsAddr)
	err = serve(ctx, health)

	// The ops server stops last, so probes and metrics work during the drain.
	stopCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	if flushErr := flush(stopCtx); flushErr != nil {
		slog.Warn("could not flush traces", "error", flushErr)
	}
	_ = ops.Shutdown(stopCtx)
	slog.Info("stopped")
	return err
}

func opsHandler(h *Health) http.Handler {
	mux := http.NewServeMux()
	// Liveness has no dependency checks: restarting cannot fix a database outage.
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) { _, _ = fmt.Fprintln(w, "ok") })
	mux.HandleFunc("GET /readyz", h.readyz)
	mux.Handle("GET /metrics", promhttp.Handler())
	return mux
}

// healthcheck lets Docker probe images that contain no shell or curl.
func healthcheck(ctx context.Context, opsAddr string) error {
	_, port, err := net.SplitHostPort(opsAddr)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(ctx, probeTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://127.0.0.1:"+port+"/readyz", nil)
	if err != nil {
		return err
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("not ready: %s", resp.Status)
	}
	return nil
}
