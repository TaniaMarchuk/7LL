package domain

import (
	"errors"
	"fmt"
	"math"
	"net/mail"
	"regexp"
	"strings"
)

// BPMN process, DMN decision, message, error, and job type constants.
const (
	ProcessOrderProcessing  = "order-processing"
	DecisionDiscountRules   = "discount-rules"
	MessagePaymentConfirmed = "payment-confirmed"
	ErrCodePaymentFailed    = "PAYMENT_FAILED"

	JobValidateOrder        = "validate-order"
	JobNotifyRejection      = "notify-rejection"
	JobSendApprovalReminder = "send-approval-reminder"
	JobChargePayment        = "charge-payment"
	JobRecordPaymentFailure = "record-payment-failure"
	JobRefundPayment        = "refund-payment"
	JobReserveInventory     = "reserve-inventory"
	JobGenerateInvoice      = "generate-invoice"
	JobShipOrder            = "ship-order"
	JobNotifyEmail          = "notify-email"
	JobNotifySMS            = "notify-sms"
	JobAuditOrder           = "audit-order"

	TierStandard = "STANDARD"
	TierGold     = "GOLD"
	TierVIP      = "VIP"

	PaymentStatusConfirmed = "CONFIRMED"
	PaymentStatusPaid      = "PAID"

	MaxPaymentAmount = 50000.0
	// MaxOrderAmount is aligned with MaxPaymentAmount so every accepted order can be charged.
	MaxOrderAmount = MaxPaymentAmount
	MaxEmailLength = 254
	MaxIDLength    = 64
	MaxItemsCount  = 100
	MaxItemLength  = 64
)

var (
	idPattern = regexp.MustCompile(fmt.Sprintf(`^[A-Za-z0-9][A-Za-z0-9._-]{0,%d}$`, MaxIDLength-1))
	// isoCurrencies is the set of active ISO 4217 currency codes.
	isoCurrencies = currencySet(`AED AFN ALL AMD ANG AOA ARS AUD AWG AZN BAM BBD BDT BGN BHD BIF BMD BND BOB BOV BRL BSD BTN BWP BYN BZD CAD CDF CHE CHF CHW CLF CLP CNY COP COU CRC CUC CUP CVE CZK DJF DKK DOP DZD EGP ERN ETB EUR FJD FKP GBP GEL GHS GIP GMD GNF GTQ GYD HKD HNL HTG HUF IDR ILS INR IQD IRR ISK JMD JOD JPY KES KGS KHR KMF KPW KRW KWD KYD KZT LAK LBP LKR LRD LSL LYD MAD MDL MGA MKD MMK MNT MOP MRU MUR MVR MWK MXN MXV MYR MZN NAD NGN NIO NOK NPR NZD OMR PAB PEN PGK PHP PKR PLN PYG QAR RON RSD RUB RWF SAR SBD SCR SDG SEK SGD SHP SLE SLL SOS SRD SSP STN SVC SYP SZL THB TJS TMT TND TOP TRY TTD TWD TZS UAH UGX USD USN UYI UYU UYW UZS VED VES VND VUV WST XAF XAG XAU XBA XBB XBC XBD XCD XDR XOF XPD XPF XPT XSU XTS XUA XXX YER ZAR ZMW ZWL`)
)

// AllJobTypes returns every Zeebe job type handled by this service.
func AllJobTypes() []string {
	return []string{
		JobValidateOrder,
		JobNotifyRejection,
		JobSendApprovalReminder,
		JobChargePayment,
		JobRecordPaymentFailure,
		JobRefundPayment,
		JobReserveInventory,
		JobGenerateInvoice,
		JobShipOrder,
		JobNotifyEmail,
		JobNotifySMS,
		JobAuditOrder,
	}
}

// ValidateID checks that an identifier (orderId, transactionId) is safe and bounded.
func ValidateID(name, value string) error {
	trimmed := strings.TrimSpace(value)
	if !idPattern.MatchString(trimmed) {
		return fmt.Errorf("%s must be 1-%d chars of [A-Za-z0-9._-] starting with alphanumeric", name, MaxIDLength)
	}
	return nil
}

// OrderRequest represents the HTTP payload used to start an order-processing workflow.
type OrderRequest struct {
	OrderID            string   `json:"orderId"`
	CustomerEmail      string   `json:"customerEmail"`
	CustomerTier       string   `json:"customerTier"`
	Amount             float64  `json:"amount"`
	Currency           string   `json:"currency"`
	Items              []string `json:"items"`
	NotifyByEmail      bool     `json:"notifyByEmail"`
	NotifyBySMS        bool     `json:"notifyBySMS"`
	SimulatePaymentErr bool     `json:"simulatePaymentErr,omitempty"`
}

// Validate checks that an OrderRequest contains valid business inputs.
func (r OrderRequest) Validate() error {
	if err := ValidateID("orderId", r.OrderID); err != nil {
		return err
	}
	if _, err := normalizeEmail(r.CustomerEmail); err != nil {
		return err
	}
	if !IsValidTier(r.CustomerTier) {
		return fmt.Errorf("customerTier must be one of %s, %s, %s", TierStandard, TierGold, TierVIP)
	}
	if math.IsNaN(r.Amount) || math.IsInf(r.Amount, 0) || r.Amount <= 0 || r.Amount > MaxOrderAmount {
		return fmt.Errorf("amount must be a finite number greater than 0 and at most %.0f", MaxOrderAmount)
	}
	if !IsValidCurrency(r.Currency) {
		return errors.New("currency must be a 3-letter ASCII ISO code")
	}
	if err := validateItems(r.Items); err != nil {
		return err
	}
	return nil
}

