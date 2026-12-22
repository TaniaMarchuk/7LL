package domain_test

import (
	"math"
	"strings"
	"testing"

	"github.com/example/camunda-order-automation/internal/domain"
)

func TestOrderRequestValidate(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		req     domain.OrderRequest
		wantErr bool
	}{
		{
			name: "valid standard order",
			req: domain.OrderRequest{
				OrderID:       "ord-1001",
				CustomerEmail: "user@example.com",
				CustomerTier:  domain.TierStandard,
				Amount:        120.50,
				Currency:      "USD",
				Items:         []string{"sku-1"},
				NotifyByEmail: true,
			},
		},
		{
			name: "valid VIP order",
			req: domain.OrderRequest{
				OrderID:       "ord_1002.a",
				CustomerEmail: "vip@example.com",
				CustomerTier:  domain.TierVIP,
				Amount:        5000,
				Currency:      "EUR",
				Items:         []string{"sku-1", "sku-2"},
			},
		},
		{
			name: "invalid orderId chars",
			req: domain.OrderRequest{
				OrderID:       "ord/../../bad",
				CustomerEmail: "user@example.com",
				CustomerTier:  domain.TierStandard,
				Amount:        10,
				Currency:      "USD",
				Items:         []string{"sku-1"},
			},
			wantErr: true,
		},
		{
			name: "display name email rejected",
			req: domain.OrderRequest{
				OrderID:       "ord-1",
				CustomerEmail: "Alice <alice@example.com>",
				CustomerTier:  domain.TierStandard,
				Amount:        10,
				Currency:      "USD",
				Items:         []string{"sku-1"},
			},
			wantErr: true,
		},
		{
			name: "unsupported tier",
			req: domain.OrderRequest{
				OrderID:       "ord-1",
				CustomerEmail: "a@b.com",
				CustomerTier:  "PLATINUM",
				Amount:        10,
				Currency:      "USD",
				Items:         []string{"sku-1"},
			},
			wantErr: true,
		},
		{
			name: "NaN amount rejected",
			req: domain.OrderRequest{
				OrderID:       "ord-1",
				CustomerEmail: "a@b.com",
				CustomerTier:  domain.TierStandard,
				Amount:        math.NaN(),
				Currency:      "USD",
				Items:         []string{"sku-1"},
			},
			wantErr: true,
		},
		{
			name: "Inf amount rejected",
			req: domain.OrderRequest{
				OrderID:       "ord-1",
				CustomerEmail: "a@b.com",
				CustomerTier:  domain.TierStandard,
				Amount:        math.Inf(1),
				Currency:      "USD",
				Items:         []string{"sku-1"},
			},
			wantErr: true,
		},
		{
			name: "amount over max rejected",
			req: domain.OrderRequest{
				OrderID:       "ord-1",
				CustomerEmail: "a@b.com",
				CustomerTier:  domain.TierStandard,
				Amount:        domain.MaxOrderAmount + 1,
				Currency:      "USD",
				Items:         []string{"sku-1"},
			},
			wantErr: true,
		},
		{
			name: "non-alpha currency rejected",
			req: domain.OrderRequest{
				OrderID:       "ord-1",
				CustomerEmail: "a@b.com",
				CustomerTier:  domain.TierStandard,
				Amount:        10,
				Currency:      "12$",
				Items:         []string{"sku-1"},
			},
			wantErr: true,
		},
		{
			name: "unknown ISO currency rejected",
			req: domain.OrderRequest{
				OrderID:       "ord-1",
				CustomerEmail: "a@b.com",
				CustomerTier:  domain.TierStandard,
				Amount:        10,
				Currency:      "ABC",
				Items:         []string{"sku-1"},
			},
			wantErr: true,
		},
		{
			name: "maximum order amount accepted",
			req: domain.OrderRequest{
				OrderID:       "ord-1",
				CustomerEmail: "a@b.com",
				CustomerTier:  domain.TierStandard,
				Amount:        domain.MaxOrderAmount,
				Currency:      "USD",
				Items:         []string{"sku-1"},
			},
		},
		{
			name: "blank item element rejected",
			req: domain.OrderRequest{
				OrderID:       "ord-1",
				CustomerEmail: "a@b.com",
				CustomerTier:  domain.TierStandard,
				Amount:        10,
				Currency:      "USD",
				Items:         []string{"   "},
			},
			wantErr: true,
		},
		{
			name: "too many items rejected",
			req: domain.OrderRequest{
				OrderID:       "ord-1",
				CustomerEmail: "a@b.com",
				CustomerTier:  domain.TierStandard,
				Amount:        10,
				Currency:      "USD",
				Items:         strings.Split(strings.Repeat("a,", domain.MaxItemsCount+1), ","),
			},
			wantErr: true,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			err := tc.req.Validate()
			if tc.wantErr && err == nil {
				t.Fatalf("expected error, got nil")
			}
			if !tc.wantErr && err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
		})
	}
}

