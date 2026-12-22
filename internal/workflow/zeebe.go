package workflow

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/camunda/zeebe/clients/go/v8/pkg/entities"
	"github.com/camunda/zeebe/clients/go/v8/pkg/worker"
	"github.com/camunda/zeebe/clients/go/v8/pkg/zbc"

	"github.com/example/camunda-order-automation/internal/config"
	"github.com/example/camunda-order-automation/internal/domain"
)

const (
	maxResourceFileBytes  = 2 << 20 // 2 MiB
	defaultWorkerJobTTL   = 5 * time.Minute
	defaultRequestTimeout = 10 * time.Second
	defaultMessageTTL     = 15 * time.Minute
	defaultMaxJobsActive  = 32
)

// ZeebeAdapter wraps the official Camunda 8 Zeebe Go client.
type ZeebeAdapter struct {
	client     zbc.Client
	logger     *slog.Logger
	timeout    time.Duration
	messageTTL time.Duration

	mu         sync.Mutex
	workers    []worker.JobWorker
	closed     bool
	workerCtx  context.Context
	cancelWork context.CancelFunc
	closeOnce  sync.Once
	closeErr   error
}

// NewZeebeAdapter connects to a Zeebe gateway using the provided configuration.
func NewZeebeAdapter(cfg config.Config, logger *slog.Logger) (*ZeebeAdapter, error) {
	if err := validateSDKEnv(cfg); err != nil {
		return nil, err
	}

	client, err := zbc.NewClient(&zbc.ClientConfig{
		GatewayAddress:         cfg.ZeebeAddress,
		UsePlaintextConnection: cfg.ZeebePlaintext,
	})
	if err != nil {
		return nil, fmt.Errorf("create zeebe client: %w", err)
	}

	return NewZeebeAdapterWithClient(client, cfg, logger)
}

// validateSDKEnv rejects Zeebe SDK environment overrides so explicit configuration remains authoritative.
func validateSDKEnv(cfg config.Config) error {
	var conflicts []string
	if v := strings.TrimSpace(os.Getenv("ZEEBE_ADDRESS")); v != "" && v != cfg.ZeebeAddress {
		conflicts = append(conflicts, "ZEEBE_ADDRESS")
	}
	if v := strings.TrimSpace(os.Getenv("ZEEBE_INSECURE_CONNECTION")); v != "" && v != strconv.FormatBool(cfg.ZeebePlaintext) {
		conflicts = append(conflicts, "ZEEBE_INSECURE_CONNECTION")
	}
	for _, key := range []string{
		"ZEEBE_HOST",
		"ZEEBE_PORT",
		"ZEEBE_CA_CERTIFICATE_PATH",
		"ZEEBE_OVERRIDE_AUTHORITY",
		"ZEEBE_KEEP_ALIVE",
		"ZEEBE_CLIENT_ID",
		"ZEEBE_CLIENT_SECRET",
		"ZEEBE_TOKEN_AUDIENCE",
		"ZEEBE_TOKEN_SCOPE",
		"ZEEBE_AUTHORIZATION_SERVER_URL",
		"ZEEBE_AUTH_REQUEST_TIMEOUT",
		"ZEEBE_CLIENT_CONFIG_PATH",
	} {
		if strings.TrimSpace(os.Getenv(key)) != "" {
			conflicts = append(conflicts, key)
		}
	}
	if len(conflicts) > 0 {
		sort.Strings(conflicts)
		return fmt.Errorf("conflicting Zeebe SDK env vars would override explicit config: %s", strings.Join(conflicts, ", "))
	}
	return nil
}

// NewZeebeAdapterWithClient constructs a ZeebeAdapter around an existing zbc.Client.
func NewZeebeAdapterWithClient(client zbc.Client, cfg config.Config, logger *slog.Logger) (*ZeebeAdapter, error) {
	if client == nil {
		return nil, errors.New("zeebe client must not be nil")
	}
	if logger == nil {
		logger = slog.Default()
	}
	ttl := cfg.MessageTTL
	if ttl <= 0 {
		ttl = defaultMessageTTL
	}
	timeout := cfg.RequestTimeout
	if timeout <= 0 {
		timeout = defaultRequestTimeout
	}
	workCtx, cancelWork := context.WithCancel(context.Background())
	return &ZeebeAdapter{
		client:     client,
		logger:     logger,
		timeout:    timeout,
		messageTTL: ttl,
		workerCtx:  workCtx,
		cancelWork: cancelWork,
	}, nil
}