// ToVariables validates and converts an OrderRequest into a new Zeebe process variables map.
func (r OrderRequest) ToVariables() (map[string]any, error) {
	if err := r.Validate(); err != nil {
		return nil, err
	}
	itemsCopy, err := normalizeItems(r.Items)
	if err != nil {
		return nil, err
	}
	email, err := NormalizeEmail(r.CustomerEmail)
	if err != nil {
		return nil, err
	}
	tier, err := NormalizeTier(r.CustomerTier)
	if err != nil {
		return nil, err
	}
	currency, err := NormalizeCurrency(r.Currency)
	if err != nil {
		return nil, err
	}

	return map[string]any{
		"orderId":            strings.TrimSpace(r.OrderID),
		"customerEmail":      email,
		"customerTier":       tier,
		"amount":             r.Amount,
		"currency":           currency,
		"items":              itemsCopy,
		"notifyByEmail":      r.NotifyByEmail,
		"notifyBySMS":        r.NotifyBySMS,
		"simulatePaymentErr": r.SimulatePaymentErr,
	}, nil
}

// PaymentConfirmationRequest represents the correlated message payload for payment-confirmed.
type PaymentConfirmationRequest struct {
	TransactionID string `json:"transactionId"`
	Status        string `json:"status"`
}

// Validate checks that required fields and status allowlist of a PaymentConfirmationRequest are valid.
func (r PaymentConfirmationRequest) Validate() error {
	if err := ValidateID("transactionId", r.TransactionID); err != nil {
		return err
	}
	switch strings.ToUpper(strings.TrimSpace(r.Status)) {
	case PaymentStatusConfirmed, PaymentStatusPaid:
		return nil
	default:
		return fmt.Errorf("status must be %s or %s", PaymentStatusConfirmed, PaymentStatusPaid)
	}
}

// ToVariables validates and converts the confirmation payload into a new message variables map.
func (r PaymentConfirmationRequest) ToVariables() (map[string]any, error) {
	if err := r.Validate(); err != nil {
		return nil, err
	}
	return map[string]any{
		"transactionId": strings.TrimSpace(r.TransactionID),
		"paymentStatus": strings.ToUpper(strings.TrimSpace(r.Status)),
	}, nil
}

// StartProcessResult captures metadata returned when Zeebe creates a process instance.
type StartProcessResult struct {
	ProcessInstanceKey int64  `json:"processInstanceKey"`
	BPMNProcessID      string `json:"bpmnProcessId"`
	Version            int32  `json:"version"`
}

// IsValidTier reports whether tier is a supported customer tier.
func IsValidTier(tier string) bool {
	_, err := NormalizeTier(tier)
	return err == nil
}

// NormalizeTier trims and upper-cases a supported customer tier.
func NormalizeTier(tier string) (string, error) {
	normalized := strings.ToUpper(strings.TrimSpace(tier))
	switch normalized {
	case TierStandard, TierGold, TierVIP:
		return normalized, nil
	default:
		return "", fmt.Errorf("customerTier must be one of %s, %s, %s", TierStandard, TierGold, TierVIP)
	}
}

// IsValidCurrency reports whether code is an active ISO 4217 currency code.
func IsValidCurrency(code string) bool {
	_, err := NormalizeCurrency(code)
	return err == nil
}

// NormalizeCurrency trims, upper-cases, and validates an ISO 4217 currency code.
func NormalizeCurrency(code string) (string, error) {
	normalized := strings.ToUpper(strings.TrimSpace(code))
	if _, ok := isoCurrencies[normalized]; !ok {
		return "", errors.New("currency must be a valid 3-letter ISO 4217 code")
	}
	return normalized, nil
}

// NormalizeEmail trims and validates a customer email address.
func NormalizeEmail(raw string) (string, error) {
	return normalizeEmail(raw)
}

// ValidateItems checks that items contains between 1 and MaxItemsCount non-empty entries.
func ValidateItems(items []string) error {
	return validateItems(items)
}

// normalizeItems trims and validates order items.
func normalizeItems(items []string) ([]string, error) {
	if err := validateItems(items); err != nil {
		return nil, err
	}
	itemsCopy := make([]string, 0, len(items))
	for _, item := range items {
		itemsCopy = append(itemsCopy, strings.TrimSpace(item))
	}
	return itemsCopy, nil
}

func currencySet(codes string) map[string]struct{} {
	set := make(map[string]struct{})
	for _, code := range strings.Fields(codes) {
		set[code] = struct{}{}
	}
	return set
}

func normalizeEmail(raw string) (string, error) {
	trimmed := strings.TrimSpace(raw)
	if len(trimmed) == 0 || len(trimmed) > MaxEmailLength {
		return "", errors.New("customerEmail must be a valid email address")
	}
	addr, err := mail.ParseAddress(trimmed)
	if err != nil || addr.Name != "" || len(addr.Address) > MaxEmailLength || !strings.Contains(addr.Address, "@") {
		return "", errors.New("customerEmail must be a valid email address")
	}
	return strings.ToLower(addr.Address), nil
}

func validateItems(items []string) error {
	if len(items) == 0 || len(items) > MaxItemsCount {
		return fmt.Errorf("items must contain between 1 and %d entries", MaxItemsCount)
	}
	for _, item := range items {
		trimmed := strings.TrimSpace(item)
		if trimmed == "" || len(trimmed) > MaxItemLength {
			return fmt.Errorf("each item must be non-empty and at most %d chars", MaxItemLength)
		}
	}
	return nil
}
