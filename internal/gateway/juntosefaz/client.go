// Package juntosefaz is the PaymentGateway adapter for the Juntos Se Faz API v1.
// Docs: https://www.juntosefaz.com.br/gateway/docs
//
// Notes on the staging environment (from the docs):
//   - operations are simulated and nothing is persisted, so GET /payments/:id
//     always answers "pending" for any id;
//   - amounts are decimal BRL (39.9), not cents;
//   - there is no idempotency header, so POST is never retried here.
package juntosefaz

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"apex-payments/internal/domain"
)

const DefaultBaseURL = "https://www.juntosefaz.com.br/gateway/api/v1"

type Client struct {
	baseURL string
	token   string
	http    *http.Client
}

func New(baseURL, token string) *Client {
	return &Client{
		baseURL: strings.TrimRight(baseURL, "/"),
		token:   token,
		http:    &http.Client{Timeout: 10 * time.Second},
	}
}

// APIError is a non-2xx answer from the provider. Retryable tells the caller
// whether trying again later can succeed (rate limit, provider outage).
type APIError struct {
	Status int
	Code   string
}

func (e *APIError) Error() string { return fmt.Sprintf("juntosefaz: http %d: %s", e.Status, e.Code) }

func (e *APIError) Retryable() bool { return e.Status == http.StatusTooManyRequests || e.Status >= 500 }

type chargeRequest struct {
	Amount      json.Number `json:"amount"`
	Currency    string      `json:"currency"`
	Reference   string      `json:"reference"`
	Method      string      `json:"method"`
	Description string      `json:"description,omitempty"`
	Name        string      `json:"name"`
	Email       string      `json:"email"`
}

type chargeResponse struct {
	ID      string `json:"id"`
	Status  string `json:"status"`
	PixCode string `json:"pix_code"`
}

func (c *Client) CreateCharge(ctx context.Context, p domain.Payment) (domain.ChargeResult, error) {
	body := chargeRequest{
		Amount:      centsToDecimal(p.AmountCents),
		Currency:    "BRL",
		Reference:   p.ID, // our id, so the charge can be traced back to us
		Method:      strings.ToLower(string(p.Method)),
		Description: p.Description,
		Name:        p.CustomerName,
		Email:       p.CustomerEmail,
	}
	var res chargeResponse
	if err := c.do(ctx, http.MethodPost, "/payments", body, &res); err != nil {
		return domain.ChargeResult{}, err
	}
	return toResult(res)
}

func (c *Client) GetCharge(ctx context.Context, externalID string) (domain.ChargeResult, error) {
	var res chargeResponse
	if err := c.do(ctx, http.MethodGet, "/payments/"+url.PathEscape(externalID), nil, &res); err != nil {
		return domain.ChargeResult{}, err
	}
	return toResult(res)
}

type actionRequest struct {
	Reason string `json:"reason,omitempty"`
}

// CancelCharge calls POST /payments/:id/cancel.
func (c *Client) CancelCharge(ctx context.Context, externalID, reason string) (domain.ChargeResult, error) {
	return c.action(ctx, externalID, "cancel", reason)
}

// RefundCharge calls POST /payments/:id/refund.
func (c *Client) RefundCharge(ctx context.Context, externalID, reason string) (domain.ChargeResult, error) {
	return c.action(ctx, externalID, "refund", reason)
}

func (c *Client) action(ctx context.Context, externalID, action, reason string) (domain.ChargeResult, error) {
	var res chargeResponse
	path := "/payments/" + url.PathEscape(externalID) + "/" + action
	if err := c.do(ctx, http.MethodPost, path, actionRequest{Reason: reason}, &res); err != nil {
		return domain.ChargeResult{}, err
	}
	return toResult(res)
}

func toResult(r chargeResponse) (domain.ChargeResult, error) {
	if r.ID == "" {
		return domain.ChargeResult{}, errors.New("juntosefaz: response without id")
	}
	st, err := mapStatus(r.Status)
	if err != nil {
		return domain.ChargeResult{}, err
	}
	return domain.ChargeResult{ExternalID: r.ID, Status: st, PixCopyPaste: r.PixCode}, nil
}

// mapStatus translates provider statuses. Unknown values are an error rather
// than a guess: marking a payment PAID by mistake is worse than failing loudly.
func mapStatus(s string) (domain.Status, error) {
	switch strings.ToLower(s) {
	case "pending", "processing", "authorized":
		return domain.StatusPending, nil
	case "approved", "paid", "captured", "confirmed":
		return domain.StatusPaid, nil
	case "declined", "failed", "expired":
		return domain.StatusFailed, nil
	case "cancelled", "canceled":
		return domain.StatusCanceled, nil
	case "refunded":
		return domain.StatusRefunded, nil
	}
	return "", fmt.Errorf("juntosefaz: unknown status %q", s)
}

// centsToDecimal formats integer cents as an exact decimal (4990 -> 49.90),
// avoiding float rounding on the way out.
func centsToDecimal(cents int64) json.Number {
	return json.Number(fmt.Sprintf("%d.%02d", cents/100, cents%100))
}

func (c *Client) do(ctx context.Context, method, path string, in, out any) error {
	var body io.Reader
	if in != nil {
		b, err := json.Marshal(in)
		if err != nil {
			return err
		}
		body = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, c.baseURL+path, body)
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+c.token)
	req.Header.Set("Accept", "application/json")
	if in != nil {
		req.Header.Set("Content-Type", "application/json")
	}

	resp, err := c.http.Do(req)
	if err != nil {
		return fmt.Errorf("juntosefaz: %s %s: %w", method, path, err)
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return fmt.Errorf("juntosefaz: read body: %w", err)
	}
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		var e struct {
			Error string `json:"error"`
		}
		_ = json.Unmarshal(raw, &e)
		if e.Error == "" {
			e.Error = http.StatusText(resp.StatusCode)
		}
		return &APIError{Status: resp.StatusCode, Code: e.Error}
	}
	if err := json.Unmarshal(raw, out); err != nil {
		return fmt.Errorf("juntosefaz: decode response: %w", err)
	}
	return nil
}
