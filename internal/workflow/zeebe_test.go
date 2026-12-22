package workflow

import (
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/camunda/zeebe/clients/go/v8/pkg/commands"
	"github.com/camunda/zeebe/clients/go/v8/pkg/entities"
	"github.com/camunda/zeebe/clients/go/v8/pkg/pb"
	"github.com/camunda/zeebe/clients/go/v8/pkg/worker"
	"github.com/camunda/zeebe/clients/go/v8/pkg/zbc"
	"google.golang.org/grpc"

	"github.com/example/camunda-order-automation/internal/config"
	"github.com/example/camunda-order-automation/internal/domain"
)

type stubGateway struct {
	pb.GatewayClient
	err          error
	lastMsgReq   *pb.PublishMessageRequest
	lastFailReq  *pb.FailJobRequest
	lastThrowReq *pb.ThrowErrorRequest
}

func (g *stubGateway) Topology(_ context.Context, _ *pb.TopologyRequest, _ ...grpc.CallOption) (*pb.TopologyResponse, error) {
	return &pb.TopologyResponse{}, g.err
}

func (g *stubGateway) DeployResource(_ context.Context, _ *pb.DeployResourceRequest, _ ...grpc.CallOption) (*pb.DeployResourceResponse, error) {
	return &pb.DeployResourceResponse{Key: 42}, g.err
}

func (g *stubGateway) CreateProcessInstance(_ context.Context, _ *pb.CreateProcessInstanceRequest, _ ...grpc.CallOption) (*pb.CreateProcessInstanceResponse, error) {
	return &pb.CreateProcessInstanceResponse{
		ProcessInstanceKey: 99,
		BpmnProcessId:      domain.ProcessOrderProcessing,
		Version:            1,
	}, g.err
}

func (g *stubGateway) PublishMessage(_ context.Context, in *pb.PublishMessageRequest, _ ...grpc.CallOption) (*pb.PublishMessageResponse, error) {
	g.lastMsgReq = in
	return &pb.PublishMessageResponse{}, g.err
}

func (g *stubGateway) CompleteJob(_ context.Context, _ *pb.CompleteJobRequest, _ ...grpc.CallOption) (*pb.CompleteJobResponse, error) {
	return &pb.CompleteJobResponse{}, g.err
}

func (g *stubGateway) FailJob(_ context.Context, in *pb.FailJobRequest, _ ...grpc.CallOption) (*pb.FailJobResponse, error) {
	g.lastFailReq = in
	return &pb.FailJobResponse{}, g.err
}

func (g *stubGateway) ThrowError(_ context.Context, in *pb.ThrowErrorRequest, _ ...grpc.CallOption) (*pb.ThrowErrorResponse, error) {
	g.lastThrowReq = in
	return &pb.ThrowErrorResponse{}, g.err
}

type emptyActivateJobsStream struct {
	grpc.ClientStream
}

func (s *emptyActivateJobsStream) Recv() (*pb.ActivateJobsResponse, error) {
	return nil, io.EOF
}

func (g *stubGateway) ActivateJobs(_ context.Context, _ *pb.ActivateJobsRequest, _ ...grpc.CallOption) (pb.Gateway_ActivateJobsClient, error) {
	if g.err != nil {
		return nil, g.err
	}
	return &emptyActivateJobsStream{}, nil
}

type stubZeebeClient struct {
	zbc.Client
	gw     *stubGateway
	closed bool
}

func noRetry(context.Context, error) bool { return false }

