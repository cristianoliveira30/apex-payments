// Package service implements the use cases, depending only on domain ports.
package service

import (
	"context"
	"errors"
	"fmt"
	"net/mail"
	"strings"

	"apex-payments/internal/domain"
)

type PaymentService struct {
	repo    domain.PaymentRepository
	gateway domain.PaymentGateway
}

func NewPaymentService(r domain.PaymentRepository, g domain.PaymentGateway) *PaymentService {
	return &PaymentService{repo: r, gateway: g}
}

type CreateInput struct {
	AmountCents    int64         `json:"amount_cents"`
	Method         domain.Method `json:"method"`
	Description    string        `json:"description"`
	CustomerName   string        `json:"customer_name"`
	CustomerEmail  string        `json:"customer_email"`
	IdempotencyKey string        `json:"-"`
}

func (in CreateInput) validate() error {
	f := map[string]string{}
	if in.AmountCents <= 0 || in.AmountCents > 100_000_000 {
		f["amount_cents"] = "must be between 1 and 100000000"
	}
	if !in.Method.Valid() {
		f["method"] = "must be PIX, CREDIT_CARD or BOLETO"
	}
	if strings.TrimSpace(in.CustomerName) == "" {
		f["customer_name"] = "required"
	}
	if _, err := mail.ParseAddress(in.CustomerEmail); err != nil {
		f["customer_email"] = "invalid email"
	}
	if len(in.Description) > 255 {
		f["description"] = "max 255 characters"
	}
	if len(f) > 0 {
		return &domain.ValidationError{Fields: f}
	}
	return nil
}

// Create persists the payment as PENDING first, then registers it at the gateway.
// Saving first lets the UNIQUE idempotency key in the database decide which of two
// concurrent identical requests wins, so the gateway is charged at most once.
// Retrying with the same Idempotency-Key returns the original payment.
func (s *PaymentService) Create(ctx context.Context, in CreateInput) (*domain.Payment, bool, error) {
	if err := in.validate(); err != nil {
		return nil, false, err
	}
	if in.IdempotencyKey != "" {
		if p, err := s.repo.GetByIdempotencyKey(ctx, in.IdempotencyKey); err == nil {
			return p, false, nil
		} else if !errors.Is(err, domain.ErrNotFound) {
			return nil, false, err
		}
	}

	p := &domain.Payment{
		IdempotencyKey: in.IdempotencyKey,
		AmountCents:    in.AmountCents,
		Method:         in.Method,
		Status:         domain.StatusPending,
		Description:    strings.TrimSpace(in.Description),
		CustomerName:   strings.TrimSpace(in.CustomerName),
		CustomerEmail:  in.CustomerEmail,
	}
	if err := s.repo.Create(ctx, p); errors.Is(err, domain.ErrDuplicateKey) {
		// lost the race to a concurrent request with the same key
		existing, err := s.repo.GetByIdempotencyKey(ctx, in.IdempotencyKey)
		return existing, false, err
	} else if err != nil {
		return nil, false, err
	}

	res, err := s.gateway.CreateCharge(ctx, *p)
	if err != nil {
		if uerr := s.repo.UpdateStatus(ctx, p.ID, domain.StatusPending, domain.StatusFailed); uerr != nil {
			return nil, false, errors.Join(fmt.Errorf("%w: %w", domain.ErrGateway, err), uerr)
		}
		return nil, false, fmt.Errorf("%w: %w", domain.ErrGateway, err)
	}
	if err := s.repo.AttachCharge(ctx, p.ID, res); err != nil {
		return nil, false, err
	}
	saved, err := s.repo.GetByID(ctx, p.ID)
	return saved, true, err
}

func (s *PaymentService) Get(ctx context.Context, id string) (*domain.Payment, error) {
	return s.repo.GetByID(ctx, id)
}

func (s *PaymentService) List(ctx context.Context, f domain.ListFilter) ([]domain.Payment, error) {
	if f.Limit <= 0 || f.Limit > 100 {
		f.Limit = 20
	}
	return s.repo.List(ctx, f)
}

// Cancel cancels a PENDING payment at the gateway, then locally.
func (s *PaymentService) Cancel(ctx context.Context, id, reason string) (*domain.Payment, error) {
	return s.gatewayAction(ctx, id, domain.StatusCanceled, reason, s.gateway.CancelCharge)
}

// Refund refunds a PAID payment at the gateway, then locally.
func (s *PaymentService) Refund(ctx context.Context, id, reason string) (*domain.Payment, error) {
	return s.gatewayAction(ctx, id, domain.StatusRefunded, reason, s.gateway.RefundCharge)
}

// gatewayAction checks the transition locally before calling the provider, so an
// invalid request (e.g. refunding a PENDING payment) never reaches the gateway.
// The staging API does not validate transitions itself, so this check is ours.
func (s *PaymentService) gatewayAction(ctx context.Context, id string, target domain.Status, reason string,
	call func(ctx context.Context, externalID, reason string) (domain.ChargeResult, error)) (*domain.Payment, error) {
	if len(reason) > 255 {
		return nil, &domain.ValidationError{Fields: map[string]string{"reason": "max 255 characters"}}
	}
	p, err := s.repo.GetByID(ctx, id)
	if err != nil {
		return nil, err
	}
	if !p.Status.CanTransitionTo(target) || p.ExternalID == "" {
		return nil, fmt.Errorf("%w: cannot go from %s to %s", domain.ErrInvalidTransition, p.Status, target)
	}
	res, err := call(ctx, p.ExternalID, reason)
	if err != nil {
		return nil, fmt.Errorf("%w: %w", domain.ErrGateway, err)
	}
	if res.Status != target {
		return nil, fmt.Errorf("%w: gateway answered %s, expected %s", domain.ErrGateway, res.Status, target)
	}
	if err := s.repo.UpdateStatus(ctx, p.ID, p.Status, target); err != nil {
		return nil, err
	}
	return s.repo.GetByID(ctx, id)
}

// Sync pulls the current status from the gateway and applies it if the transition is valid.
func (s *PaymentService) Sync(ctx context.Context, id string) (*domain.Payment, error) {
	p, err := s.repo.GetByID(ctx, id)
	if err != nil {
		return nil, err
	}
	res, err := s.gateway.GetCharge(ctx, p.ExternalID)
	if err != nil {
		return nil, fmt.Errorf("%w: %w", domain.ErrGateway, err)
	}
	// A stale gateway answer (e.g. PENDING after a webhook already set PAID)
	// is ignored, the same way the webhook handler ignores out-of-order events.
	if res.Status == p.Status || !p.Status.CanTransitionTo(res.Status) {
		return p, nil
	}
	if err := s.repo.UpdateStatus(ctx, p.ID, p.Status, res.Status); err != nil {
		return nil, err
	}
	return s.repo.GetByID(ctx, id)
}