func TestOrderRequestToVariables(t *testing.T) {
	t.Parallel()

	req := domain.OrderRequest{
		OrderID:       " ord-42 ",
		CustomerEmail: " buyer@example.com ",
		CustomerTier:  "gold",
		Amount:        750,
		Currency:      "uah",
		Items:         []string{" item-a ", "item-b"},
		NotifyByEmail: true,
		NotifyBySMS:   true,
	}

	vars, err := req.ToVariables()
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if vars["orderId"] != "ord-42" || vars["customerTier"] != "GOLD" || vars["currency"] != "UAH" {
		t.Fatalf("unexpected normalized vars: %+v", vars)
	}
	items := vars["items"].([]string)
	if items[0] != "item-a" {
		t.Errorf("expected trimmed item-a, got %q", items[0])
	}
}

func TestPaymentConfirmationRequestValidate(t *testing.T) {
	t.Parallel()

	for _, status := range []string{"CONFIRMED", "paid"} {
		req := domain.PaymentConfirmationRequest{TransactionID: "tx-1", Status: status}
		if err := req.Validate(); err != nil {
			t.Fatalf("expected valid status %q, got %v", status, err)
		}
	}
	for _, bad := range []domain.PaymentConfirmationRequest{
		{TransactionID: "", Status: "CONFIRMED"},
		{TransactionID: "tx/bad", Status: "CONFIRMED"},
		{TransactionID: "tx-1", Status: ""},
		{TransactionID: "tx-1", Status: "DECLINED"},
		{TransactionID: "tx-1", Status: "FAILED"},
	} {
		if err := bad.Validate(); err == nil {
			t.Fatalf("expected validation error for %+v", bad)
		}
	}

	vars, err := (domain.PaymentConfirmationRequest{TransactionID: " tx-9 ", Status: "paid"}).ToVariables()
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if vars["transactionId"] != "tx-9" || vars["paymentStatus"] != "PAID" {
		t.Fatalf("unexpected vars: %+v", vars)
	}
}

func TestNormalizersAndLimits(t *testing.T) {
	t.Parallel()

	if domain.MaxOrderAmount != domain.MaxPaymentAmount {
		t.Fatalf("amount limits must align: order=%v payment=%v", domain.MaxOrderAmount, domain.MaxPaymentAmount)
	}
	tier, err := domain.NormalizeTier(" vip ")
	if err != nil || tier != domain.TierVIP {
		t.Fatalf("NormalizeTier = %q, %v", tier, err)
	}
	if _, err := domain.NormalizeTier(""); err == nil {
		t.Error("expected empty tier error")
	}
	currency, err := domain.NormalizeCurrency(" usd ")
	if err != nil || currency != "USD" {
		t.Fatalf("NormalizeCurrency = %q, %v", currency, err)
	}
	for _, bad := range []string{"", "US", "ABCD", "XYZ", "123"} {
		if _, err := domain.NormalizeCurrency(bad); err == nil {
			t.Errorf("expected currency %q to be rejected", bad)
		}
	}
	if _, err := domain.NormalizeEmail(" Alice <alice@example.com>"); err == nil {
		t.Error("expected display-name email to be rejected")
	}

	maxID := "a" + strings.Repeat("b", domain.MaxIDLength-1)
	if err := domain.ValidateID("orderId", maxID); err != nil {
		t.Fatalf("max length id should be valid: %v", err)
	}
	if err := domain.ValidateID("orderId", maxID+"x"); err == nil {
		t.Error("expected over-max id to be rejected")
	}
}

func TestToVariablesRequiresValidRequest(t *testing.T) {
	t.Parallel()

	invalid := domain.OrderRequest{
		OrderID:       "ord-1",
		CustomerEmail: "not-an-email",
		CustomerTier:  domain.TierStandard,
		Amount:        10,
		Currency:      "USD",
		Items:         []string{"sku-1"},
	}
	if _, err := invalid.ToVariables(); err == nil {
		t.Fatal("expected OrderRequest.ToVariables to reject invalid request")
	}
	if _, err := (domain.PaymentConfirmationRequest{TransactionID: "bad/id", Status: "CONFIRMED"}).ToVariables(); err == nil {
		t.Fatal("expected PaymentConfirmationRequest.ToVariables to reject invalid request")
	}
}
