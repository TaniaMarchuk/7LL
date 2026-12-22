package httpapi

import (
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"mime"
	"net"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/example/camunda-order-automation/internal/domain"
	"github.com/example/camunda-order-automation/internal/workflow"
)

const (
	maxRequestBodyBytes   = 64 << 10 // 64 KiB
	defaultTimeout        = 10 * time.Second
	defaultRateLimit      = 60
	minAPIKeyLength       = 16
	maxAPIKeyLength       = 256
	rateLimitWindowLength = time.Minute
)

// Options configures optional HTTP API behaviors.
type Options struct {
	Timeout                time.Duration
	APIKey                 string
	AllowPaymentSimulation bool
	RateLimitPerMinute     int
}

type apiResponse struct {
	Success bool   `json:"success"`
	Data    any    `json:"data"`
	Error   string `json:"error,omitempty"`
}

// Server exposes the order automation HTTP API.
type Server struct {
	engine                 workflow.ProcessEngine
	logger                 *slog.Logger
	timeout                time.Duration
	apiKey                 string
	allowPaymentSimulation bool
	rateLimiter            *rateLimiter
	orders                 *orderStore
}

type rateLimitWindow struct {
	start time.Time
	count int
}

type rateLimiter struct {
	mu          sync.Mutex
	limit       int
	window      time.Duration
	clients     map[string]*rateLimitWindow
	lastCleanup time.Time
	now         func() time.Time
}

func newRateLimiter(limit int) *rateLimiter {
	if limit <= 0 {
		limit = defaultRateLimit
	}
	return &rateLimiter{
		limit:   limit,
		window:  rateLimitWindowLength,
		clients: make(map[string]*rateLimitWindow),
		now:     time.Now,
	}
}

func (l *rateLimiter) allow(client string) (bool, time.Duration) {
	l.mu.Lock()
	defer l.mu.Unlock()

	now := l.now()
	if l.lastCleanup.IsZero() || now.Sub(l.lastCleanup) >= l.window {
		for key, w := range l.clients {
			if now.Sub(w.start) >= l.window {
				delete(l.clients, key)
			}
		}
		l.lastCleanup = now
	}
	w, ok := l.clients[client]
	if !ok || now.Sub(w.start) >= l.window {
		l.clients[client] = &rateLimitWindow{start: now, count: 1}
		return true, 0
	}
	if w.count >= l.limit {
		return false, l.window - now.Sub(w.start)
	}
	w.count++
	return true, 0
}

// NewServer constructs an http.Handler wired with all service routes.
func NewServer(engine workflow.ProcessEngine, logger *slog.Logger, opts Options) (http.Handler, error) {
	if engine == nil {
		return nil, errors.New("process engine must not be nil")
	}
	if logger == nil {
		logger = slog.Default()
	}
	timeout := opts.Timeout
	if timeout <= 0 {
		timeout = defaultTimeout
	}
	apiKey := strings.TrimSpace(opts.APIKey)
	if apiKey == "" {
		return nil, errors.New("API key must be configured")
	}
	if len(apiKey) < minAPIKeyLength || len(apiKey) > maxAPIKeyLength {
		return nil, fmt.Errorf("API key must be between %d and %d characters", minAPIKeyLength, maxAPIKeyLength)
	}
	if strings.ContainsAny(apiKey, " \t\r\n") {
		return nil, errors.New("API key must not contain whitespace")
	}

	s := &Server{
		engine:                 engine,
		logger:                 logger,
		timeout:                timeout,
		apiKey:                 apiKey,
		allowPaymentSimulation: opts.AllowPaymentSimulation,
		rateLimiter:            newRateLimiter(opts.RateLimitPerMinute),
		orders:                 newOrderStore(),
	}

	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", s.handleHealth)
	mux.HandleFunc("GET /readyz", s.handleReady)
	mux.HandleFunc("POST /api/v1/orders", s.requireAPIKey(s.handleCreateOrder))
	mux.HandleFunc("POST /api/v1/orders/{orderId}/payment-confirmation", s.requireAPIKey(s.handlePaymentConfirmation))

	return s.securityHeadersMiddleware(s.loggingMiddleware(s.rateLimitMiddleware(mux))), nil
}

func (s *Server) handleHealth(w http.ResponseWriter, _ *http.Request) {
	s.writeJSON(w, http.StatusOK, apiResponse{
		Success: true,
		Data:    map[string]string{"status": "ok"},
	})
}

