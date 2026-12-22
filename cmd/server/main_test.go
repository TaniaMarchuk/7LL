package main

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"sync/atomic"
	"testing"
	"time"

	"github.com/example/camunda-order-automation/internal/config"
	"github.com/example/camunda-order-automation/internal/domain"
	"github.com/example/camunda-order-automation/internal/httpapi"
	"github.com/example/camunda-order-automation/internal/workflow"
)

type fakeLifecycleEngine struct {
	deployErr   error
	workerErr   error
	closeErr    error
	deployCalls int
	workerCalls int
	closeCalls  int
	workerLimit int
	paths       []string
	ctxDeadline time.Time
}

func (e *fakeLifecycleEngine) CheckReady(context.Context) error { return nil }

func (e *fakeLifecycleEngine) StartProcess(context.Context, string, map[string]any) (domain.StartProcessResult, error) {
	return domain.StartProcessResult{}, nil
}

func (e *fakeLifecycleEngine) PublishMessage(context.Context, string, string, string, map[string]any) error {
	return nil
}

func (e *fakeLifecycleEngine) DeployResources(ctx context.Context, paths ...string) error {
	e.deployCalls++
	e.paths = append([]string(nil), paths...)
	e.ctxDeadline, _ = ctx.Deadline()
	return e.deployErr
}

func (e *fakeLifecycleEngine) StartWorkers(_ *workflow.Handlers, maxJobsActive int) error {
	e.workerCalls++
	e.workerLimit = maxJobsActive
	return e.workerErr
}

func (e *fakeLifecycleEngine) Close() error {
	e.closeCalls++
	return e.closeErr
}

func discardLogger() *slog.Logger {
	return slog.New(slog.NewTextHandler(io.Discard, nil))
}

func TestNewLoggerAndHTTPServer(t *testing.T) {
	t.Parallel()

	if _, err := newLogger("invalid"); err == nil {
		t.Fatal("expected error for invalid log level")
	}
	logger, err := newLogger("debug")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if logger == nil {
		t.Fatal("expected non-nil logger")
	}

	cfg := config.Config{HTTPAddr: "127.0.0.1:0", RequestTimeout: 7 * time.Second}
	srv := newHTTPServer(cfg, http.NewServeMux(), discardLogger())
	if srv.WriteTimeout != 12*time.Second || srv.ReadTimeout != 12*time.Second {
		t.Errorf("expected 12s read/write timeouts, got read=%s write=%s", srv.ReadTimeout, srv.WriteTimeout)
	}
	if srv.MaxHeaderBytes != 1<<16 {
		t.Errorf("expected MaxHeaderBytes 64KiB, got %d", srv.MaxHeaderBytes)
	}

	zeroTimeout := newHTTPServer(config.Config{HTTPAddr: "127.0.0.1:0"}, http.NewServeMux(), discardLogger())
	if zeroTimeout.WriteTimeout != 15*time.Second {
		t.Errorf("expected default write timeout 15s, got %s", zeroTimeout.WriteTimeout)
	}

	// Verify serveUntilSignal shuts down cleanly on context cancel.
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := serveUntilSignal(ctx, srv, discardLogger(), 2*time.Second); err != nil {
		t.Fatalf("expected clean shutdown, got %v", err)
	}
}

func TestServeUntilSignalListenError(t *testing.T) {
	t.Parallel()
	srv := &http.Server{Addr: "invalid-address"}
	if err := serveUntilSignal(context.Background(), srv, discardLogger(), time.Second); err == nil {
		t.Fatal("expected listen error")
	}
}

func TestRunHealthcheck(t *testing.T) {
	var status atomic.Int32
	status.Store(http.StatusOK)
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/healthz" {
			http.NotFound(w, r)
			return
		}
		w.WriteHeader(int(status.Load()))
	}))
	u, err := url.Parse(ts.URL)
	if err != nil {
		t.Fatal(err)
	}

	// 0.0.0.0 must be rewritten to loopback for the health probe.
	t.Setenv("HTTP_ADDR", "0.0.0.0:"+u.Port())
	if err := runHealthcheck(); err != nil {
		t.Fatalf("expected healthy response, got %v", err)
	}
	status.Store(http.StatusServiceUnavailable)
	if err := runHealthcheck(); err == nil {
		t.Fatal("expected non-200 healthcheck failure")
	}

	t.Setenv("HTTP_ADDR", "not-a-host-port")
	if err := runHealthcheck(); err == nil {
		t.Fatal("expected invalid HTTP_ADDR error")
	}

	ts.Close()
	t.Setenv("HTTP_ADDR", u.Host)
	if err := runHealthcheck(); err == nil {
		t.Fatal("expected connection error after server close")
	}
}