// CheckReady verifies connectivity to the Zeebe cluster via Topology RPC.
func (z *ZeebeAdapter) CheckReady(ctx context.Context) error {
	if _, err := z.client.NewTopologyCommand().Send(ctx); err != nil {
		return fmt.Errorf("zeebe topology check: %w", err)
	}
	return nil
}

// DeployResources validates, reads, and deploys BPMN/DMN resource files to Zeebe.
// It uses os.ReadFile + AddResource instead of AddResourceFile because the SDK helper calls log.Fatal on read errors.
func (z *ZeebeAdapter) DeployResources(ctx context.Context, paths ...string) error {
	cmd := z.client.NewDeployResourceCommand()
	for _, rawPath := range paths {
		cleanPath := filepath.Clean(rawPath)
		ext := filepath.Ext(cleanPath)
		if ext != ".bpmn" && ext != ".dmn" {
			return fmt.Errorf("unsupported resource extension %q for %q", ext, cleanPath)
		}
		content, err := readResourceFile(cleanPath)
		if err != nil {
			return err
		}
		cmd.AddResource(content, filepath.Base(cleanPath))
	}

	resp, err := cmd.Send(ctx)
	if err != nil {
		return fmt.Errorf("deploy resources: %w", err)
	}

	z.logger.Info("deployed Camunda resources", "deploymentKey", resp.GetKey(), "count", len(resp.GetDeployments()))
	return nil
}

func readResourceFile(path string) ([]byte, error) {
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW, 0)
	if err != nil {
		return nil, fmt.Errorf("open resource %q without following symlinks: %w", path, err)
	}
	defer f.Close()

	info, err := f.Stat()
	if err != nil {
		return nil, fmt.Errorf("stat resource %q: %w", path, err)
	}
	if !info.Mode().IsRegular() || info.Size() > maxResourceFileBytes {
		return nil, fmt.Errorf("resource %q must be a regular file <= %d bytes", path, maxResourceFileBytes)
	}
	content, err := io.ReadAll(io.LimitReader(f, maxResourceFileBytes+1))
	if err != nil {
		return nil, fmt.Errorf("read resource %q: %w", path, err)
	}
	if len(content) > maxResourceFileBytes {
		return nil, fmt.Errorf("resource %q must be <= %d bytes", path, maxResourceFileBytes)
	}
	return content, nil
}

// StartProcess creates a new instance of the latest deployed version of bpmnProcessID.
func (z *ZeebeAdapter) StartProcess(ctx context.Context, bpmnProcessID string, variables map[string]any) (domain.StartProcessResult, error) {
	cmd, err := z.client.NewCreateInstanceCommand().
		BPMNProcessId(bpmnProcessID).
		LatestVersion().
		VariablesFromMap(variables)
	if err != nil {
		return domain.StartProcessResult{}, fmt.Errorf("encode process variables: %w", err)
	}

	resp, err := cmd.Send(ctx)
	if err != nil {
		return domain.StartProcessResult{}, fmt.Errorf("create process instance: %w", err)
	}

	return domain.StartProcessResult{
		ProcessInstanceKey: resp.GetProcessInstanceKey(),
		BPMNProcessID:      resp.GetBpmnProcessId(),
		Version:            resp.GetVersion(),
	}, nil
}

// PublishMessage publishes a correlated message with TTL and deduplication messageId.
func (z *ZeebeAdapter) PublishMessage(ctx context.Context, messageID, messageName, correlationKey string, variables map[string]any) error {
	cmd, err := z.client.NewPublishMessageCommand().
		MessageName(messageName).
		CorrelationKey(correlationKey).
		MessageId(messageID).
		TimeToLive(z.messageTTL).
		VariablesFromMap(variables)
	if err != nil {
		return fmt.Errorf("encode message variables: %w", err)
	}

	if _, err := cmd.Send(ctx); err != nil {
		return fmt.Errorf("publish message %q: %w", messageName, err)
	}
	return nil
}

// StartWorkers opens a Zeebe job worker for every handler registered in handlers.
// maxJobsActive is distributed across all job types so the total active-job budget matches the configured value.
func (z *ZeebeAdapter) StartWorkers(handlers *Handlers, maxJobsActive int) error {
	if handlers == nil {
		return errors.New("handlers must not be nil")
	}
	if maxJobsActive <= 0 {
		maxJobsActive = defaultMaxJobsActive
	}
	workerName := workerOwnerName()
	registry := handlers.Registry()
	jobTypes := make([]string, 0, len(registry))
	for jobType := range registry {
		jobTypes = append(jobTypes, jobType)
	}
	sort.Strings(jobTypes)
	limits := perWorkerJobLimits(maxJobsActive, jobTypes)

	z.mu.Lock()
	defer z.mu.Unlock()
	if z.closed {
		return errors.New("cannot start workers on a closed zeebe adapter")
	}

	for _, jobType := range jobTypes {
		w := z.client.NewJobWorker().
			JobType(jobType).
			Handler(z.wrapJobHandler(registry[jobType])).
			Name(workerName).
			Timeout(defaultWorkerJobTTL).
			MaxJobsActive(limits[jobType]).
			RequestTimeout(z.timeout).
			Open()

		z.workers = append(z.workers, w)
		z.logger.Info("started zeebe worker", "jobType", jobType, "worker", workerName, "maxJobsActive", limits[jobType])
	}
	return nil
}