func (s *Server) handleReady(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := context.WithTimeout(r.Context(), s.timeout)
	defer cancel()

	if err := s.engine.CheckReady(ctx); err != nil {
		s.logger.Warn("readiness check failed", "err", err)
		s.writeJSON(w, http.StatusServiceUnavailable, apiResponse{
			Success: false,
			Error:   "zeebe engine is not ready",
		})
		return
	}

	s.writeJSON(w, http.StatusOK, apiResponse{
		Success: true,
		Data:    map[string]string{"status": "ready"},
	})
}

func (s *Server) handleCreateOrder(w http.ResponseWriter, r *http.Request) {
	var req domain.OrderRequest
	if status, err := decodeJSON(w, r, &req); err != nil {
		s.writeJSON(w, status, apiResponse{Success: false, Error: err.Error()})
		return
	}
	if !s.allowPaymentSimulation {
		req.SimulatePaymentErr = false
	}
	if err := req.Validate(); err != nil {
		s.writeJSON(w, http.StatusBadRequest, apiResponse{Success: false, Error: err.Error()})
		return
	}

	orderID := strings.TrimSpace(req.OrderID)
	variables, err := req.ToVariables()
	if err != nil {
		s.writeJSON(w, http.StatusBadRequest, apiResponse{Success: false, Error: err.Error()})
		return
	}
	fingerprint, err := fingerprintVariables(variables)
	if err != nil {
		s.writeJSON(w, http.StatusBadRequest, apiResponse{Success: false, Error: "invalid order variables"})
		return
	}

	ctx, cancel := context.WithTimeout(r.Context(), s.timeout)
	defer cancel()

	res, duplicate, err := s.orders.Start(orderID, fingerprint, func() (domain.StartProcessResult, error) {
		return s.engine.StartProcess(ctx, domain.ProcessOrderProcessing, variables)
	})
	if err != nil {
		if errors.Is(err, errOrderConflict) {
			s.writeJSON(w, http.StatusConflict, apiResponse{Success: false, Error: err.Error()})
			return
		}
		s.logger.Error("failed to start order process", "orderId", orderID, "err", err)
		status, msg := mapEngineError(err, "failed to start workflow process")
		s.writeJSON(w, status, apiResponse{Success: false, Error: msg})
		return
	}

	status := http.StatusAccepted
	if duplicate {
		status = http.StatusOK
		w.Header().Set("Idempotency-Replayed", "true")
	}
	s.writeJSON(w, status, apiResponse{
		Success: true,
		Data:    res,
	})
}

func fingerprintVariables(variables map[string]any) ([sha256.Size]byte, error) {
	encoded, err := json.Marshal(variables)
	if err != nil {
		return [sha256.Size]byte{}, err
	}
	return sha256.Sum256(encoded), nil
}

func (s *Server) handlePaymentConfirmation(w http.ResponseWriter, r *http.Request) {
	orderID := strings.TrimSpace(r.PathValue("orderId"))
	if err := domain.ValidateID("orderId", orderID); err != nil {
		s.writeJSON(w, http.StatusBadRequest, apiResponse{Success: false, Error: err.Error()})
		return
	}

	var req domain.PaymentConfirmationRequest
	if status, err := decodeJSON(w, r, &req); err != nil {
		s.writeJSON(w, status, apiResponse{Success: false, Error: err.Error()})
		return
	}
	if err := req.Validate(); err != nil {
		s.writeJSON(w, http.StatusBadRequest, apiResponse{Success: false, Error: err.Error()})
		return
	}

	txID := strings.TrimSpace(req.TransactionID)
	messageID := fmt.Sprintf("%s:%s", orderID, txID)
	variables, err := req.ToVariables()
	if err != nil {
		s.writeJSON(w, http.StatusBadRequest, apiResponse{Success: false, Error: err.Error()})
		return
	}

	ctx, cancel := context.WithTimeout(r.Context(), s.timeout)
	defer cancel()

	// Publishing buffers the message in Zeebe until its TTL expires. HTTP 202 means
	// the broker accepted the buffer request, not that an active catch event exists.
	err = s.engine.PublishMessage(ctx, messageID, domain.MessagePaymentConfirmed, orderID, variables)
	if err != nil {
		s.logger.Error("failed to publish payment confirmation", "orderId", orderID, "err", err)
		status, msg := mapEngineError(err, "failed to publish workflow message")
		s.writeJSON(w, status, apiResponse{Success: false, Error: msg})
		return
	}

	s.writeJSON(w, http.StatusAccepted, apiResponse{
		Success: true,
		Data: map[string]string{
			"orderId":   orderID,
			"messageId": messageID,
			"message":   domain.MessagePaymentConfirmed,
			"status":    "published",
			"delivery":  "buffered",
		},
	})
}

