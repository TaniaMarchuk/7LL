package workflow

import (
	"context"

	"github.com/example/camunda-order-automation/internal/domain"
)

// ProcessEngine abstracts the Camunda/Zeebe operations required by the HTTP API.
type ProcessEngine interface {
	CheckReady(ctx context.Context) error
	StartProcess(ctx context.Context, bpmnProcessID string, variables map[string]any) (domain.StartProcessResult, error)
	PublishMessage(ctx context.Context, messageID, messageName, correlationKey string, variables map[string]any) error
}

// JobData carries metadata and decoded variables from an activated Zeebe job.
type JobData struct {
	Key                int64
	Type               string
	ProcessInstanceKey int64
	Retries            int32
	Variables          map[string]any
	Err                error
}

// JobActions isolates Zeebe job completion, failure, and BPMN error commands.
type JobActions interface {
	Complete(ctx context.Context, jobKey int64, variables map[string]any) error
	Fail(ctx context.Context, jobKey int64, retries int32, errorMessage string) error
	ThrowError(ctx context.Context, jobKey int64, errorCode, errorMessage string) error
}

// HandlerFunc processes a single Zeebe job.
type HandlerFunc func(ctx context.Context, actions JobActions, job JobData)
