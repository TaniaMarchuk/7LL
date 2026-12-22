package workflow_test

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"testing"
	"time"

	"github.com/example/camunda-order-automation/internal/domain"
	"github.com/example/camunda-order-automation/internal/workflow"
)

type fakeJobActions struct {
	completedVars map[string]any
	completedKey  int64
	failedKey     int64
	failedRetries int32
	failedMsg     string
	errorKey      int64
	errorCode     string
	completeErr   error
	throwErr      error
	failErr       error
}

func (a *fakeJobActions) Complete(_ context.Context, jobKey int64, vars map[string]any) error {
	a.completedKey = jobKey
	a.completedVars = vars
	return a.completeErr
}

func (a *fakeJobActions) Fail(_ context.Context, jobKey int64, retries int32, msg string) error {
	a.failedKey = jobKey
	a.failedRetries = retries
	a.failedMsg = msg
	return a.failErr
}

func (a *fakeJobActions) ThrowError(_ context.Context, jobKey int64, code string, _ string) error {
	a.errorKey = jobKey
	a.errorCode = code
	return a.throwErr
}

func newTestLogger() *slog.Logger {
	return slog.New(slog.NewTextHandler(io.Discard, nil))
}

func TestValidateOrderHandler(t *testing.T) {
	t.Parallel()
	handlers := workflow.NewHandlers(nil)

	cases := []struct {
		name       string
		vars       map[string]any
		wantValid  bool
		wantReason string
	}{
		{"valid order", map[string]any{"orderId": "ord-1", "amount": float64(250), "items": []any{"sku-1"}, "customerEmail": "buyer@example.com", "customerTier": "VIP", "currency": "USD"}, true, ""},
		{"normalizes email tier currency and items", map[string]any{"orderId": "ord-norm", "amount": float64(250), "items": []any{" sku-1 "}, "customerEmail": " Buyer@Example.com ", "customerTier": " gold ", "currency": " eur "}, true, ""},
		{"missing orderId", map[string]any{"amount": 10, "items": []string{"sku-1"}, "customerEmail": "buyer@example.com", "customerTier": "STANDARD", "currency": "USD"}, false, "invalid orderId"},
		{"missing customerEmail", map[string]any{"orderId": "ord-email", "amount": 10, "items": []string{"sku-1"}, "customerTier": "STANDARD", "currency": "USD"}, false, "invalid customerEmail"},
		{"missing customerTier", map[string]any{"orderId": "ord-tier", "amount": 10, "items": []string{"sku-1"}, "customerEmail": "buyer@example.com", "currency": "USD"}, false, "invalid customerTier"},
		{"missing currency", map[string]any{"orderId": "ord-currency", "amount": 10, "items": []string{"sku-1"}, "customerEmail": "buyer@example.com", "customerTier": "STANDARD"}, false, "invalid currency"},
		{"bad amount", map[string]any{"orderId": "ord-2", "amount": -5, "items": []any{"sku-1"}, "customerEmail": "buyer@example.com", "customerTier": "STANDARD", "currency": "USD"}, false, "amount must be positive and within limits"},
		{"empty items", map[string]any{"orderId": "ord-3", "amount": int64(50), "items": []any{"  "}, "customerEmail": "buyer@example.com", "customerTier": "STANDARD", "currency": "USD"}, false, "order must contain 1 to 100 valid items"},
		{"invalid tier", map[string]any{"orderId": "ord-4", "amount": 50, "items": []string{"s1"}, "customerEmail": "buyer@example.com", "customerTier": "BAD", "currency": "USD"}, false, "invalid customerTier"},
		{"invalid currency", map[string]any{"orderId": "ord-5", "amount": 50, "items": []string{"s1"}, "customerEmail": "buyer@example.com", "customerTier": "STANDARD", "currency": "123"}, false, "invalid currency"},
		{"unknown ISO currency", map[string]any{"orderId": "ord-6", "amount": 50, "items": []string{"s1"}, "customerEmail": "buyer@example.com", "customerTier": "STANDARD", "currency": "ABC"}, false, "invalid currency"},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			actions := &fakeJobActions{}
			handlers.ValidateOrder(context.Background(), actions, workflow.JobData{Key: 1, Type: domain.JobValidateOrder, Retries: 3, Variables: tc.vars})
			if actions.completedVars["isValid"] != tc.wantValid {
				t.Fatalf("got isValid=%v want %v (vars=%v)", actions.completedVars["isValid"], tc.wantValid, actions.completedVars)
			}
			if actions.completedVars["rejectionReason"] != tc.wantReason {
				t.Fatalf("got rejectionReason=%v want %q", actions.completedVars["rejectionReason"], tc.wantReason)
			}
		})
	}

	t.Run("normalized values are passed downstream", func(t *testing.T) {
		t.Parallel()
		actions := &fakeJobActions{}
		handlers.ValidateOrder(context.Background(), actions, workflow.JobData{
			Key:     8,
			Type:    domain.JobValidateOrder,
			Retries: 3,
			Variables: map[string]any{
				"orderId":       "ord-norm",
				"amount":        float64(250),
				"items":         []any{" sku-1 "},
				"customerEmail": " Buyer@Example.com ",
				"customerTier":  " gold ",
				"currency":      " eur ",
			},
		})
		if actions.completedVars["customerEmail"] != "buyer@example.com" || actions.completedVars["customerTier"] != "GOLD" || actions.completedVars["currency"] != "EUR" {
			t.Fatalf("unexpected normalized vars: %v", actions.completedVars)
		}
		if items, ok := actions.completedVars["items"].([]string); !ok || len(items) != 1 || items[0] != "sku-1" {
			t.Fatalf("unexpected normalized items: %#v", actions.completedVars["items"])
		}
	})

	t.Run("variable read error fails permanently with zero retries", func(t *testing.T) {
		t.Parallel()
		actions := &fakeJobActions{}
		handlers.ValidateOrder(context.Background(), actions, workflow.JobData{Key: 9, Type: domain.JobValidateOrder, Retries: 3, Err: errors.New("bad json")})
		if actions.failedKey != 9 || actions.failedRetries != 0 {
			t.Fatalf("expected permanent fail retries=0, got key=%d retries=%d", actions.failedKey, actions.failedRetries)
		}
	})
}

