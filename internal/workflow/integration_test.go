package workflow_test

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/example/camunda-order-automation/internal/config"
	"github.com/example/camunda-order-automation/internal/domain"
	"github.com/example/camunda-order-automation/internal/workflow"
)

// TestZeebeIntegration runs an opt-in end-to-end check against a real Zeebe 8.6 broker.
// Start Zeebe (for example `docker compose up -d zeebe`) and run with ZEEBE_INTEGRATION_TEST=1.
func TestZeebeIntegration(t *testing.T) {
	if os.Getenv("ZEEBE_INTEGRATION_TEST") != "1" {
		t.Skip("set ZEEBE_INTEGRATION_TEST=1 and provide a reachable Zeebe broker")
	}

	address := os.Getenv("ZEEBE_ADDRESS")
	if address == "" {
		address = "localhost:26500"
	}
	restURL := strings.TrimRight(os.Getenv("ZEEBE_REST_URL"), "/")
	if restURL == "" {
		restURL = "http://127.0.0.1:9600"
	}
	plaintext := true
	if raw := strings.TrimSpace(os.Getenv("ZEEBE_PLAINTEXT")); raw != "" {
		plaintext = strings.EqualFold(raw, "true")
	}
	cfg := config.Config{
		ZeebeAddress:   address,
		ZeebePlaintext: plaintext,
		RequestTimeout: 10 * time.Second,
		MessageTTL:     15 * time.Minute,
	}
	logger := discardIntegrationLogger()
	adapter, err := workflow.NewZeebeAdapter(cfg, logger)
	if err != nil {
		t.Fatalf("create Zeebe adapter: %v", err)
	}
	defer func() {
		if err := adapter.Close(); err != nil {
			t.Errorf("close adapter: %v", err)
		}
	}()

	ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
	defer cancel()
	if err := adapter.CheckReady(ctx); err != nil {
		t.Fatalf("Zeebe is not ready: %v", err)
	}
	if err := adapter.DeployResources(ctx, "../../bpmn/order-processing.bpmn", "../../bpmn/discount-rules.dmn"); err != nil {
		t.Fatalf("deploy BPMN/DMN: %v", err)
	}
	if err := adapter.StartWorkers(workflow.NewHandlers(logger), len(domain.AllJobTypes())); err != nil {
		t.Fatalf("start workers: %v", err)
	}

	orderID := fmt.Sprintf("it-%d", time.Now().UnixNano())
	res, err := adapter.StartProcess(ctx, domain.ProcessOrderProcessing, map[string]any{
		"orderId":            orderID,
		"customerEmail":      "buyer@example.com",
		"customerTier":       domain.TierStandard,
		"amount":             float64(100),
		"currency":           "USD",
		"items":              []string{"sku-integration"},
		"notifyByEmail":      true,
		"notifyBySMS":        false,
		"simulatePaymentErr": false,
	})
	if err != nil {
		t.Fatalf("start process: %v", err)
	}
	if res.ProcessInstanceKey == 0 {
		t.Fatal("expected non-zero process instance key")
	}

	if err := adapter.PublishMessage(ctx, orderID+":tx-integration", domain.MessagePaymentConfirmed, orderID, map[string]any{
		"paymentStatus": "CONFIRMED",
	}); err != nil {
		t.Fatalf("publish payment confirmation: %v", err)
	}
	if err := waitForCompletedProcess(ctx, restURL, orderID, res.ProcessInstanceKey); err != nil {
		t.Fatalf("process instance %d did not complete: %v", res.ProcessInstanceKey, err)
	}
}

func waitForCompletedProcess(ctx context.Context, restURL, orderID string, key int64) error {
	payload, err := json.Marshal(map[string]any{
		"filter": map[string]any{
			"variable": map[string]any{"name": "orderId", "values": []string{orderID}},
		},
	})
	if err != nil {
		return err
	}
	client := &http.Client{Timeout: 5 * time.Second}
	var lastState string
	for {
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, restURL+"/v2/process-instances/search", bytes.NewReader(payload))
		if err != nil {
			return err
		}
		req.Header.Set("Content-Type", "application/vnd.camunda.api.keys.string+json")
		req.Header.Set("Accept", "application/vnd.camunda.api.keys.string+json")
		if token := os.Getenv("CAMUNDA_API_TOKEN"); token != "" {
			req.Header.Set("Authorization", "Bearer "+token)
		}
		resp, err := client.Do(req)
		if err == nil {
			body, readErr := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
			resp.Body.Close()
			if readErr != nil {
				return readErr
			}
			if resp.StatusCode == http.StatusOK {
				var result struct {
					Items []struct {
						Key         json.RawMessage `json:"key"`
						InstanceKey json.RawMessage `json:"processInstanceKey"`
						State       string          `json:"state"`
						Incident    bool            `json:"incident"`
						HasIncident bool            `json:"hasIncident"`
					} `json:"items"`
				}
				if err := json.Unmarshal(body, &result); err != nil {
					return fmt.Errorf("decode process search response: %w", err)
				}
				wantKey := strconv.FormatInt(key, 10)
				for _, item := range result.Items {
					itemKey := strings.Trim(strings.TrimSpace(string(item.Key)), `"`)
					if itemKey == "" {
						itemKey = strings.Trim(strings.TrimSpace(string(item.InstanceKey)), `"`)
					}
					if itemKey != wantKey {
						continue
					}
					lastState = strings.ToUpper(item.State)
					if item.Incident || item.HasIncident || lastState == "INCIDENT" {
						return fmt.Errorf("process has an incident (state %q)", item.State)
					}
					switch lastState {
					case "COMPLETED":
						return nil
					case "TERMINATED", "CANCELED", "CANCELLED":
						return fmt.Errorf("process ended in state %q", item.State)
					}
				}
			} else if resp.StatusCode != http.StatusNotFound {
				return fmt.Errorf("process search returned %d (is the query API enabled?): %s", resp.StatusCode, strings.TrimSpace(string(body)))
			}
		}
		select {
		case <-ctx.Done():
			if lastState == "" {
				lastState = "not found"
			}
			return fmt.Errorf("timed out waiting for completion (last state: %s): %w", lastState, ctx.Err())
		case <-time.After(500 * time.Millisecond):
		}
	}
}

func discardIntegrationLogger() *slog.Logger {
	return slog.New(slog.NewTextHandler(io.Discard, nil))
}
