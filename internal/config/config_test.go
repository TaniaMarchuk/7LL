package config_test

import (
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/example/camunda-order-automation/internal/config"
)

func TestLoadDefaults(t *testing.T) {
	t.Parallel()

	cfg, err := config.LoadFromLookup(func(key string) (string, bool) {
		if key == "API_KEY" {
			return "0123456789abcdef", true
		}
		return "", false
	})
	if err != nil {
		t.Fatalf("expected no error, got %v", err)
	}

	if cfg.HTTPAddr != ":8080" {
		t.Errorf("expected HTTPAddr :8080, got %q", cfg.HTTPAddr)
	}
	if cfg.ZeebeAddress != "localhost:26500" {
		t.Errorf("expected ZeebeAddress localhost:26500, got %q", cfg.ZeebeAddress)
	}
	if cfg.ZeebePlaintext {
		t.Errorf("expected ZeebePlaintext false by default (TLS-on)")
	}
	if !cfg.DeployOnStart {
		t.Errorf("expected DeployOnStart true by default")
	}
	if cfg.AllowPaymentSimulation {
		t.Errorf("expected AllowPaymentSimulation false by default")
	}
	if cfg.MessageTTL != 15*time.Minute {
		t.Errorf("expected MessageTTL 15m, got %s", cfg.MessageTTL)
	}
	if cfg.RequestTimeout != 10*time.Second {
		t.Errorf("expected RequestTimeout 10s, got %s", cfg.RequestTimeout)
	}
	if cfg.ShutdownTimeout != 20*time.Second {
		t.Errorf("expected ShutdownTimeout 20s, got %s", cfg.ShutdownTimeout)
	}
	if cfg.WorkerMaxJobsActive != 32 {
		t.Errorf("expected WorkerMaxJobsActive 32, got %d", cfg.WorkerMaxJobsActive)
	}
	if cfg.RateLimitPerMinute != 60 {
		t.Errorf("expected RateLimitPerMinute 60, got %d", cfg.RateLimitPerMinute)
	}
}

func TestLoadCustomValuesAndEmptyFallback(t *testing.T) {
	t.Parallel()

	env := map[string]string{
		"HTTP_ADDR":                    "   ",
		"ZEEBE_ADDRESS":                "zeebe:26500",
		"ZEEBE_PLAINTEXT":              "true",
		"DEPLOY_ON_START":              "false",
		"BPMN_PATH":                    "/app/process.bpmn",
		"DMN_PATH":                     "/app/rules.dmn",
		"REQUEST_TIMEOUT":              "5s",
		"MESSAGE_TTL":                  "30m",
		"WORKER_MAX_JOBS_ACTIVE":       "64",
		"RATE_LIMIT_PER_MINUTE":        "120",
		"LOG_LEVEL":                    "debug",
		"API_KEY":                      " 0123456789abcdef ",
		"ALLOW_PAYMENT_ERR_SIMULATION": "true",
	}

	cfg, err := config.LoadFromLookup(func(key string) (string, bool) {
		v, ok := env[key]
		return v, ok
	})
	if err != nil {
		t.Fatalf("expected no error, got %v", err)
	}

	if cfg.HTTPAddr != ":8080" {
		t.Errorf("expected empty HTTP_ADDR to fall back to :8080, got %q", cfg.HTTPAddr)
	}
	if !cfg.ZeebePlaintext || cfg.DeployOnStart || !cfg.AllowPaymentSimulation {
		t.Errorf("unexpected bool config values: %+v", cfg)
	}
	if cfg.APIKey != "0123456789abcdef" {
		t.Errorf("expected trimmed API_KEY, got %q", cfg.APIKey)
	}
	if cfg.MessageTTL != 30*time.Minute {
		t.Errorf("unexpected MessageTTL: %s", cfg.MessageTTL)
	}
	if cfg.WorkerMaxJobsActive != 64 {
		t.Errorf("unexpected WorkerMaxJobsActive: %d", cfg.WorkerMaxJobsActive)
	}
	if cfg.RateLimitPerMinute != 120 {
		t.Errorf("unexpected RateLimitPerMinute: %d", cfg.RateLimitPerMinute)
	}
	if cfg.ShutdownTimeout != 15*time.Second {
		t.Errorf("expected derived ShutdownTimeout 15s, got %s", cfg.ShutdownTimeout)
	}
}

