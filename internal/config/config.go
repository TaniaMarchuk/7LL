package config

import (
	"errors"
	"fmt"
	"log/slog"
	"net"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/example/camunda-order-automation/internal/domain"
)

// LookupFunc retrieves the value of an environment variable.
type LookupFunc func(key string) (string, bool)

// Config holds immutable runtime settings for the order automation service.
type Config struct {
	HTTPAddr               string
	ZeebeAddress           string
	ZeebePlaintext         bool
	DeployOnStart          bool
	BPMNPath               string
	DMNPath                string
	RequestTimeout         time.Duration
	ShutdownTimeout        time.Duration
	WorkerMaxJobsActive    int
	RateLimitPerMinute     int
	LogLevel               string
	APIKey                 string
	AllowPaymentSimulation bool
	MessageTTL             time.Duration
}

const (
	defaultHTTPAddr            = ":8080"
	defaultZeebeAddress        = "localhost:26500"
	defaultZeebePlaintext      = false
	defaultDeployOnStart       = true
	defaultBPMNPath            = "bpmn/order-processing.bpmn"
	defaultDMNPath             = "bpmn/discount-rules.dmn"
	defaultRequestTimeout      = 10 * time.Second
	defaultWorkerMaxJobsActive = 32
	defaultRateLimitPerMinute  = 60
	defaultLogLevel            = "info"
	defaultMessageTTL          = 15 * time.Minute
	defaultShutdownExtra       = 10 * time.Second

	minRequestTimeout  = 100 * time.Millisecond
	maxRequestTimeout  = 60 * time.Second
	minShutdownTimeout = time.Second
	maxShutdownTimeout = 120 * time.Second
	maxJobsActiveCap   = 256
	minRateLimit       = 1
	maxRateLimit       = 10_000
	minMessageTTL      = time.Second
	maxMessageTTL      = 24 * time.Hour
	minAPIKeyLength    = 16
	maxAPIKeyLength    = 256
)

// Load reads and validates configuration from process environment variables.
func Load() (Config, error) {
	return LoadFromLookup(os.LookupEnv)
}

// LoadFromLookup reads and validates configuration using the supplied lookup function.
func LoadFromLookup(lookup LookupFunc) (Config, error) {
	if lookup == nil {
		return Config{}, errors.New("lookup function must not be nil")
	}

	zeebeAddr := getString(lookup, "ZEEBE_ADDRESS", defaultZeebeAddress)
	if err := validateHostPort(zeebeAddr, true); err != nil {
		return Config{}, fmt.Errorf("ZEEBE_ADDRESS must be a valid host:port: %w", err)
	}

	plaintext, err := getBool(lookup, "ZEEBE_PLAINTEXT", defaultZeebePlaintext)
	if err != nil {
		return Config{}, err
	}

	deployOnStart, err := getBool(lookup, "DEPLOY_ON_START", defaultDeployOnStart)
	if err != nil {
		return Config{}, err
	}

	allowSim, err := getBool(lookup, "ALLOW_PAYMENT_ERR_SIMULATION", false)
	if err != nil {
		return Config{}, err
	}

	timeout, err := getBoundedDuration(lookup, "REQUEST_TIMEOUT", defaultRequestTimeout, minRequestTimeout, maxRequestTimeout)
	if err != nil {
		return Config{}, err
	}

	shutdownTimeout, err := getBoundedDuration(lookup, "SHUTDOWN_TIMEOUT", timeout+defaultShutdownExtra, minShutdownTimeout, maxShutdownTimeout)
	if err != nil {
		return Config{}, err
	}

	msgTTL, err := getBoundedDuration(lookup, "MESSAGE_TTL", defaultMessageTTL, minMessageTTL, maxMessageTTL)
	if err != nil {
		return Config{}, err
	}

	maxJobs, err := getBoundedInt(lookup, "WORKER_MAX_JOBS_ACTIVE", defaultWorkerMaxJobsActive, len(domain.AllJobTypes()), maxJobsActiveCap)
	if err != nil {
		return Config{}, err
	}

	rateLimit, err := getBoundedInt(lookup, "RATE_LIMIT_PER_MINUTE", defaultRateLimitPerMinute, minRateLimit, maxRateLimit)
	if err != nil {
		return Config{}, err
	}

	logLevel := strings.ToLower(getString(lookup, "LOG_LEVEL", defaultLogLevel))
	if _, err := ParseLogLevel(logLevel); err != nil {
		return Config{}, err
	}

	httpAddr := getString(lookup, "HTTP_ADDR", defaultHTTPAddr)
	if err := validateHostPort(httpAddr, false); err != nil {
		return Config{}, fmt.Errorf("HTTP_ADDR must be a valid host:port: %w", err)
	}
	bpmnPath := getString(lookup, "BPMN_PATH", defaultBPMNPath)
	dmnPath := getString(lookup, "DMN_PATH", defaultDMNPath)

	apiKey, err := getAPIKey(lookup)
	if err != nil {
		return Config{}, err
	}

	return Config{
		HTTPAddr:               httpAddr,
		ZeebeAddress:           zeebeAddr,
		ZeebePlaintext:         plaintext,
		DeployOnStart:          deployOnStart,
		BPMNPath:               bpmnPath,
		DMNPath:                dmnPath,
		RequestTimeout:         timeout,
		ShutdownTimeout:        shutdownTimeout,
		WorkerMaxJobsActive:    maxJobs,
		RateLimitPerMinute:     rateLimit,
		LogLevel:               logLevel,
		APIKey:                 apiKey,
		AllowPaymentSimulation: allowSim,
		MessageTTL:             msgTTL,
	}, nil
}