func (s *Server) requireAPIKey(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if s.apiKey != "" {
			provided := r.Header.Get("X-API-Key")
			if subtle.ConstantTimeCompare([]byte(provided), []byte(s.apiKey)) != 1 {
				s.logger.Warn("unauthorized api request", "path", r.URL.Path)
				s.writeJSON(w, http.StatusUnauthorized, apiResponse{Success: false, Error: "unauthorized"})
				return
			}
		}
		next(w, r)
	}
}

func (s *Server) rateLimitMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.URL.Path, "/api/v1/") {
			if allowed, retryAfter := s.rateLimiter.allow(clientAddress(r)); !allowed {
				seconds := int(retryAfter.Seconds())
				if seconds < 1 {
					seconds = 1
				}
				w.Header().Set("Retry-After", strconv.Itoa(seconds))
				s.writeJSON(w, http.StatusTooManyRequests, apiResponse{Success: false, Error: "rate limit exceeded"})
				return
			}
		}
		next.ServeHTTP(w, r)
	})
}

func clientAddress(r *http.Request) string {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err == nil && host != "" {
		return host
	}
	if r.RemoteAddr == "" {
		return "unknown"
	}
	return r.RemoteAddr
}

func (s *Server) securityHeadersMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("X-Frame-Options", "DENY")
		w.Header().Set("Cache-Control", "no-store")
		next.ServeHTTP(w, r)
	})
}

type statusRecorder struct {
	http.ResponseWriter
	status int
}

func (r *statusRecorder) WriteHeader(code int) {
	r.status = code
	r.ResponseWriter.WriteHeader(code)
}

func (s *Server) loggingMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		start := time.Now()
		rec := &statusRecorder{ResponseWriter: w, status: http.StatusOK}
		next.ServeHTTP(rec, r)
		s.logger.Info("http request",
			"method", r.Method,
			"path", r.URL.Path,
			"status", rec.status,
			"duration", time.Since(start),
		)
	})
}

func decodeJSON(w http.ResponseWriter, r *http.Request, dst any) (int, error) {
	if ct := r.Header.Get("Content-Type"); ct != "" {
		mediaType, _, err := mime.ParseMediaType(ct)
		if err != nil || mediaType != "application/json" {
			return http.StatusUnsupportedMediaType, errors.New("Content-Type must be application/json")
		}
	}

	r.Body = http.MaxBytesReader(w, r.Body, maxRequestBodyBytes)
	dec := json.NewDecoder(r.Body)
	dec.DisallowUnknownFields()

	if err := dec.Decode(dst); err != nil {
		var maxBytesErr *http.MaxBytesError
		if errors.As(err, &maxBytesErr) {
			return http.StatusRequestEntityTooLarge, errors.New("request body exceeds maximum allowed size")
		}
		return http.StatusBadRequest, errors.New("invalid JSON request body")
	}

	if err := dec.Decode(&struct{}{}); err != io.EOF {
		var maxBytesErr *http.MaxBytesError
		if errors.As(err, &maxBytesErr) {
			return http.StatusRequestEntityTooLarge, errors.New("request body exceeds maximum allowed size")
		}
		return http.StatusBadRequest, errors.New("request body must contain a single JSON object")
	}
	return 0, nil
}

func mapEngineError(err error, fallbackMsg string) (int, string) {
	if errors.Is(err, context.DeadlineExceeded) {
		return http.StatusGatewayTimeout, "workflow engine request timed out"
	}
	return http.StatusBadGateway, fallbackMsg
}

func (s *Server) writeJSON(w http.ResponseWriter, status int, payload apiResponse) {
	body, err := json.Marshal(payload)
	if err != nil {
		s.logger.Error("failed to marshal json response", "err", err)
		http.Error(w, `{"success":false,"error":"internal server error"}`, http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	if _, err := w.Write(append(body, '\n')); err != nil {
		s.logger.Warn("failed to write http response", "err", err)
	}
}