func TestChargePaymentHandler(t *testing.T) {
	t.Parallel()
	handlers := workflow.NewHandlers(newTestLogger())

	t.Run("uses pricing finalAmount including zero", func(t *testing.T) {
		t.Parallel()
		actions := &fakeJobActions{}
		handlers.ChargePayment(context.Background(), actions, workflow.JobData{
			Key:       10,
			Type:      domain.JobChargePayment,
			Retries:   3,
			Variables: map[string]any{"orderId": "ord-10", "amount": float64(1000), "pricing": map[string]any{"finalAmount": float64(0)}},
		})
		if actions.completedVars["chargedAmount"] != float64(0) {
			t.Fatalf("expected chargedAmount 0, got %v", actions.completedVars["chargedAmount"])
		}
	})

	t.Run("missing or invalid pricing fails closed", func(t *testing.T) {
		t.Parallel()
		for _, vars := range []map[string]any{
			{"orderId": "missing", "amount": float64(300)},
			{"orderId": "null-pricing", "amount": float64(300), "pricing": nil},
			{"orderId": "wrong-type", "amount": float64(300), "pricing": "300"},
			{"orderId": "missing-final", "amount": float64(300), "pricing": map[string]any{}},
			{"orderId": "string-final", "amount": float64(300), "pricing": map[string]any{"finalAmount": "300"}},
		} {
			actions := &fakeJobActions{}
			handlers.ChargePayment(context.Background(), actions, workflow.JobData{Key: 11, Type: domain.JobChargePayment, Retries: 3, Variables: vars})
			if actions.errorCode != domain.ErrCodePaymentFailed {
				t.Fatalf("expected PAYMENT_FAILED for %v, got errorCode=%q completed=%v", vars, actions.errorCode, actions.completedVars)
			}
		}
	})

	t.Run("throws BPMN error for negative, simulator, and over-limit", func(t *testing.T) {
		t.Parallel()
		for _, vars := range []map[string]any{
			{"orderId": "a", "pricing": map[string]any{"finalAmount": float64(-10)}},
			{"orderId": "b", "simulatePaymentErr": true, "pricing": map[string]any{"finalAmount": float64(50)}},
			{"orderId": "c", "pricing": map[string]any{"finalAmount": float64(100000)}},
		} {
			actions := &fakeJobActions{}
			handlers.ChargePayment(context.Background(), actions, workflow.JobData{Key: 12, Type: domain.JobChargePayment, Retries: 3, Variables: vars})
			if actions.errorCode != domain.ErrCodePaymentFailed {
				t.Fatalf("expected PAYMENT_FAILED for %v, got %q", vars, actions.errorCode)
			}
		}
	})

	t.Run("throw error failure falls back to fail", func(t *testing.T) {
		t.Parallel()
		actions := &fakeJobActions{throwErr: errors.New("rpc fail")}
		handlers.ChargePayment(context.Background(), actions, workflow.JobData{
			Key:       13,
			Type:      domain.JobChargePayment,
			Retries:   1,
			Variables: map[string]any{"orderId": "d", "simulatePaymentErr": true, "pricing": map[string]any{"finalAmount": float64(100)}},
		})
		if actions.failedKey != 13 || actions.failedRetries != 0 {
			t.Fatalf("expected fallback fail retries=0, got key=%d retries=%d", actions.failedKey, actions.failedRetries)
		}
	})

	t.Run("job.Err fails permanently", func(t *testing.T) {
		t.Parallel()
		actions := &fakeJobActions{}
		handlers.ChargePayment(context.Background(), actions, workflow.JobData{Key: 14, Err: errors.New("decode err")})
		if actions.failedKey != 14 || actions.failedRetries != 0 {
			t.Fatalf("expected permanent fail, got key=%d retries=%d", actions.failedKey, actions.failedRetries)
		}
	})
}

