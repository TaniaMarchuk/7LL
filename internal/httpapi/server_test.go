package httpapi_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/example/camunda-order-automation/internal/domain"
	"github.com/example/camunda-order-automation/internal/httpapi"
)

const testAPIKey = "test-api-key-1234567890"

type fakeEngine struct {
	mu        sync.Mutex
	readyErr  error
	startRes  domain.StartProcessResult
	startErr  error
	pubErr    error
	lastStart map[string]any
	lastMsgID string
	lastMsg   string
	lastKey   string
	starts    int32
	started   chan struct{}
	release   chan struct{}
	startOnce sync.Once
}

func (f *fakeEngine) CheckReady(_ context.Context) error { return f.readyErr }

func (f *fakeEngine) StartProcess(_ context.Context, _ string, vars map[string]any) (domain.StartProcessResult, error) {
	atomic.AddInt32(&f.starts, 1)
	if f.started != nil {
		f.startOnce.Do(func() { close(f.started) })
		<-f.release
	}
	f.mu.Lock()
	f.lastStart = vars
	f.mu.Unlock()
	return f.startRes, f.startErr
}

func (f *fakeEngine) PublishMessage(_ context.Context, msgID, msgName, correlationKey string, _ map[string]any) error {
	f.mu.Lock()
	f.lastMsgID = msgID
	f.lastMsg = msgName
	f.lastKey = correlationKey
	f.mu.Unlock()
	return f.pubErr
}

func newTestServer(t *testing.T, engine *fakeEngine, opts httpapi.Options) http.Handler {
	t.Helper()
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	if opts.Timeout == 0 {
		opts.Timeout = 5 * time.Second
	}
	if opts.APIKey == "" {
		opts.APIKey = testAPIKey
	}
	h, err := httpapi.NewServer(engine, logger, opts)
	if err != nil {
		t.Fatalf("NewServer: %v", err)
	}
	return h
}

func apiRequest(method, target, body string) *http.Request {
	req := httptest.NewRequest(method, target, bytes.NewBufferString(body))
	req.Header.Set("X-API-Key", testAPIKey)
	return req
}

func TestNewServerValidation(t *testing.T) {
	t.Parallel()
	if _, err := httpapi.NewServer(nil, nil, httpapi.Options{}); err == nil {
		t.Fatal("expected error for nil engine")
	}
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	for name, opts := range map[string]httpapi.Options{
		"missing key":         {},
		"short key":           {APIKey: "short"},
		"long key":            {APIKey: strings.Repeat("a", 257)},
		"whitespace key":      {APIKey: "0123456789abc def"},
		"whitespace-only key": {APIKey: "   "},
	} {
		if _, err := httpapi.NewServer(&fakeEngine{}, logger, opts); err == nil {
			t.Errorf("%s: expected validation error", name)
		}
	}
}

func TestHealthReadyAndSecurityHeaders(t *testing.T) {
	t.Parallel()

	srv := newTestServer(t, &fakeEngine{}, httpapi.Options{})
	rec := httptest.NewRecorder()
	srv.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/healthz", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d", rec.Code)
	}
	if rec.Header().Get("X-Content-Type-Options") != "nosniff" {
		t.Error("missing X-Content-Type-Options header")
	}
	if rec.Header().Get("X-Frame-Options") != "DENY" {
		t.Error("missing X-Frame-Options header")
	}
	if rec.Header().Get("Cache-Control") != "no-store" {
		t.Error("missing Cache-Control header")
	}

	rec = httptest.NewRecorder()
	srv.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/readyz", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d", rec.Code)
	}

	unready := newTestServer(t, &fakeEngine{readyErr: errors.New("down")}, httpapi.Options{})
	rec = httptest.NewRecorder()
	unready.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/readyz", nil))
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("expected 503, got %d", rec.Code)
	}
}