func TestDeployStartupModelsAndCloseEngine(t *testing.T) {
	t.Parallel()
	engine := &fakeLifecycleEngine{}
	cfg := config.Config{
		RequestTimeout: 2 * time.Second,
		BPMNPath:       "/app/order.bpmn",
		DMNPath:        "/app/rules.dmn",
	}
	if err := deployStartupModels(context.Background(), engine, cfg); err != nil {
		t.Fatalf("deployStartupModels: %v", err)
	}
	if engine.deployCalls != 1 || len(engine.paths) != 2 || engine.paths[0] != cfg.BPMNPath || engine.paths[1] != cfg.DMNPath {
		t.Fatalf("unexpected deploy calls=%d paths=%v", engine.deployCalls, engine.paths)
	}
	if engine.ctxDeadline.IsZero() {
		t.Error("expected deployment context deadline")
	}

	failing := &fakeLifecycleEngine{deployErr: errors.New("deploy failed")}
	if err := deployStartupModels(context.Background(), failing, cfg); err == nil {
		t.Fatal("expected deploy error")
	}
	closeEngine(&fakeLifecycleEngine{closeErr: errors.New("close failed")}, discardLogger())
	closeEngine(&fakeLifecycleEngine{}, discardLogger())
}

func TestRunWithDependencies(t *testing.T) {
	t.Parallel()
	cfg := config.Config{
		DeployOnStart:          true,
		BPMNPath:               "bpmn/order-processing.bpmn",
		DMNPath:                "bpmn/discount-rules.dmn",
		RequestTimeout:         4 * time.Second,
		ShutdownTimeout:        12 * time.Second,
		WorkerMaxJobsActive:    16,
		RateLimitPerMinute:     90,
		APIKey:                 "test-api-key-1234567890",
		AllowPaymentSimulation: true,
		LogLevel:               "info",
		HTTPAddr:               "127.0.0.1:0",
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	t.Run("engine creation failure", func(t *testing.T) {
		engineErr := errors.New("connect failed")
		err := runWithDependencies(ctx, cfg, discardLogger(), serviceDependencies{
			newEngine: func(config.Config, *slog.Logger) (serviceEngine, error) { return nil, engineErr },
		})
		if !errors.Is(err, engineErr) {
			t.Fatalf("expected engine error, got %v", err)
		}
	})

	t.Run("deploy failure closes engine", func(t *testing.T) {
		engine := &fakeLifecycleEngine{deployErr: errors.New("deploy failed")}
		err := runWithDependencies(ctx, cfg, discardLogger(), serviceDependencies{
			newEngine: func(config.Config, *slog.Logger) (serviceEngine, error) { return engine, nil },
		})
		if err == nil || engine.closeCalls != 1 || engine.deployCalls != 1 {
			t.Fatalf("err=%v deployCalls=%d closeCalls=%d", err, engine.deployCalls, engine.closeCalls)
		}
	})

	t.Run("workers failure closes engine", func(t *testing.T) {
		engine := &fakeLifecycleEngine{workerErr: errors.New("workers failed")}
		err := runWithDependencies(ctx, cfg, discardLogger(), serviceDependencies{
			newEngine: func(config.Config, *slog.Logger) (serviceEngine, error) { return engine, nil },
		})
		if err == nil || engine.closeCalls != 1 || engine.workerCalls != 1 {
			t.Fatalf("err=%v workerCalls=%d closeCalls=%d", err, engine.workerCalls, engine.closeCalls)
		}
	})

	t.Run("http server construction failure closes engine", func(t *testing.T) {
		engine := &fakeLifecycleEngine{}
		serverErr := errors.New("bad server options")
		err := runWithDependencies(ctx, cfg, discardLogger(), serviceDependencies{
			newEngine: func(config.Config, *slog.Logger) (serviceEngine, error) { return engine, nil },
			newServer: func(workflow.ProcessEngine, *slog.Logger, httpapi.Options) (http.Handler, error) {
				return nil, serverErr
			},
		})
		if !errors.Is(err, serverErr) || engine.closeCalls != 1 {
			t.Fatalf("err=%v closeCalls=%d", err, engine.closeCalls)
		}
	})

	t.Run("success wires options and closes engine", func(t *testing.T) {
		engine := &fakeLifecycleEngine{closeErr: errors.New("close log only")}
		var gotEngine workflow.ProcessEngine
		var gotOpts httpapi.Options
		var gotServer *http.Server
		var gotShutdown time.Duration
		serveErr := errors.New("serve returned")
		err := runWithDependencies(ctx, cfg, discardLogger(), serviceDependencies{
			newEngine: func(config.Config, *slog.Logger) (serviceEngine, error) { return engine, nil },
			newServer: func(e workflow.ProcessEngine, _ *slog.Logger, opts httpapi.Options) (http.Handler, error) {
				gotEngine, gotOpts = e, opts
				return http.NewServeMux(), nil
			},
			serve: func(_ context.Context, srv *http.Server, _ *slog.Logger, shutdown time.Duration) error {
				gotServer, gotShutdown = srv, shutdown
				return serveErr
			},
		})
		if !errors.Is(err, serveErr) {
			t.Fatalf("expected serve error, got %v", err)
		}
		if engine.closeCalls != 1 || engine.deployCalls != 1 || engine.workerCalls != 1 {
			t.Fatalf("calls deploy=%d worker=%d close=%d", engine.deployCalls, engine.workerCalls, engine.closeCalls)
		}
		if engine.workerLimit != cfg.WorkerMaxJobsActive {
			t.Errorf("worker limit=%d want %d", engine.workerLimit, cfg.WorkerMaxJobsActive)
		}
		if gotEngine != engine {
			t.Error("expected engine to be passed to server")
		}
		if gotOpts.Timeout != cfg.RequestTimeout || gotOpts.APIKey != cfg.APIKey || gotOpts.RateLimitPerMinute != cfg.RateLimitPerMinute || gotOpts.AllowPaymentSimulation != cfg.AllowPaymentSimulation {
			t.Fatalf("unexpected server options: %+v", gotOpts)
		}
		if gotServer == nil || gotShutdown != cfg.ShutdownTimeout || gotServer.WriteTimeout != cfg.RequestTimeout+5*time.Second {
			t.Fatalf("unexpected server=%+v shutdown=%s", gotServer, gotShutdown)
		}
	})

	t.Run("deploy disabled still starts workers", func(t *testing.T) {
		engine := &fakeLifecycleEngine{}
		cfgNoDeploy := cfg
		cfgNoDeploy.DeployOnStart = false
		err := runWithDependencies(ctx, cfgNoDeploy, discardLogger(), serviceDependencies{
			newEngine: func(config.Config, *slog.Logger) (serviceEngine, error) { return engine, nil },
			newServer: func(workflow.ProcessEngine, *slog.Logger, httpapi.Options) (http.Handler, error) {
				return http.NewServeMux(), nil
			},
			serve: func(context.Context, *http.Server, *slog.Logger, time.Duration) error { return nil },
		})
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if engine.deployCalls != 0 || engine.workerCalls != 1 || engine.closeCalls != 1 {
			t.Fatalf("calls deploy=%d worker=%d close=%d", engine.deployCalls, engine.workerCalls, engine.closeCalls)
		}
	})
}

func TestCLIMainAndDefaultDependencies(t *testing.T) {
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	u, err := url.Parse(ts.URL)
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("HTTP_ADDR", u.Host)
	if code := cliMain([]string{"-healthcheck"}, io.Discard); code != 0 {
		t.Fatalf("expected healthcheck exit 0, got %d", code)
	}
	ts.Close()
	if code := cliMain([]string{"-healthcheck"}, io.Discard); code != 1 {
		t.Fatalf("expected healthcheck exit 1, got %d", code)
	}

	t.Setenv("API_KEY", "")
	if code := cliMain(nil, io.Discard); code != 1 {
		t.Fatalf("expected exit code 1 for invalid config, got %d", code)
	}

	t.Setenv("API_KEY", "0123456789abcdef")
	t.Setenv("ZEEBE_ADDRESS", "conflicting:26500")
	if code := cliMain(nil, io.Discard); code != 1 {
		t.Fatalf("expected exit code 1 for engine startup failure, got %d", code)
	}

	deps := defaultServiceDependencies()
	if _, err := deps.newEngine(config.Config{ZeebeAddress: "localhost:26500"}, discardLogger()); err == nil {
		t.Fatal("expected default engine factory to reject conflicting environment")
	}
	if _, err := deps.newServer(&fakeLifecycleEngine{}, discardLogger(), httpapi.Options{}); err == nil {
		t.Fatal("expected default server factory to reject missing API key")
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := deps.serve(ctx, &http.Server{Addr: "127.0.0.1:0"}, discardLogger(), time.Second); err != nil {
		t.Fatalf("default serve function: %v", err)
	}
}
