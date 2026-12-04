package juntosefaz

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"apex-payments/internal/domain"
)

var payment = domain.Payment{ID: "pay-1", AmountCents: 4990, Method: domain.MethodPix, CustomerName: "Maria", CustomerEmail: "m@example.com"}

func server(t *testing.T, h http.HandlerFunc) *Client {
	s := httptest.NewServer(h)
	t.Cleanup(s.Close)
	return New(s.URL, "tok")
}

func TestCreateChargeSendsContractAndMapsResponse(t *testing.T) {
	c := server(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "POST" || r.URL.Path != "/payments" {
			t.Errorf("got %s %s", r.Method, r.URL.Path)
		}
		if r.Header.Get("Authorization") != "Bearer tok" {
			t.Errorf("missing bearer token")
		}
		raw, _ := io.ReadAll(r.Body)
		var body map[string]any
		_ = json.Unmarshal(raw, &body)
		if body["amount"] != 49.9 || body["method"] != "pix" || body["reference"] != "pay-1" || body["currency"] != "BRL" {
			t.Errorf("unexpected body: %s", raw)
		}
		if _, ok := body["status"]; ok {
			t.Errorf("must not send status: it forces a simulated result")
		}
		w.WriteHeader(201)
		_, _ = w.Write([]byte(`{"id":"payments_abc","status":"pending","pix_code":"SIMULATED_PIX"}`))
	})
	res, err := c.CreateCharge(context.Background(), payment)
	if err != nil {
		t.Fatal(err)
	}
	if res.ExternalID != "payments_abc" || res.Status != domain.StatusPending || res.PixCopyPaste != "SIMULATED_PIX" {
		t.Fatalf("unexpected result: %+v", res)
	}
}

func TestCentsToDecimal(t *testing.T) {
	for cents, want := range map[int64]string{1: "0.01", 10: "0.10", 4990: "49.90", 100000: "1000.00"} {
		if got := string(centsToDecimal(cents)); got != want {
			t.Errorf("%d: got %s, want %s", cents, got, want)
		}
	}
}

func TestStatusMapping(t *testing.T) {
	cases := map[string]domain.Status{
		"pending": domain.StatusPending, "approved": domain.StatusPaid, "declined": domain.StatusFailed,
		"failed": domain.StatusFailed, "cancelled": domain.StatusCanceled, "refunded": domain.StatusRefunded,
	}
	for in, want := range cases {
		if got, err := mapStatus(in); err != nil || got != want {
			t.Errorf("%s: got %s, %v", in, got, err)
		}
	}
	if _, err := mapStatus("weird"); err == nil {
		t.Error("unknown status must be an error, not a guess")
	}
}

func TestErrors(t *testing.T) {
	cases := []struct {
		status    int
		body      string
		code      string
		retryable bool
	}{
		{401, `{"error":"invalid_token"}`, "invalid_token", false},
		{422, `{"error":"invalid_amount"}`, "invalid_amount", false},
		{429, `rate limited`, "Too Many Requests", true},
		{503, `{"error":"sandbox_unavailable"}`, "sandbox_unavailable", true},
	}
	for _, tc := range cases {
		c := server(t, func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(tc.status)
			_, _ = w.Write([]byte(tc.body))
		})
		_, err := c.CreateCharge(context.Background(), payment)
		var apiErr *APIError
		if !errors.As(err, &apiErr) || apiErr.Code != tc.code || apiErr.Retryable() != tc.retryable {
			t.Errorf("status %d: got %v", tc.status, err)
		}
	}
}

func TestUnknownStatusAndMissingIDAreErrors(t *testing.T) {
	for _, body := range []string{`{"id":"x","status":"weird"}`, `{"status":"pending"}`, `not json`} {
		c := server(t, func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte(body)) })
		if _, err := c.GetCharge(context.Background(), "x"); err == nil {
			t.Errorf("body %s: want error", body)
		}
	}
}

func TestGetChargeEscapesID(t *testing.T) {
	c := server(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.EscapedPath() != "/payments/a%2Fb" {
			t.Errorf("path not escaped: %s", r.URL.EscapedPath())
		}
		_, _ = w.Write([]byte(`{"id":"a/b","status":"approved"}`))
	})
	if res, err := c.GetCharge(context.Background(), "a/b"); err != nil || res.Status != domain.StatusPaid {
		t.Fatalf("%+v %v", res, err)
	}
}

func TestCancelAndRefundCallDocumentedRoutes(t *testing.T) {
	for action, want := range map[string]domain.Status{"cancel": domain.StatusCanceled, "refund": domain.StatusRefunded} {
		c := server(t, func(w http.ResponseWriter, r *http.Request) {
			if r.Method != "POST" || r.URL.Path != "/payments/payments_abc/"+action {
				t.Errorf("got %s %s", r.Method, r.URL.Path)
			}
			raw, _ := io.ReadAll(r.Body)
			if string(raw) != `{"reason":"teste"}` {
				t.Errorf("body: %s", raw)
			}
			status := map[string]string{"cancel": "cancelled", "refund": "refunded"}[action]
			_, _ = w.Write([]byte(`{"id":"payments_abc","status":"` + status + `"}`))
		})
		call := c.CancelCharge
		if action == "refund" {
			call = c.RefundCharge
		}
		res, err := call(context.Background(), "payments_abc", "teste")
		if err != nil || res.Status != want {
			t.Errorf("%s: %+v %v", action, res, err)
		}
	}
}

func TestTimeout(t *testing.T) {
	c := server(t, func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-r.Context().Done():
		case <-time.After(time.Second):
		}
	})
	c.http.Timeout = 50 * time.Millisecond
	if _, err := c.CreateCharge(context.Background(), payment); err == nil {
		t.Fatal("want timeout error")
	}
}
