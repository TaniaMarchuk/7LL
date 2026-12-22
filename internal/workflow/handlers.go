package workflow

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"strings"
	"time"

	"github.com/example/camunda-order-automation/internal/domain"
)

const failCommandTimeout = 5 * time.Second

// Handlers implements all Zeebe job worker handlers for the order-processing BPMN.
type Handlers struct {
	logger *slog.Logger
	now    func() time.Time
}

// NewHandlers constructs a Handlers instance with the given logger.
func NewHandlers(logger *slog.Logger) *Handlers {
	if logger == nil {
		logger = slog.Default()
	}
	return &Handlers{
		logger: logger,
		now:    func() time.Time { return time.Now().UTC() },
	}
}

// WithClock returns a copy of Handlers using the provided clock function.
func (h *Handlers) WithClock(now func() time.Time) *Handlers {
	if now == nil {
		return h
	}
	return &Handlers{logger: h.logger, now: now}
}

// Registry returns a map from every BPMN job type to its handler function.
func (h *Handlers) Registry() map[string]HandlerFunc {
	return map[string]HandlerFunc{
		domain.JobValidateOrder:        h.ValidateOrder,
		domain.JobNotifyRejection:      h.NotifyRejection,
		domain.JobSendApprovalReminder: h.SendApprovalReminder,
		domain.JobChargePayment:        h.ChargePayment,
		domain.JobRecordPaymentFailure: h.RecordPaymentFailure,
		domain.JobRefundPayment:        h.RefundPayment,
		domain.JobReserveInventory:     h.ReserveInventory,
		domain.JobGenerateInvoice:      h.GenerateInvoice,
		domain.JobShipOrder:            h.ShipOrder,
		domain.JobNotifyEmail:          h.NotifyEmail,
		domain.JobNotifySMS:            h.NotifySMS,
		domain.JobAuditOrder:           h.AuditOrder,
	}
}

// ValidateOrder checks and normalizes order fields before entering the discount and pricing steps.
func (h *Handlers) ValidateOrder(ctx context.Context, actions JobActions, job JobData) {
	if job.Err != nil {
		h.failPermanent(actions, job, "invalid job variables payload")
		return
	}

	orderID := stringVar(job.Variables, "orderId")
	amount := floatVar(job.Variables, "amount")
	email, emailErr := domain.NormalizeEmail(stringVar(job.Variables, "customerEmail"))
	tier, tierErr := domain.NormalizeTier(stringVar(job.Variables, "customerTier"))
	currency, currencyErr := domain.NormalizeCurrency(stringVar(job.Variables, "currency"))
	items, itemsErr := stringListVar(job.Variables, "items")

	reason := ""
	switch {
	case domain.ValidateID("orderId", orderID) != nil:
		reason = "invalid orderId"
	case emailErr != nil:
		reason = "invalid customerEmail"
	case tierErr != nil:
		reason = "invalid customerTier"
	case currencyErr != nil:
		reason = "invalid currency"
	case math.IsNaN(amount) || math.IsInf(amount, 0) || amount <= 0 || amount > domain.MaxOrderAmount:
		reason = "amount must be positive and within limits"
	case itemsErr != nil || domain.ValidateItems(items) != nil:
		reason = "order must contain 1 to 100 valid items"
	}

	isValid := reason == ""
	h.logger.Info("validated order", "jobKey", job.Key, "orderId", orderID, "isValid", isValid, "reason", reason)

	result := map[string]any{
		"isValid":         isValid,
		"rejectionReason": reason,
	}
	if isValid {
		result["orderId"] = orderID
		result["customerEmail"] = email
		result["customerTier"] = tier
		result["currency"] = currency
		result["items"] = items
	}
	h.completeJob(ctx, actions, job, result)
}

// ChargePayment authorizes payment or throws PAYMENT_FAILED to trigger the boundary error event.
func (h *Handlers) ChargePayment(ctx context.Context, actions JobActions, job JobData) {
	if job.Err != nil {
		h.failPermanent(actions, job, "invalid job variables payload")
		return
	}

	orderID := stringVar(job.Variables, "orderId")
	amount, err := finalAmountVar(job.Variables)
	if err != nil {
		h.throwBPMNError(ctx, actions, job, domain.ErrCodePaymentFailed, "missing or invalid pricing finalAmount")
		return
	}

	if math.IsNaN(amount) || math.IsInf(amount, 0) || amount < 0 {
		h.throwBPMNError(ctx, actions, job, domain.ErrCodePaymentFailed, "invalid charge amount")
		return
	}
	if boolVar(job.Variables, "simulatePaymentErr") {
		h.throwBPMNError(ctx, actions, job, domain.ErrCodePaymentFailed, "payment declined by simulator")
		return
	}
	if amount > domain.MaxPaymentAmount {
		h.throwBPMNError(ctx, actions, job, domain.ErrCodePaymentFailed,
			fmt.Sprintf("amount %.2f exceeds limit %.2f", amount, domain.MaxPaymentAmount))
		return
	}

	h.logger.Info("payment authorized", "jobKey", job.Key, "orderId", orderID, "chargedAmount", amount)
	h.completeJob(ctx, actions, job, map[string]any{
		"paymentStatus": "AUTHORIZED",
		"chargedAmount": amount,
	})
}