func (s *stubZeebeClient) NewTopologyCommand() *commands.TopologyCommand {
	return commands.NewTopologyCommand(s.gw, noRetry)
}
func (s *stubZeebeClient) NewDeployResourceCommand() *commands.DeployResourceCommand {
	return commands.NewDeployResourceCommand(s.gw, noRetry)
}
func (s *stubZeebeClient) NewCreateInstanceCommand() commands.CreateInstanceCommandStep1 {
	return commands.NewCreateInstanceCommand(s.gw, noRetry)
}
func (s *stubZeebeClient) NewPublishMessageCommand() commands.PublishMessageCommandStep1 {
	return commands.NewPublishMessageCommand(s.gw, noRetry)
}
func (s *stubZeebeClient) NewCompleteJobCommand() commands.CompleteJobCommandStep1 {
	return commands.NewCompleteJobCommand(s.gw, noRetry)
}
func (s *stubZeebeClient) NewFailJobCommand() commands.FailJobCommandStep1 {
	return commands.NewFailJobCommand(s.gw, noRetry)
}
func (s *stubZeebeClient) NewThrowErrorCommand() commands.ThrowErrorCommandStep1 {
	return commands.NewThrowErrorCommand(s.gw, noRetry)
}
func (s *stubZeebeClient) NewJobWorker() worker.JobWorkerBuilderStep1 {
	return worker.NewJobWorkerBuilder(s.gw, s, noRetry)
}
func (s *stubZeebeClient) Close() error {
	s.closed = true
	return nil
}

func TestZeebeAdapterOperations(t *testing.T) {
	t.Parallel()

	if _, err := NewZeebeAdapterWithClient(nil, config.Config{}, nil); err == nil {
		t.Fatal("expected error for nil client")
	}

	gw := &stubGateway{}
	stub := &stubZeebeClient{gw: gw}
	adapter, err := NewZeebeAdapterWithClient(stub, config.Config{RequestTimeout: 5 * time.Second, MessageTTL: 10 * time.Minute}, nil)
	if err != nil {
		t.Fatalf("NewZeebeAdapterWithClient: %v", err)
	}

	if err := adapter.CheckReady(context.Background()); err != nil {
		t.Fatalf("CheckReady: %v", err)
	}
	if err := adapter.DeployResources(context.Background(), "../../bpmn/order-processing.bpmn", "../../bpmn/discount-rules.dmn"); err != nil {
		t.Fatalf("DeployResources: %v", err)
	}

	res, err := adapter.StartProcess(context.Background(), domain.ProcessOrderProcessing, map[string]any{"orderId": "ord-1"})
	if err != nil || res.ProcessInstanceKey != 99 {
		t.Fatalf("StartProcess: res=%+v err=%v", res, err)
	}

	if err := adapter.PublishMessage(context.Background(), "ord-1:tx-1", domain.MessagePaymentConfirmed, "ord-1", map[string]any{"paymentStatus": "CONFIRMED"}); err != nil {
		t.Fatalf("PublishMessage: %v", err)
	}
	if gw.lastMsgReq.GetMessageId() != "ord-1:tx-1" || gw.lastMsgReq.GetTimeToLive() != int64((10*time.Minute)/time.Millisecond) {
		t.Fatalf("expected messageId and TTL set, got id=%q ttl=%d", gw.lastMsgReq.GetMessageId(), gw.lastMsgReq.GetTimeToLive())
	}

	// Verify idempotent Close.
	if err := adapter.Close(); err != nil {
		t.Fatalf("first Close: %v", err)
	}
	if !stub.closed {
		t.Error("expected client closed")
	}
	if err := adapter.Close(); err != nil {
		t.Fatalf("second Close: %v", err)
	}
}

