package http

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"apex-payments/internal/domain"
	"apex-payments/internal/gateway/fake"
	"apex-payments/internal/gateway/juntosefaz"
	"apex-payments/internal/repository/memory"
	"apex-payments/internal/service"
)

const secret = "test-secret-0123456789"

func newServer() http.Handler {
	return NewRouter(service.NewPaymentService(memory.New(), fake.New(time.Hour)), secret)
}

func do(h http.Handler, method, path, body string, headers ...string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	for i := 0; i+1 < len(headers); i += 2 {
		req.Header.Set(headers[i], headers[i+1])
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

const validBody = `{"amount_cents":4990,"method":"PIX","customer_name":"Maria","customer_email":"maria@example.com"}`

func TestCreateAndGet(t *testing.T) {
	h := newServer()
	rec := do(h, "POST", "/payments", validBody)
	if rec.Code != 201 {
		t.Fatalf("create: %d %s", rec.Code, rec.Body)
	}
	var p struct{ ID, Status string }
	_ = json.Unmarshal(rec.Body.Bytes(), &p)
	if p.Status != "PENDING" {
		t.Fatalf("status=%s", p.Status)
	}
	if rec := do(h, "GET", "/payments/"+p.ID, ""); rec.Code != 200 {
		t.Fatalf("get: %d", rec.Code)
	}
}

func TestStatusCodes(t *testing.T) {
	h := newServer()
	cases := []struct {
		name, method, path, body string
		want                     int
	}{
		{"malformed json", "POST", "/payments", `{`, 400},
		{"unknown field", "POST", "/payments", `{"amount":1}`, 400},
		{"validation", "POST", "/payments", `{"amount_cents":-5,"method":"PIX","customer_name":"A","customer_email":"a@b.com"}`, 422},
		{"invalid id", "GET", "/payments/123", "", 400},
		{"36 dashes id", "GET", "/payments/------------------------------------", "", 400},
		{"invalid status filter", "GET", "/payments?status=PAGO", "", 400},
		{"invalid limit", "GET", "/payments?limit=abc", "", 400},
		{"negative offset", "GET", "/payments?offset=-1", "", 400},
		{"not found", "GET", "/payments/00000000-0000-0000-0000-999999999999", "", 404},
		{"list", "GET", "/payments?status=PENDING&limit=5", "", 200},
		{"health", "GET", "/health", "", 200},
		{"swagger", "GET", "/docs/openapi.yaml", "", 200},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if rec := do(h, c.method, c.path, c.body); rec.Code != c.want {
				t.Errorf("got %d, want %d: %s", rec.Code, c.want, rec.Body)
			}
		})
	}
}

func TestIdempotencyHeader(t *testing.T) {
	h := newServer()
	first := do(h, "POST", "/payments", validBody, "Idempotency-Key", "k1")
	second := do(h, "POST", "/payments", validBody, "Idempotency-Key", "k1")
	if first.Code != 201 || second.Code != 200 {
		t.Fatalf("codes: %d, %d", first.Code, second.Code)
	}
}

type errGateway struct{ err error }

func (g errGateway) CreateCharge(context.Context, domain.Payment) (domain.ChargeResult, error) {
	return domain.ChargeResult{}, g.err
}
func (g errGateway) GetCharge(context.Context, string) (domain.ChargeResult, error) {
	return domain.ChargeResult{}, g.err
}
func (g errGateway) CancelCharge(context.Context, string, string) (domain.ChargeResult, error) {
	return domain.ChargeResult{}, g.err
}
func (g errGateway) RefundCharge(context.Context, string, string) (domain.ChargeResult, error) {
	return domain.ChargeResult{}, g.err
}

func TestCancelRefundRoutes(t *testing.T) {
	h := newServer()
	var p struct{ ID string }
	_ = json.Unmarshal(do(h, "POST", "/payments", validBody).Body.Bytes(), &p)

	if rec := do(h, "POST", "/payments/"+p.ID+"/refund", ""); rec.Code != 409 {
		t.Fatalf("refund pending: %d %s", rec.Code, rec.Body)
	}
	if rec := do(h, "POST", "/payments/"+p.ID+"/cancel", `{"bogus":1}`); rec.Code != 400 {
		t.Fatalf("unknown field: %d", rec.Code)
	}
	rec := do(h, "POST", "/payments/"+p.ID+"/cancel", `{"reason":"test"}`)
	if rec.Code != 200 || !strings.Contains(rec.Body.String(), `"CANCELED"`) {
		t.Fatalf("cancel: %d %s", rec.Code, rec.Body)
	}
	if rec := do(h, "POST", "/payments/00000000-0000-0000-0000-999999999999/cancel", ""); rec.Code != 404 {
		t.Fatalf("cancel unknown: %d", rec.Code)
	}
}

func TestGatewayErrorStatus(t *testing.T) {
	cases := []struct {
		err  error
		want int
	}{
		{&juntosefaz.APIError{Status: 503, Code: "sandbox_unavailable"}, 503},
		{&juntosefaz.APIError{Status: 429, Code: "rate_limited"}, 503},
		{&juntosefaz.APIError{Status: 401, Code: "invalid_token"}, 502},
		{errors.New("connection refused"), 502},
	}
	for _, c := range cases {
		h := NewRouter(service.NewPaymentService(memory.New(), errGateway{c.err}), secret)
		rec := do(h, "POST", "/payments", validBody)
		if rec.Code != c.want {
			t.Errorf("%v: got %d, want %d", c.err, rec.Code, c.want)
		}
		if c.want == 503 && rec.Header().Get("Retry-After") == "" {
			t.Errorf("%v: missing Retry-After", c.err)
		}
	}
}

func TestWebhookAuth(t *testing.T) {
	h := newServer()
	body := `{"event_id":"e1","external_id":"x","status":"PAID"}`
	if rec := do(h, "POST", "/webhooks/payments", body); rec.Code != 401 {
		t.Fatalf("no token: %d", rec.Code)
	}
	if rec := do(h, "POST", "/webhooks/payments", body, "X-Webhook-Token", "wrong"); rec.Code != 401 {
		t.Fatalf("wrong token: %d", rec.Code)
	}
	if rec := do(h, "POST", "/webhooks/payments", body, "X-Webhook-Token", secret); rec.Code != 404 {
		t.Fatalf("valid token, unknown payment: %d", rec.Code)
	}
}