func perWorkerJobLimits(total int, jobTypes []string) map[string]int {
	limits := make(map[string]int, len(jobTypes))
	if len(jobTypes) == 0 {
		return limits
	}
	if total < len(jobTypes) {
		total = len(jobTypes)
	}
	base := total / len(jobTypes)
	remainder := total % len(jobTypes)
	for i, jobType := range jobTypes {
		limit := base
		if i < remainder {
			limit++
		}
		limits[jobType] = limit
	}
	return limits
}

func (z *ZeebeAdapter) wrapJobHandler(handler HandlerFunc) worker.JobHandler {
	return func(jc worker.JobClient, job entities.Job) {
		ctx, cancel := context.WithTimeout(z.workerCtx, z.timeout)
		defer cancel()

		actions := zeebeJobActions{client: jc}
		defer func() {
			if rec := recover(); rec != nil {
				z.logger.Error("recovered panic in job worker", "jobKey", job.GetKey(), "jobType", job.GetType(), "panic", rec)
				failCtx, failCancel := context.WithTimeout(context.Background(), failCommandTimeout)
				defer failCancel()
				retries := job.GetRetries() - 1
				if retries < 0 {
					retries = 0
				}
				_ = actions.Fail(failCtx, job.GetKey(), retries, "internal worker panic")
			}
		}()

		vars, err := job.GetVariablesAsMap()
		handler(ctx, actions, JobData{
			Key:                job.GetKey(),
			Type:               job.GetType(),
			ProcessInstanceKey: job.GetProcessInstanceKey(),
			Retries:            job.GetRetries(),
			Variables:          vars,
			Err:                err,
		})
	}
}

// Close gracefully stops all workers while in-flight handlers can still complete,
// then cancels the worker context and closes the underlying gRPC client exactly once.
func (z *ZeebeAdapter) Close() error {
	z.closeOnce.Do(func() {
		z.mu.Lock()
		z.closed = true
		workers := z.workers
		z.workers = nil
		z.mu.Unlock()

		var wg sync.WaitGroup
		for _, w := range workers {
			wg.Add(1)
			go func(jw worker.JobWorker) {
				defer wg.Done()
				// In Zeebe Go SDK v8.5, Close() already waits for AwaitClose().
				jw.Close()
			}(w)
		}
		wg.Wait()

		z.cancelWork()
		z.closeErr = z.client.Close()
	})
	return z.closeErr
}

func workerOwnerName() string {
	host, err := os.Hostname()
	if err != nil || host == "" {
		return "go-order-automation"
	}
	return "go-order-automation-" + host
}

type zeebeJobActions struct {
	client worker.JobClient
}

func (a zeebeJobActions) Complete(ctx context.Context, jobKey int64, variables map[string]any) error {
	cmd, err := a.client.NewCompleteJobCommand().JobKey(jobKey).VariablesFromMap(variables)
	if err != nil {
		return fmt.Errorf("encode complete variables for job %d: %w", jobKey, err)
	}
	if _, err = cmd.Send(ctx); err != nil {
		return fmt.Errorf("complete job %d: %w", jobKey, err)
	}
	return nil
}

func (a zeebeJobActions) Fail(ctx context.Context, jobKey int64, retries int32, errorMessage string) error {
	if _, err := a.client.NewFailJobCommand().
		JobKey(jobKey).
		Retries(retries).
		ErrorMessage(errorMessage).
		Send(ctx); err != nil {
		return fmt.Errorf("fail job %d: %w", jobKey, err)
	}
	return nil
}

func (a zeebeJobActions) ThrowError(ctx context.Context, jobKey int64, errorCode, errorMessage string) error {
	if _, err := a.client.NewThrowErrorCommand().
		JobKey(jobKey).
		ErrorCode(errorCode).
		ErrorMessage(errorMessage).
		Send(ctx); err != nil {
		return fmt.Errorf("throw BPMN error %q for job %d: %w", errorCode, jobKey, err)
	}
	return nil
}