// ReserveInventory reserves items as part of the parallel fulfillment fork.
func (h *Handlers) ReserveInventory(ctx context.Context, actions JobActions, job JobData) {
	h.simpleComplete(ctx, actions, job, "inventory reserved", func(vars map[string]any) map[string]any {
		return map[string]any{
			"inventoryReserved": true,
			"reservationId":     fmt.Sprintf("res-%s", stringVar(vars, "orderId")),
		}
	})
}

// GenerateInvoice creates an invoice in parallel with inventory reservation.
func (h *Handlers) GenerateInvoice(ctx context.Context, actions JobActions, job JobData) {
	h.simpleComplete(ctx, actions, job, "invoice generated", func(vars map[string]any) map[string]any {
		return map[string]any{
			"invoiceId": fmt.Sprintf("inv-%s", stringVar(vars, "orderId")),
		}
	})
}

// ShipOrder dispatches the order once both parallel branches finish.
func (h *Handlers) ShipOrder(ctx context.Context, actions JobActions, job JobData) {
	h.simpleComplete(ctx, actions, job, "order shipped", func(vars map[string]any) map[string]any {
		return map[string]any{
			"orderShipped":   true,
			"trackingNumber": fmt.Sprintf("trk-%s", stringVar(vars, "orderId")),
		}
	})
}

// NotifyEmail sends order completion email on the inclusive gateway branch.
func (h *Handlers) NotifyEmail(ctx context.Context, actions JobActions, job JobData) {
	h.simpleComplete(ctx, actions, job, "email notification sent", func(_ map[string]any) map[string]any {
		return map[string]any{"emailSent": true}
	})
}

// NotifySMS sends order completion SMS on the inclusive gateway branch.
func (h *Handlers) NotifySMS(ctx context.Context, actions JobActions, job JobData) {
	h.simpleComplete(ctx, actions, job, "sms notification sent", func(_ map[string]any) map[string]any {
		return map[string]any{"smsSent": true}
	})
}

// AuditOrder records a completion audit entry on the always-active inclusive branch.
func (h *Handlers) AuditOrder(ctx context.Context, actions JobActions, job JobData) {
	h.simpleComplete(ctx, actions, job, "order audited", func(_ map[string]any) map[string]any {
		return map[string]any{
			"audited":   true,
			"auditedAt": h.now().UTC().Format(time.RFC3339),
		}
	})
}

// NotifyRejection handles the Message End Event for rejected orders.
func (h *Handlers) NotifyRejection(ctx context.Context, actions JobActions, job JobData) {
	h.simpleComplete(ctx, actions, job, "rejection notification sent", func(_ map[string]any) map[string]any {
		return map[string]any{"rejectionNotified": true}
	})
}

// SendApprovalReminder handles the non-interrupting boundary timer on manager-approval.
func (h *Handlers) SendApprovalReminder(ctx context.Context, actions JobActions, job JobData) {
	h.simpleComplete(ctx, actions, job, "approval reminder sent", func(_ map[string]any) map[string]any {
		return map[string]any{"reminderSent": true}
	})
}

// RecordPaymentFailure handles the interrupting PAYMENT_FAILED boundary error event.
func (h *Handlers) RecordPaymentFailure(ctx context.Context, actions JobActions, job JobData) {
	h.simpleComplete(ctx, actions, job, "payment failure recorded", func(_ map[string]any) map[string]any {
		return map[string]any{"paymentFailureRecorded": true}
	})
}

// RefundPayment compensates payment when the event-based gateway timer fires or confirmation is rejected.
func (h *Handlers) RefundPayment(ctx context.Context, actions JobActions, job JobData) {
	h.simpleComplete(ctx, actions, job, "payment refunded", func(_ map[string]any) map[string]any {
		return map[string]any{"paymentRefunded": true}
	})
}