func TestLoadValidationErrors(t *testing.T) {
	t.Parallel()

	if _, err := config.LoadFromLookup(nil); err == nil {
		t.Fatal("expected error for nil lookup")
	}

	tests := []struct {
		name    string
		env     map[string]string
		wantErr string
	}{
		{"missing API_KEY", map[string]string{}, "API_KEY is required"},
		{"empty API_KEY", map[string]string{"API_KEY": "   "}, "API_KEY must not be empty"},
		{"short API_KEY", map[string]string{"API_KEY": "short-key"}, "API_KEY must be between"},
		{"long API_KEY", map[string]string{"API_KEY": strings.Repeat("a", 257)}, "API_KEY must be between"},
		{"API_KEY with internal whitespace", map[string]string{"API_KEY": "0123456789abc def"}, "API_KEY must not contain whitespace"},
		{"invalid ZEEBE_ADDRESS", map[string]string{"ZEEBE_ADDRESS": "missing-port"}, "ZEEBE_ADDRESS must be a valid host:port"},
		{"ZEEBE_ADDRESS empty host", map[string]string{"ZEEBE_ADDRESS": ":26500"}, "ZEEBE_ADDRESS must be a valid host:port"},
		{"ZEEBE_ADDRESS bad port", map[string]string{"ZEEBE_ADDRESS": "zeebe:abc"}, "ZEEBE_ADDRESS must be a valid host:port"},
		{"invalid HTTP_ADDR", map[string]string{"HTTP_ADDR": "localhost"}, "HTTP_ADDR must be a valid host:port"},
		{"HTTP_ADDR whitespace host", map[string]string{"HTTP_ADDR": "local host:8080"}, "HTTP_ADDR must be a valid host:port"},
		{"invalid ZEEBE_PLAINTEXT", map[string]string{"ZEEBE_PLAINTEXT": "not-a-bool"}, "invalid ZEEBE_PLAINTEXT"},
		{"invalid DEPLOY_ON_START", map[string]string{"DEPLOY_ON_START": "maybe"}, "invalid DEPLOY_ON_START"},
		{"invalid ALLOW_PAYMENT_ERR_SIMULATION", map[string]string{"ALLOW_PAYMENT_ERR_SIMULATION": "yup"}, "invalid ALLOW_PAYMENT_ERR_SIMULATION"},
		{"invalid REQUEST_TIMEOUT", map[string]string{"REQUEST_TIMEOUT": "abc"}, "invalid REQUEST_TIMEOUT"},
		{"too small REQUEST_TIMEOUT", map[string]string{"REQUEST_TIMEOUT": "10ms"}, "REQUEST_TIMEOUT must be between"},
		{"too large REQUEST_TIMEOUT", map[string]string{"REQUEST_TIMEOUT": "120s"}, "REQUEST_TIMEOUT must be between"},
		{"too small SHUTDOWN_TIMEOUT", map[string]string{"SHUTDOWN_TIMEOUT": "100ms"}, "SHUTDOWN_TIMEOUT must be between"},
		{"too large SHUTDOWN_TIMEOUT", map[string]string{"SHUTDOWN_TIMEOUT": "5m"}, "SHUTDOWN_TIMEOUT must be between"},
		{"invalid SHUTDOWN_TIMEOUT", map[string]string{"SHUTDOWN_TIMEOUT": "soon"}, "invalid SHUTDOWN_TIMEOUT"},
		{"too small MESSAGE_TTL", map[string]string{"MESSAGE_TTL": "100ms"}, "MESSAGE_TTL must be between"},
		{"too large MESSAGE_TTL", map[string]string{"MESSAGE_TTL": "48h"}, "MESSAGE_TTL must be between"},
		{"invalid WORKER_MAX_JOBS_ACTIVE", map[string]string{"WORKER_MAX_JOBS_ACTIVE": "many"}, "invalid WORKER_MAX_JOBS_ACTIVE"},
		{"below required workers", map[string]string{"WORKER_MAX_JOBS_ACTIVE": "11"}, "WORKER_MAX_JOBS_ACTIVE must be between"},
		{"zero WORKER_MAX_JOBS_ACTIVE", map[string]string{"WORKER_MAX_JOBS_ACTIVE": "0"}, "WORKER_MAX_JOBS_ACTIVE must be between"},
		{"excessive WORKER_MAX_JOBS_ACTIVE", map[string]string{"WORKER_MAX_JOBS_ACTIVE": "9999"}, "WORKER_MAX_JOBS_ACTIVE must be between"},
		{"invalid RATE_LIMIT_PER_MINUTE", map[string]string{"RATE_LIMIT_PER_MINUTE": "many"}, "invalid RATE_LIMIT_PER_MINUTE"},
		{"zero RATE_LIMIT_PER_MINUTE", map[string]string{"RATE_LIMIT_PER_MINUTE": "0"}, "RATE_LIMIT_PER_MINUTE must be between"},
		{"excessive RATE_LIMIT_PER_MINUTE", map[string]string{"RATE_LIMIT_PER_MINUTE": "10001"}, "RATE_LIMIT_PER_MINUTE must be between"},
		{"invalid LOG_LEVEL", map[string]string{"LOG_LEVEL": "trace"}, "invalid LOG_LEVEL"},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			_, err := config.LoadFromLookup(func(key string) (string, bool) {
				if key == "API_KEY" {
					if v, ok := tc.env[key]; ok {
						return v, true
					}
					if tc.name == "missing API_KEY" {
						return "", false
					}
					return "0123456789abcdef", true
				}
				v, ok := tc.env[key]
				return v, ok
			})
			if err == nil {
				t.Fatalf("expected error for %s, got nil", tc.name)
			}
			if !strings.Contains(err.Error(), tc.wantErr) {
				t.Fatalf("expected error containing %q, got %q", tc.wantErr, err.Error())
			}
		})
	}
}

func TestParseLogLevel(t *testing.T) {
	t.Parallel()

	cases := map[string]slog.Level{
		"debug": slog.LevelDebug,
		"info":  slog.LevelInfo,
		"warn":  slog.LevelWarn,
		"error": slog.LevelError,
	}
	for in, want := range cases {
		got, err := config.ParseLogLevel(in)
		if err != nil || got != want {
			t.Errorf("ParseLogLevel(%q) = (%v, %v), want (%v, nil)", in, got, err, want)
		}
	}
	if _, err := config.ParseLogLevel("verbose"); err == nil {
		t.Error("expected error for unknown level")
	}
}