// ParseLogLevel converts a configured level string into slog.Level.
func ParseLogLevel(level string) (slog.Level, error) {
	switch strings.ToLower(strings.TrimSpace(level)) {
	case "debug":
		return slog.LevelDebug, nil
	case "info":
		return slog.LevelInfo, nil
	case "warn":
		return slog.LevelWarn, nil
	case "error":
		return slog.LevelError, nil
	default:
		return 0, fmt.Errorf("invalid LOG_LEVEL %q (allowed: debug, info, warn, error)", level)
	}
}

func validateHostPort(raw string, requireHost bool) error {
	host, port, err := net.SplitHostPort(raw)
	if err != nil {
		return err
	}
	if requireHost && strings.TrimSpace(host) == "" {
		return errors.New("host must not be empty")
	}
	if strings.ContainsAny(host, " \t\r\n") {
		return errors.New("host must not contain whitespace")
	}
	if port == "" {
		return errors.New("port must not be empty")
	}
	portNum, err := strconv.Atoi(port)
	if err != nil || portNum < 1 || portNum > 65535 {
		return errors.New("port must be numeric between 1 and 65535")
	}
	return nil
}

func getAPIKey(lookup LookupFunc) (string, error) {
	raw, ok := lookup("API_KEY")
	if !ok {
		return "", errors.New("API_KEY is required")
	}
	key := strings.TrimSpace(raw)
	if key == "" {
		return "", errors.New("API_KEY must not be empty or whitespace-only")
	}
	if strings.ContainsAny(key, " \t\r\n") {
		return "", errors.New("API_KEY must not contain whitespace")
	}
	if len(key) < minAPIKeyLength || len(key) > maxAPIKeyLength {
		return "", fmt.Errorf("API_KEY must be between %d and %d characters", minAPIKeyLength, maxAPIKeyLength)
	}
	return key, nil
}

func getString(lookup LookupFunc, key, fallback string) string {
	val, ok := lookup(key)
	if !ok {
		return fallback
	}
	trimmed := strings.TrimSpace(val)
	if trimmed == "" {
		return fallback
	}
	return trimmed
}

func getBool(lookup LookupFunc, key string, fallback bool) (bool, error) {
	raw, ok := lookup(key)
	if !ok || strings.TrimSpace(raw) == "" {
		return fallback, nil
	}
	parsed, err := strconv.ParseBool(strings.TrimSpace(raw))
	if err != nil {
		return false, fmt.Errorf("invalid %s %q: %w", key, raw, err)
	}
	return parsed, nil
}

func getBoundedDuration(lookup LookupFunc, key string, fallback, minVal, maxVal time.Duration) (time.Duration, error) {
	raw, ok := lookup(key)
	if !ok || strings.TrimSpace(raw) == "" {
		return fallback, nil
	}
	parsed, err := time.ParseDuration(strings.TrimSpace(raw))
	if err != nil {
		return 0, fmt.Errorf("invalid %s %q: %w", key, raw, err)
	}
	if parsed < minVal || parsed > maxVal {
		return 0, fmt.Errorf("%s must be between %s and %s, got %s", key, minVal, maxVal, parsed)
	}
	return parsed, nil
}

func getBoundedInt(lookup LookupFunc, key string, fallback, minVal, maxVal int) (int, error) {
	raw, ok := lookup(key)
	if !ok || strings.TrimSpace(raw) == "" {
		return fallback, nil
	}
	parsed, err := strconv.Atoi(strings.TrimSpace(raw))
	if err != nil {
		return 0, fmt.Errorf("invalid %s %q: %w", key, raw, err)
	}
	if parsed < minVal || parsed > maxVal {
		return 0, fmt.Errorf("%s must be between %d and %d, got %d", key, minVal, maxVal, parsed)
	}
	return parsed, nil
}