func TestFulfillmentAndNotificationHandlers(t *testing.T) {
	t.Parallel()
	fixed := time.Date(2026, 12, 22, 12, 0, 0, 0, time.UTC)
	handlers := workflow.NewHandlers(newTestLogger()).WithClock(func() time.Time { return fixed }).WithClock(nil)

	tests := []struct {
		name    string
		fn      func(context.Context, workflow.JobActions, workflow.JobData)
		jobType string
		wantKey string
	}{
		{"reserve inventory", handlers.ReserveInventory, domain.JobReserveInventory, "inventoryReserved"},
		{"generate invoice", handlers.GenerateInvoice, domain.JobGenerateInvoice, "invoiceId"},
		{"ship order", handlers.ShipOrder, domain.JobShipOrder, "trackingNumber"},
		{"notify email", handlers.NotifyEmail, domain.JobNotifyEmail, "emailSent"},
		{"notify sms", handlers.NotifySMS, domain.JobNotifySMS, "smsSent"},
		{"audit order", handlers.AuditOrder, domain.JobAuditOrder, "auditedAt"},
		{"notify rejection", handlers.NotifyRejection, domain.JobNotifyRejection, "rejectionNotified"},
		{"send approval reminder", handlers.SendApprovalReminder, domain.JobSendApprovalReminder, "reminderSent"},
		{"record payment failure", handlers.RecordPaymentFailure, domain.JobRecordPaymentFailure, "paymentFailureRecorded"},
		{"refund payment", handlers.RefundPayment, domain.JobRefundPayment, "paymentRefunded"},
	}

	for i, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			actions := &fakeJobActions{}
			key := int64(20 + i)
			tc.fn(context.Background(), actions, workflow.JobData{Key: key, Type: tc.jobType, Retries: 3, Variables: map[string]any{"orderId": "ord-99"}})
			if actions.completedKey != key {
				t.Fatalf("expected completed key %d, got %d", key, actions.completedKey)
			}
			if _, ok := actions.completedVars[tc.wantKey]; !ok {
				t.Fatalf("expected variable %q in %v", tc.wantKey, actions.completedVars)
			}
			if tc.jobType == domain.JobAuditOrder && actions.completedVars["auditedAt"] != "2026-12-22T12:00:00Z" {
				t.Errorf("unexpected auditedAt: %v", actions.completedVars["auditedAt"])
			}
		})
	}

	t.Run("simpleComplete handles job.Err permanently", func(t *testing.T) {
		t.Parallel()
		actions := &fakeJobActions{}
		handlers.AuditOrder(context.Background(), actions, workflow.JobData{Key: 78, Type: domain.JobAuditOrder, Retries: 2, Err: errors.New("bad")})
		if actions.failedKey != 78 || actions.failedRetries != 0 {
			t.Fatalf("expected permanent fail, got key=%d retries=%d", actions.failedKey, actions.failedRetries)
		}
	})

	t.Run("complete error falls back to fail even if ctx expired", func(t *testing.T) {
		t.Parallel()
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		actions := &fakeJobActions{completeErr: errors.New("canceled"), failErr: errors.New("also failed")}
		handlers.AuditOrder(ctx, actions, workflow.JobData{Key: 79, Type: domain.JobAuditOrder, Retries: 0, Variables: map[string]any{"orderId": "o"}})
		if actions.failedKey != 79 || actions.failedRetries != 0 {
			t.Fatalf("expected fail key=79 retries=0, got key=%d retries=%d", actions.failedKey, actions.failedRetries)
		}
	})
}

func TestHandlerRegistryMatchesDomainExactly(t *testing.T) {
	t.Parallel()
	registry := workflow.NewHandlers(newTestLogger()).Registry()
	all := domain.AllJobTypes()
	if len(registry) != len(all) {
		t.Fatalf("registry has %d handlers, domain has %d job types", len(registry), len(all))
	}
	for _, jt := range all {
		if _, ok := registry[jt]; !ok {
			t.Errorf("missing handler for %q", jt)
		}
	}
}
