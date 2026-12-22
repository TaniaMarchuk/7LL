package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/example/camunda-order-automation/internal/config"
	"github.com/example/camunda-order-automation/internal/httpapi"
	"github.com/example/camunda-order-automation/internal/workflow"
)

func main() {
	os.Exit(cliMain(os.Args[1:], os.Stderr))
}

func cliMain(args []string, stderr io.Writer) int {
	if len(args) > 0 && args[0] == "-healthcheck" {
		if err := runHealthcheck(); err != nil {
			fmt.Fprintln(stderr, err)
			return 1
		}
		return 0
	}

	bootLogger := slog.New(slog.NewJSONHandler(os.Stdout, &slog.HandlerOptions{Level: slog.LevelInfo}))
	cfg, err := config.Load()
	if err != nil {
		bootLogger.Error("invalid configuration", "err", err)
		return 1
	}

	logger, err := newLogger(cfg.LogLevel)
	if err != nil {
		bootLogger.Error("invalid log level", "err", err)
		return 1
	}

	if err := run(cfg, logger); err != nil {
		logger.Error("service exited with error", "err", err)
		return 1
	}
	return 0
}

type serviceEngine interface {
	workflow.ProcessEngine
	DeployResources(context.Context, ...string) error
	StartWorkers(*workflow.Handlers, int) error
	Close() error
}

type serviceDependencies struct {
	newEngine func(config.Config, *slog.Logger) (serviceEngine, error)
	newServer func(workflow.ProcessEngine, *slog.Logger, httpapi.Options) (http.Handler, error)
	serve     func(context.Context, *http.Server, *slog.Logger, time.Duration) error
}

func defaultServiceDependencies() serviceDependencies {
	return serviceDependencies{
		newEngine: func(cfg config.Config, logger *slog.Logger) (serviceEngine, error) {
			return workflow.NewZeebeAdapter(cfg, logger)
		},
		newServer: httpapi.NewServer,
		serve:     serveUntilSignal,
	}
}

func run(cfg config.Config, logger *slog.Logger) error {
	sigCtx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	return runWithDependencies(sigCtx, cfg, logger, defaultServiceDependencies())
}

func runWithDependencies(sigCtx context.Context, cfg config.Config, logger *slog.Logger, deps serviceDependencies) error {
	engine, err := deps.newEngine(cfg, logger)
	if err != nil {
		return err
	}
	defer closeEngine(engine, logger)

	if cfg.DeployOnStart {
		if err := deployStartupModels(sigCtx, engine, cfg); err != nil {
			return err
		}
	}

	if err := engine.StartWorkers(workflow.NewHandlers(logger), cfg.WorkerMaxJobsActive); err != nil {
		return err
	}

	handler, err := deps.newServer(engine, logger, httpapi.Options{
		Timeout:                cfg.RequestTimeout,
		APIKey:                 cfg.APIKey,
		AllowPaymentSimulation: cfg.AllowPaymentSimulation,
		RateLimitPerMinute:     cfg.RateLimitPerMinute,
	})
	if err != nil {
		return err
	}

	return deps.serve(sigCtx, newHTTPServer(cfg, handler, logger), logger, cfg.ShutdownTimeout)
}

func runHealthcheck() error {
	addr := strings.TrimSpace(os.Getenv("HTTP_ADDR"))
	if addr == "" {
		addr = ":8080"
	}
	host, port, err := net.SplitHostPort(addr)
	if err != nil {
		return fmt.Errorf("invalid HTTP_ADDR: %w", err)
	}
	if host == "" || host == "0.0.0.0" || host == "::" {
		host = "127.0.0.1"
	}
	client := &http.Client{Timeout: 3 * time.Second}
	resp, err := client.Get("http://" + net.JoinHostPort(host, port) + "/healthz")
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("healthcheck returned status %d", resp.StatusCode)
	}
	return nil
}

type resourceDeployer interface {
	DeployResources(context.Context, ...string) error
}

func deployStartupModels(parent context.Context, engine resourceDeployer, cfg config.Config) error {
	ctx, cancel := context.WithTimeout(parent, cfg.RequestTimeout)
	defer cancel()
	return engine.DeployResources(ctx, cfg.BPMNPath, cfg.DMNPath)
}

func newHTTPServer(cfg config.Config, handler http.Handler, logger *slog.Logger) *http.Server {
	timeout := cfg.RequestTimeout
	if timeout <= 0 {
		timeout = 10 * time.Second
	}
	return &http.Server{
		Addr:              cfg.HTTPAddr,
		Handler:           handler,
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       timeout + 5*time.Second,
		WriteTimeout:      timeout + 5*time.Second,
		IdleTimeout:       60 * time.Second,
		MaxHeaderBytes:    1 << 16,
		ErrorLog:          slog.NewLogLogger(logger.Handler(), slog.LevelError),
	}
}

func serveUntilSignal(sigCtx context.Context, srv *http.Server, logger *slog.Logger, shutdownTimeout time.Duration) error {
	errCh := make(chan error, 1)
	go func() {
		logger.Info("http server listening", "addr", srv.Addr)
		if err := srv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			errCh <- err
		}
	}()

	select {
	case err := <-errCh:
		return err
	case <-sigCtx.Done():
		logger.Info("shutdown signal received")
	}

	if shutdownTimeout <= 0 {
		shutdownTimeout = 20 * time.Second
	}
	shutdownCtx, cancel := context.WithTimeout(context.Background(), shutdownTimeout)
	defer cancel()
	return srv.Shutdown(shutdownCtx)
}

type engineCloser interface {
	Close() error
}

func closeEngine(engine engineCloser, logger *slog.Logger) {
	if err := engine.Close(); err != nil {
		logger.Error("error closing zeebe adapter", "err", err)
	}
}

func newLogger(level string) (*slog.Logger, error) {
	slogLevel, err := config.ParseLogLevel(level)
	if err != nil {
		return nil, err
	}
	return slog.New(slog.NewJSONHandler(os.Stdout, &slog.HandlerOptions{Level: slogLevel})), nil
}
