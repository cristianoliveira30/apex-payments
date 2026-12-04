// Package http is the inbound adapter: routing, request decoding and error mapping.
package http

import (
	"context"
	"crypto/subtle"
	"embed"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"regexp"
	"strconv"

	"apex-payments/internal/domain"
	"apex-payments/internal/service"
)

//go:embed docs/*
var docsFS embed.FS

var uuidRe = regexp.MustCompile(`^[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}$`)

type Handler struct {
	svc           *service.PaymentService
	webhookSecret string
}

func NewRouter(svc *service.PaymentService, webhookSecret string) http.Handler {
	h := &Handler{svc: svc, webhookSecret: webhookSecret}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /health", func(w http.ResponseWriter, _ *http.Request) { writeJSON(w, 200, map[string]string{"status": "ok"}) })
	mux.HandleFunc("POST /payments", h.create)
	mux.HandleFunc("GET /payments", h.list)
	mux.HandleFunc("GET /payments/{id}", h.get)
	mux.HandleFunc("POST /payments/{id}/sync", h.sync)
	mux.HandleFunc("POST /payments/{id}/cancel", h.action(svc.Cancel))
	mux.HandleFunc("POST /payments/{id}/refund", h.action(svc.Refund))
	mux.HandleFunc("POST /webhooks/payments", h.webhook)
	mux.Handle("GET /docs/", http.FileServerFS(docsFS))
	return logging(mux)
}

func (h *Handler) create(w http.ResponseWriter, r *http.Request) {
	var in service.CreateInput
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<16))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&in); err != nil {
		writeErr(w, 400, "INVALID_JSON", err.Error(), nil)
		return
	}
	in.IdempotencyKey = r.Header.Get("Idempotency-Key")
	p, created, err := h.svc.Create(r.Context(), in)
	if err != nil {
		handleErr(w, err)
		return
	}
	status := http.StatusCreated
	if !created {
		status = http.StatusOK
	}
	writeJSON(w, status, p)
}

func (h *Handler) get(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if !uuidRe.MatchString(id) {
		writeErr(w, 400, "INVALID_ID", "id must be a UUID", nil)
		return
	}
	p, err := h.svc.Get(r.Context(), id)
	if err != nil {
		handleErr(w, err)
		return
	}
	writeJSON(w, 200, p)
}

func (h *Handler) list(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	status := domain.Status(q.Get("status"))
	limit, offset, fields := 0, 0, map[string]string{}
	if status != "" && !status.Valid() {
		fields["status"] = "must be PENDING, PAID, FAILED, CANCELED or REFUNDED"
	}
	if v := q.Get("limit"); v != "" {
		var err error
		if limit, err = strconv.Atoi(v); err != nil || limit < 1 || limit > 100 {
			fields["limit"] = "must be an integer between 1 and 100"
		}
	}
	if v := q.Get("offset"); v != "" {
		var err error
		if offset, err = strconv.Atoi(v); err != nil || offset < 0 {
			fields["offset"] = "must be a non-negative integer"
		}
	}
	if len(fields) > 0 {
		writeErr(w, 400, "INVALID_QUERY", "invalid query parameters", fields)
		return
	}
	ps, err := h.svc.List(r.Context(), domain.ListFilter{Status: status, Limit: limit, Offset: offset})
	if err != nil {
		handleErr(w, err)
		return
	}
	writeJSON(w, 200, map[string]any{"data": ps})
}

func (h *Handler) sync(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if !uuidRe.MatchString(id) {
		writeErr(w, 400, "INVALID_ID", "id must be a UUID", nil)
		return
	}
	p, err := h.svc.Sync(r.Context(), id)
	if err != nil {
		handleErr(w, err)
		return
	}
	writeJSON(w, 200, p)
}

// action handles cancel and refund: same input ({"reason"} optional), same output.
func (h *Handler) action(run func(ctx context.Context, id, reason string) (*domain.Payment, error)) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		id := r.PathValue("id")
		if !uuidRe.MatchString(id) {
			writeErr(w, 400, "INVALID_ID", "id must be a UUID", nil)
			return
		}
		var in struct {
			Reason string `json:"reason"`
		}
		dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<16))
		dec.DisallowUnknownFields()
		if err := dec.Decode(&in); err != nil && !errors.Is(err, io.EOF) { // empty body is allowed
			writeErr(w, 400, "INVALID_JSON", err.Error(), nil)
			return
		}
		p, err := run(r.Context(), id, in.Reason)
		if err != nil {
			handleErr(w, err)
			return
		}
		writeJSON(w, 200, p)
	}
}

func (h *Handler) webhook(w http.ResponseWriter, r *http.Request) {
	token := r.Header.Get("X-Webhook-Token")
	if h.webhookSecret == "" || subtle.ConstantTimeCompare([]byte(token), []byte(h.webhookSecret)) != 1 {
		writeErr(w, 401, "UNAUTHORIZED", "invalid webhook token", nil)
		return
	}
	var in service.WebhookInput
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<16)).Decode(&in); err != nil {
		writeErr(w, 400, "INVALID_JSON", err.Error(), nil)
		return
	}
	res, err := h.svc.HandleWebhook(r.Context(), in)
	if err != nil {
		handleErr(w, err)
		return
	}
	slog.Info("webhook", "event_id", in.EventID, "external_id", in.ExternalID, "status", in.Status, "result", res)
	writeJSON(w, 200, map[string]string{"result": string(res)})
}

func handleErr(w http.ResponseWriter, err error) {
	var ve *domain.ValidationError
	switch {
	case errors.As(err, &ve):
		writeErr(w, 422, "VALIDATION_ERROR", "invalid fields", ve.Fields)
	case errors.Is(err, domain.ErrNotFound):
		writeErr(w, 404, "NOT_FOUND", "payment not found", nil)
	case errors.Is(err, domain.ErrInvalidTransition):
		writeErr(w, 409, "INVALID_TRANSITION", err.Error(), nil)
	case errors.Is(err, domain.ErrGateway):
		slog.Error("gateway failure", "err", err)
		var r interface{ Retryable() bool }
		if errors.As(err, &r) && r.Retryable() {
			w.Header().Set("Retry-After", "30")
			writeErr(w, 503, "GATEWAY_UNAVAILABLE", "payment provider temporarily unavailable, retry later", nil)
			return
		}
		writeErr(w, 502, "GATEWAY_ERROR", "payment provider rejected or failed the request", nil)
	default:
		slog.Error("internal error", "err", err)
		writeErr(w, 500, "INTERNAL_ERROR", "unexpected error", nil)
	}
}

func writeErr(w http.ResponseWriter, status int, code, msg string, fields map[string]string) {
	body := map[string]any{"code": code, "message": msg}
	if fields != nil {
		body["fields"] = fields
	}
	writeJSON(w, status, map[string]any{"error": body})
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

type statusRecorder struct {
	http.ResponseWriter
	status int
}

func (s *statusRecorder) WriteHeader(c int) { s.status = c; s.ResponseWriter.WriteHeader(c) }

func logging(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		rec := &statusRecorder{ResponseWriter: w, status: 200}
		next.ServeHTTP(rec, r)
		slog.Info("request", "method", r.Method, "path", r.URL.Path, "status", rec.status)
	})
}