func TestZeebeAdapterErrorPathsAndValidation(t *testing.T) {
	t.Parallel()

	gw := &stubGateway{err: errors.New("broker error")}
	stub := &stubZeebeClient{gw: gw}
	adapter, _ := NewZeebeAdapterWithClient(stub, config.Config{RequestTimeout: 5 * time.Second}, nil)

	if err := adapter.CheckReady(context.Background()); err == nil {
		t.Error("expected CheckReady error")
	}
	if err := adapter.DeployResources(context.Background(), "invalid.txt"); err == nil {
		t.Error("expected extension error")
	}
	if err := adapter.DeployResources(context.Background(), "missing.bpmn"); err == nil {
		t.Error("expected missing file error")
	}
	if err := adapter.DeployResources(context.Background(), "../../bpmn/order-processing.bpmn"); err == nil {
		t.Error("expected deploy RPC error")
	}
	if _, err := adapter.StartProcess(context.Background(), domain.ProcessOrderProcessing, nil); err == nil {
		t.Error("expected StartProcess error")
	}
	if err := adapter.PublishMessage(context.Background(), "m1", domain.MessagePaymentConfirmed, "o1", nil); err == nil {
		t.Error("expected PublishMessage error")
	}
	if _, err := adapter.StartProcess(context.Background(), domain.ProcessOrderProcessing, map[string]any{"bad": make(chan int)}); err == nil {
		t.Error("expected encode error")
	}
	if err := adapter.PublishMessage(context.Background(), "m1", "m", "k", map[string]any{"bad": make(chan int)}); err == nil {
		t.Error("expected encode error")
	}
}

func TestZeebeJobActionsAndPanicRecovery(t *testing.T) {
	t.Parallel()

	gw := &stubGateway{}
	jc := &stubZeebeClient{gw: gw}
	actions := zeebeJobActions{client: jc}

	if err := actions.Complete(context.Background(), 1, map[string]any{"ok": true}); err != nil {
		t.Fatalf("Complete: %v", err)
	}
	if err := actions.Fail(context.Background(), 1, 2, "oops"); err != nil {
		t.Fatalf("Fail: %v", err)
	}
	if err := actions.ThrowError(context.Background(), 1, domain.ErrCodePaymentFailed, "declined"); err != nil {
		t.Fatalf("ThrowError: %v", err)
	}
	if err := actions.Complete(context.Background(), 1, map[string]any{"bad": make(chan int)}); err == nil {
		t.Error("expected encode error")
	}

	gwErr := &stubGateway{err: errors.New("rpc down")}
	errActions := zeebeJobActions{client: &stubZeebeClient{gw: gwErr}}
	if err := errActions.Complete(context.Background(), 1, map[string]any{"ok": true}); err == nil {
		t.Error("expected Complete error")
	}
	if err := errActions.Fail(context.Background(), 1, 1, "x"); err == nil {
		t.Error("expected Fail error")
	}
	if err := errActions.ThrowError(context.Background(), 1, "E", "x"); err == nil {
		t.Error("expected ThrowError error")
	}

	stub := &stubZeebeClient{gw: gw}
	adapter, _ := NewZeebeAdapterWithClient(stub, config.Config{RequestTimeout: 5 * time.Second}, nil)
	wrapped := adapter.wrapJobHandler(func(context.Context, JobActions, JobData) {
		panic("boom")
	})
	wrapped(jc, entities.Job{ActivatedJob: &pb.ActivatedJob{Key: 77, Type: "t", Retries: 2, Variables: `{}`}})
	if gw.lastFailReq == nil || gw.lastFailReq.GetJobKey() != 77 || gw.lastFailReq.GetRetries() != 1 {
		t.Fatalf("expected panic to fail job 77 with retries=1, got %+v", gw.lastFailReq)
	}
}

func TestZeebeAdapterDefaultsWorkersAndClose(t *testing.T) {
	gw := &stubGateway{}
	stub := &stubZeebeClient{gw: gw}
	adapter, err := NewZeebeAdapterWithClient(stub, config.Config{}, nil)
	if err != nil {
		t.Fatalf("NewZeebeAdapterWithClient: %v", err)
	}
	if adapter.timeout != defaultRequestTimeout || adapter.messageTTL != defaultMessageTTL {
		t.Fatalf("expected default timeout/TTL, got %s/%s", adapter.timeout, adapter.messageTTL)
	}

	handlers := NewHandlers(nil)
	if err := adapter.StartWorkers(nil, 0); err == nil {
		t.Fatal("expected nil handlers error")
	}
	if err := adapter.StartWorkers(handlers, len(domain.AllJobTypes())+1); err != nil {
		t.Fatalf("StartWorkers: %v", err)
	}

	var wg sync.WaitGroup
	errs := make(chan error, 2)
	for i := 0; i < 2; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			errs <- adapter.Close()
		}()
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatalf("concurrent Close: %v", err)
		}
	}
	if !stub.closed {
		t.Error("expected underlying client to be closed")
	}
	if err := adapter.StartWorkers(handlers, 12); err == nil {
		t.Fatal("expected StartWorkers after Close to fail")
	}
	if err := adapter.Close(); err != nil {
		t.Fatalf("idempotent Close: %v", err)
	}
}