func (h *Handlers) simpleComplete(
	ctx context.Context,
	actions JobActions,
	job JobData,
	logMsg string,
	buildVars func(map[string]any) map[string]any,
) {
	if job.Err != nil {
		h.failPermanent(actions, job, "invalid job variables payload")
		return
	}
	orderID := stringVar(job.Variables, "orderId")
	h.logger.Info(logMsg, "jobKey", job.Key, "jobType", job.Type, "orderId", orderID)
	h.completeJob(ctx, actions, job, buildVars(job.Variables))
}

func (h *Handlers) completeJob(ctx context.Context, actions JobActions, job JobData, vars map[string]any) {
	if err := actions.Complete(ctx, job.Key, vars); err != nil {
		h.logger.Error("complete job failed", "jobKey", job.Key, "jobType", job.Type, "err", err)
		h.failRetryable(actions, job, "failed to complete job")
	}
}

func (h *Handlers) failRetryable(actions JobActions, job JobData, msg string) {
	retries := job.Retries - 1
	if retries < 0 {
		retries = 0
	}
	h.sendFail(actions, job, retries, msg)
}

func (h *Handlers) failPermanent(actions JobActions, job JobData, msg string) {
	h.sendFail(actions, job, 0, msg)
}

func (h *Handlers) sendFail(actions JobActions, job JobData, retries int32, msg string) {
	// Use a short independent context so an expired handler ctx does not strand the job.
	failCtx, cancel := context.WithTimeout(context.Background(), failCommandTimeout)
	defer cancel()

	if err := actions.Fail(failCtx, job.Key, retries, msg); err != nil {
		h.logger.Error("fail job command failed", "jobKey", job.Key, "jobType", job.Type, "err", err)
	}
}

func (h *Handlers) throwBPMNError(ctx context.Context, actions JobActions, job JobData, code, msg string) {
	h.logger.Warn("throwing BPMN error", "jobKey", job.Key, "jobType", job.Type, "errorCode", code, "reason", msg)
	if err := actions.ThrowError(ctx, job.Key, code, msg); err != nil {
		h.logger.Error("throw BPMN error command failed", "jobKey", job.Key, "jobType", job.Type, "err", err)
		h.failRetryable(actions, job, "failed to throw BPMN error")
	}
}

func hasKey(vars map[string]any, key string) bool {
	if vars == nil {
		return false
	}
	_, ok := vars[key]
	return ok
}

func stringVar(vars map[string]any, key string) string {
	val, ok := vars[key]
	if !ok {
		return ""
	}
	s, ok := val.(string)
	if !ok {
		return ""
	}
	return strings.TrimSpace(s)
}

func floatVar(vars map[string]any, key string) float64 {
	val, ok := vars[key]
	if !ok {
		return 0
	}
	n, _ := toFloat64(val)
	return n
}

func toFloat64(val any) (float64, bool) {
	switch n := val.(type) {
	case float64:
		return n, true
	case float32:
		return float64(n), true
	case int:
		return float64(n), true
	case int64:
		return float64(n), true
	case int32:
		return float64(n), true
	case json.Number:
		f, err := n.Float64()
		return f, err == nil
	default:
		return 0, false
	}
}

func boolVar(vars map[string]any, key string) bool {
	val, ok := vars[key]
	if !ok {
		return false
	}
	b, ok := val.(bool)
	return ok && b
}

func stringListVar(vars map[string]any, key string) ([]string, error) {
	val, ok := vars[key]
	if !ok {
		return nil, errors.New("missing items")
	}
	out := make([]string, 0)
	switch list := val.(type) {
	case []any:
		for _, elem := range list {
			str, ok := elem.(string)
			if !ok {
				return nil, errors.New("item is not a string")
			}
			out = append(out, strings.TrimSpace(str))
		}
	case []string:
		for _, str := range list {
			out = append(out, strings.TrimSpace(str))
		}
	default:
		return nil, errors.New("items must be an array of strings")
	}
	if err := domain.ValidateItems(out); err != nil {
		return nil, err
	}
	return out, nil
}

func finalAmountVar(vars map[string]any) (float64, error) {
	pricingRaw, ok := vars["pricing"]
	if !ok {
		return 0, errors.New("pricing is missing")
	}
	pricing, ok := pricingRaw.(map[string]any)
	if !ok {
		return 0, errors.New("pricing must be an object")
	}
	rawFinal, exists := pricing["finalAmount"]
	if !exists {
		return 0, errors.New("pricing.finalAmount is missing")
	}
	amount, ok := toFloat64(rawFinal)
	if !ok || math.IsNaN(amount) || math.IsInf(amount, 0) || amount < 0 {
		return 0, errors.New("pricing.finalAmount must be finite and non-negative")
	}
	return amount, nil
}