func TestCreateOrderEndpoint(t *testing.T) {
	t.Parallel()

	validBody := `{"orderId":"ord-123","customerEmail":"buyer@example.com","customerTier":"VIP","amount":1500,"currency":"USD","items":["sku-1"],"notifyByEmail":true,"notifyBySMS":true,"simulatePaymentErr":true}`

	t.Run("strips simulatePaymentErr when disabled", func(t *testing.T) {
		t.Parallel()
		engine := &fakeEngine{startRes: domain.StartProcessResult{ProcessInstanceKey: 12345, BPMNProcessID: domain.ProcessOrderProcessing, Version: 1}}
		srv := newTestServer(t, engine, httpapi.Options{AllowPaymentSimulation: false})

		req := apiRequest(http.MethodPost, "/api/v1/orders", validBody)
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		srv.ServeHTTP(rec, req)

		if rec.Code != http.StatusAccepted {
			t.Fatalf("expected 202, got %d: %s", rec.Code, rec.Body.String())
		}
		engine.mu.Lock()
		sim := engine.lastStart["simulatePaymentErr"]
		email := engine.lastStart["customerEmail"]
		engine.mu.Unlock()
		if sim != false {
			t.Errorf("expected simulatePaymentErr stripped to false, got %v", sim)
		}
		if email != "buyer@example.com" {
			t.Errorf("expected normalized email, got %v", email)
		}
		var env struct {
			Success bool                      `json:"success"`
			Data    domain.StartProcessResult `json:"data"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &env); err != nil || !env.Success || env.Data.ProcessInstanceKey != 12345 {
			t.Fatalf("unexpected envelope: %+v err=%v", env, err)
		}
	})

	t.Run("enforces required API key", func(t *testing.T) {
		t.Parallel()
		engine := &fakeEngine{}
		srv := newTestServer(t, engine, httpapi.Options{})

		req := httptest.NewRequest(http.MethodPost, "/api/v1/orders", bytes.NewBufferString(validBody))
		rec := httptest.NewRecorder()
		srv.ServeHTTP(rec, req)
		if rec.Code != http.StatusUnauthorized {
			t.Fatalf("expected 401 without key, got %d", rec.Code)
		}

		req = httptest.NewRequest(http.MethodPost, "/api/v1/orders", bytes.NewBufferString(validBody))
		req.Header.Set("X-API-Key", "wrong-api-key-1234567890")
		rec = httptest.NewRecorder()
		srv.ServeHTTP(rec, req)
		if rec.Code != http.StatusUnauthorized {
			t.Fatalf("expected 401 with wrong key, got %d", rec.Code)
		}

		req = apiRequest(http.MethodPost, "/api/v1/orders", validBody)
		rec = httptest.NewRecorder()
		srv.ServeHTTP(rec, req)
		if rec.Code != http.StatusAccepted {
			t.Fatalf("expected 202 with valid key, got %d", rec.Code)
		}
	})

	t.Run("idempotent retries and conflicting payload", func(t *testing.T) {
		t.Parallel()
		engine := &fakeEngine{startRes: domain.StartProcessResult{ProcessInstanceKey: 77}}
		srv := newTestServer(t, engine, httpapi.Options{})

		rec := httptest.NewRecorder()
		srv.ServeHTTP(rec, apiRequest(http.MethodPost, "/api/v1/orders", validBody))
		if rec.Code != http.StatusAccepted {
			t.Fatalf("first create: expected 202, got %d: %s", rec.Code, rec.Body.String())
		}

		rec = httptest.NewRecorder()
		srv.ServeHTTP(rec, apiRequest(http.MethodPost, "/api/v1/orders", validBody))
		if rec.Code != http.StatusOK {
			t.Fatalf("replay: expected 200, got %d: %s", rec.Code, rec.Body.String())
		}
		if rec.Header().Get("Idempotency-Replayed") != "true" {
			t.Error("missing Idempotency-Replayed header")
		}
		if got := atomic.LoadInt32(&engine.starts); got != 1 {
			t.Fatalf("expected one engine start, got %d", got)
		}

		conflictBody := strings.Replace(validBody, `"amount":1500`, `"amount":1600`, 1)
		rec = httptest.NewRecorder()
		srv.ServeHTTP(rec, apiRequest(http.MethodPost, "/api/v1/orders", conflictBody))
		if rec.Code != http.StatusConflict {
			t.Fatalf("conflict: expected 409, got %d: %s", rec.Code, rec.Body.String())
		}
		if got := atomic.LoadInt32(&engine.starts); got != 1 {
			t.Fatalf("conflicting payload must not start a second process, got %d", got)
		}
	})

	t.Run("retries after engine failure", func(t *testing.T) {
		t.Parallel()
		engine := &fakeEngine{startErr: errors.New("unavailable")}
		srv := newTestServer(t, engine, httpapi.Options{})

		rec := httptest.NewRecorder()
		srv.ServeHTTP(rec, apiRequest(http.MethodPost, "/api/v1/orders", validBody))
		if rec.Code != http.StatusBadGateway {
			t.Fatalf("expected 502, got %d", rec.Code)
		}
		engine.mu.Lock()
		engine.startErr = nil
		engine.startRes = domain.StartProcessResult{ProcessInstanceKey: 88}
		engine.mu.Unlock()
		rec = httptest.NewRecorder()
		srv.ServeHTTP(rec, apiRequest(http.MethodPost, "/api/v1/orders", validBody))
		if rec.Code != http.StatusAccepted {
			t.Fatalf("expected retry to succeed with 202, got %d: %s", rec.Code, rec.Body.String())
		}
		if got := atomic.LoadInt32(&engine.starts); got != 2 {
			t.Fatalf("expected two engine attempts, got %d", got)
		}
	})

	t.Run("concurrent duplicate creates one process", func(t *testing.T) {
		t.Parallel()
		engine := &fakeEngine{
			startRes: domain.StartProcessResult{ProcessInstanceKey: 99},
			started:  make(chan struct{}),
			release:  make(chan struct{}),
		}
		srv := newTestServer(t, engine, httpapi.Options{})

		results := make(chan int, 8)
		var wg sync.WaitGroup
		wg.Add(1)
		go func() {
			defer wg.Done()
			rec := httptest.NewRecorder()
			srv.ServeHTTP(rec, apiRequest(http.MethodPost, "/api/v1/orders", validBody))
			results <- rec.Code
		}()
		<-engine.started
		for i := 0; i < 4; i++ {
			wg.Add(1)
			go func() {
				defer wg.Done()
				rec := httptest.NewRecorder()
				srv.ServeHTTP(rec, apiRequest(http.MethodPost, "/api/v1/orders", validBody))
				results <- rec.Code
			}()
		}
		time.Sleep(20 * time.Millisecond)
		close(engine.release)
		wg.Wait()
		close(results)
		counts := map[int]int{}
		for code := range results {
			counts[code]++
		}
		if counts[http.StatusAccepted] != 1 || counts[http.StatusOK] != 4 {
			t.Fatalf("expected 1x202 and 4x200, got %v", counts)
		}
		if got := atomic.LoadInt32(&engine.starts); got != 1 {
			t.Fatalf("expected one engine start, got %d", got)
		}
	})

	t.Run("enforces configured rate limit", func(t *testing.T) {
		t.Parallel()
		srv := newTestServer(t, &fakeEngine{}, httpapi.Options{RateLimitPerMinute: 2})
		for i := 1; i <= 3; i++ {
			body := fmt.Sprintf(`{"orderId":"ord-limit-%d","customerEmail":"a@b.com","customerTier":"STANDARD","amount":50,"currency":"USD","items":["s1"]}`, i)
			rec := httptest.NewRecorder()
			srv.ServeHTTP(rec, apiRequest(http.MethodPost, "/api/v1/orders", body))
			want := http.StatusAccepted
			if i == 3 {
				want = http.StatusTooManyRequests
			}
			if rec.Code != want {
				t.Fatalf("request %d: expected %d, got %d: %s", i, want, rec.Code, rec.Body.String())
			}
			if i == 3 && rec.Header().Get("Retry-After") == "" {
				t.Error("missing Retry-After header on 429")
			}
		}
		rec := httptest.NewRecorder()
		srv.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/healthz", nil))
		if rec.Code != http.StatusOK {
			t.Fatalf("health endpoint must not be rate limited, got %d", rec.Code)
		}
	})

	t.Run("rejects bad content type, oversized body, unknown field, trailing json", func(t *testing.T) {
		t.Parallel()
		srv := newTestServer(t, &fakeEngine{}, httpapi.Options{})

		req := apiRequest(http.MethodPost, "/api/v1/orders", validBody)
		req.Header.Set("Content-Type", "text/plain")
		rec := httptest.NewRecorder()
		srv.ServeHTTP(rec, req)
		if rec.Code != http.StatusUnsupportedMediaType {
			t.Errorf("expected 415, got %d", rec.Code)
		}

		big := `{"orderId":"` + strings.Repeat("a", 70000) + `"}`
		rec = httptest.NewRecorder()
		srv.ServeHTTP(rec, apiRequest(http.MethodPost, "/api/v1/orders", big))
		if rec.Code != http.StatusRequestEntityTooLarge {
			t.Errorf("expected 413, got %d", rec.Code)
		}

		rec = httptest.NewRecorder()
		srv.ServeHTTP(rec, apiRequest(http.MethodPost, "/api/v1/orders", `{"unknown":1}`))
		if rec.Code != http.StatusBadRequest {
			t.Errorf("expected 400 for unknown field, got %d", rec.Code)
		}

		rec = httptest.NewRecorder()
		srv.ServeHTTP(rec, apiRequest(http.MethodPost, "/api/v1/orders", `{}{}`))
		if rec.Code != http.StatusBadRequest {
			t.Errorf("expected 400 for trailing JSON, got %d", rec.Code)
		}
	})

	t.Run("maps deadline exceeded to 504 and other errors to 502", func(t *testing.T) {
		t.Parallel()
		body := `{"orderId":"ord-1","customerEmail":"a@b.com","customerTier":"STANDARD","amount":50,"currency":"USD","items":["s1"]}`

		srv504 := newTestServer(t, &fakeEngine{startErr: context.DeadlineExceeded}, httpapi.Options{})
		rec := httptest.NewRecorder()
		srv504.ServeHTTP(rec, apiRequest(http.MethodPost, "/api/v1/orders", body))
		if rec.Code != http.StatusGatewayTimeout {
			t.Errorf("expected 504, got %d", rec.Code)
		}

		srv502 := newTestServer(t, &fakeEngine{startErr: errors.New("rpc error")}, httpapi.Options{})
		rec = httptest.NewRecorder()
		srv502.ServeHTTP(rec, apiRequest(http.MethodPost, "/api/v1/orders", body))
		if rec.Code != http.StatusBadGateway {
			t.Errorf("expected 502, got %d", rec.Code)
		}
	})
}

func TestPaymentConfirmationEndpoint(t *testing.T) {
	t.Parallel()

	t.Run("requires API key", func(t *testing.T) {
		t.Parallel()
		srv := newTestServer(t, &fakeEngine{}, httpapi.Options{})
		rec := httptest.NewRecorder()
		srv.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/v1/orders/ord-55/payment-confirmation", bytes.NewBufferString(`{"transactionId":"tx-99","status":"CONFIRMED"}`)))
		if rec.Code != http.StatusUnauthorized {
			t.Fatalf("expected 401, got %d", rec.Code)
		}
	})

	t.Run("publishes correlated message with buffered semantics", func(t *testing.T) {
		t.Parallel()
		engine := &fakeEngine{}
		srv := newTestServer(t, engine, httpapi.Options{})

		rec := httptest.NewRecorder()
		srv.ServeHTTP(rec, apiRequest(http.MethodPost, "/api/v1/orders/ord-55/payment-confirmation", `{"transactionId":"tx-99","status":"CONFIRMED"}`))

		if rec.Code != http.StatusAccepted {
			t.Fatalf("expected 202, got %d: %s", rec.Code, rec.Body.String())
		}
		engine.mu.Lock()
		msgID, msg, key := engine.lastMsgID, engine.lastMsg, engine.lastKey
		engine.mu.Unlock()
		if msgID != "ord-55:tx-99" || msg != domain.MessagePaymentConfirmed || key != "ord-55" {
			t.Fatalf("unexpected publish args: id=%q msg=%q key=%q", msgID, msg, key)
		}
		var env struct {
			Success bool              `json:"success"`
			Data    map[string]string `json:"data"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &env); err != nil || !env.Success {
			t.Fatalf("unexpected envelope: %+v err=%v", env, err)
		}
		if env.Data["delivery"] != "buffered" || env.Data["messageId"] != "ord-55:tx-99" {
			t.Fatalf("unexpected response data: %v", env.Data)
		}
	})

	t.Run("returns 202 for buffered message even without an active catch", func(t *testing.T) {
		t.Parallel()
		engine := &fakeEngine{}
		srv := newTestServer(t, engine, httpapi.Options{})
		rec := httptest.NewRecorder()
		srv.ServeHTTP(rec, apiRequest(http.MethodPost, "/api/v1/orders/ord-unknown/payment-confirmation", `{"transactionId":"tx-1","status":"CONFIRMED"}`))
		if rec.Code != http.StatusAccepted {
			t.Fatalf("expected 202 for accepted buffered publish, got %d", rec.Code)
		}
	})

	t.Run("rejects invalid orderId or non-confirmed status", func(t *testing.T) {
		t.Parallel()
		srv := newTestServer(t, &fakeEngine{}, httpapi.Options{})

		rec := httptest.NewRecorder()
		srv.ServeHTTP(rec, apiRequest(http.MethodPost, "/api/v1/orders/%20/payment-confirmation", `{"transactionId":"tx-1","status":"CONFIRMED"}`))
		if rec.Code != http.StatusBadRequest {
			t.Errorf("expected 400 for whitespace orderId, got %d", rec.Code)
		}

		rec = httptest.NewRecorder()
		srv.ServeHTTP(rec, apiRequest(http.MethodPost, "/api/v1/orders/ord-55/payment-confirmation", `{"transactionId":"tx-1","status":"DECLINED"}`))
		if rec.Code != http.StatusBadRequest {
			t.Errorf("expected 400 for DECLINED status, got %d", rec.Code)
		}
	})

	t.Run("returns 502 on publish failure", func(t *testing.T) {
		t.Parallel()
		srv := newTestServer(t, &fakeEngine{pubErr: errors.New("broker down")}, httpapi.Options{})
		rec := httptest.NewRecorder()
		srv.ServeHTTP(rec, apiRequest(http.MethodPost, "/api/v1/orders/ord-55/payment-confirmation", `{"transactionId":"tx-99","status":"CONFIRMED"}`))
		if rec.Code != http.StatusBadGateway {
			t.Fatalf("expected 502, got %d", rec.Code)
		}
	})
}