func TestPerWorkerJobLimits(t *testing.T) {
	t.Parallel()
	all := domain.AllJobTypes()
	limits := perWorkerJobLimits(len(all)+1, all)
	total, extra := 0, 0
	for _, jobType := range all {
		limit := limits[jobType]
		total += limit
		if limit > 1 {
			extra++
		}
	}
	if total != len(all)+1 || extra != 1 {
		t.Fatalf("limits=%v sum=%d extras=%d", limits, total, extra)
	}
	if got := perWorkerJobLimits(1, all); len(got) != len(all) {
		t.Fatalf("expected all job types to get a worker, got %v", got)
	}
	for jobType, limit := range perWorkerJobLimits(1, all) {
		if limit != 1 {
			t.Errorf("%s limit=%d want 1", jobType, limit)
		}
	}
	if len(perWorkerJobLimits(10, nil)) != 0 {
		t.Error("expected no limits for empty job types")
	}
}

func TestValidateSDKEnvRejectsConflictsWithoutMutation(t *testing.T) {
	t.Setenv("ZEEBE_ADDRESS", "other:26500")
	t.Setenv("ZEEBE_CLIENT_SECRET", "secret")
	cfg := config.Config{ZeebeAddress: "expected:26500", ZeebePlaintext: false}
	err := validateSDKEnv(cfg)
	if err == nil {
		t.Fatal("expected conflict error")
	}
	if _, ok := os.LookupEnv("ZEEBE_ADDRESS"); !ok {
		t.Error("conflicting environment variable must not be mutated")
	}
	if _, ok := os.LookupEnv("ZEEBE_CLIENT_SECRET"); !ok {
		t.Error("SDK environment variable must not be unset")
	}
	if _, err := NewZeebeAdapter(cfg, nil); err == nil {
		t.Fatal("expected NewZeebeAdapter to reject conflicting environment")
	}
	if err := validateSDKEnv(config.Config{ZeebeAddress: "other:26500", ZeebePlaintext: false}); err == nil {
		t.Fatal("expected SDK secret variable to remain a conflict")
	}
}

func TestReadResourceFileSafety(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	regular := filepath.Join(dir, "order.bpmn")
	if err := os.WriteFile(regular, []byte("<definitions/>"), 0o600); err != nil {
		t.Fatal(err)
	}
	if data, err := readResourceFile(regular); err != nil || string(data) != "<definitions/>" {
		t.Fatalf("regular read = %q, %v", data, err)
	}
	symlink := filepath.Join(dir, "link.bpmn")
	if err := os.Symlink(regular, symlink); err != nil {
		t.Fatal(err)
	}
	if _, err := readResourceFile(symlink); err == nil {
		t.Fatal("expected symlink rejection")
	}
	directory := filepath.Join(dir, "dir.bpmn")
	if err := os.Mkdir(directory, 0o700); err != nil {
		t.Fatal(err)
	}
	if _, err := readResourceFile(directory); err == nil {
		t.Fatal("expected directory rejection")
	}
	tooLarge := filepath.Join(dir, "large.bpmn")
	f, err := os.Create(tooLarge)
	if err != nil {
		t.Fatal(err)
	}
	if err := f.Truncate(maxResourceFileBytes + 1); err != nil {
		f.Close()
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := readResourceFile(tooLarge); err == nil {
		t.Fatal("expected oversized file rejection")
	}
}
