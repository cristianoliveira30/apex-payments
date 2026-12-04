package service

import (
	"context"
	"errors"

	"apex-payments/internal/domain"
)

type WebhookInput struct {
	EventID    string        `json:"event_id"`
	ExternalID string        `json:"external_id"`
	Status     domain.Status `json:"status"`
}

type WebhookResult string

const (
	WebhookApplied   WebhookResult = "applied"
	WebhookDuplicate WebhookResult = "duplicate"
	WebhookIgnored   WebhookResult = "ignored" // valid event, but transition not allowed (e.g. out-of-order delivery)
)

// HandleWebhook applies a provider status notification exactly once per event_id.
func (s *PaymentService) HandleWebhook(ctx context.Context, in WebhookInput) (WebhookResult, error) {
	f := map[string]string{}
	if in.EventID == "" || len(in.EventID) > 128 {
		f["event_id"] = "required, max 128 characters"
	}
	if in.ExternalID == "" {
		f["external_id"] = "required"
	}
	if !in.Status.Valid() {
		f["status"] = "invalid status"
	}
	if len(f) > 0 {
		return "", &domain.ValidationError{Fields: f}
	}

	p, err := s.repo.GetByExternalID(ctx, in.ExternalID)
	if err != nil {
		return "", err
	}
	if p.Status != in.Status && !p.Status.CanTransitionTo(in.Status) {
		return WebhookIgnored, nil
	}
	switch err := s.repo.ApplyEvent(ctx, in.EventID, p.ID, p.Status, in.Status); {
	case err == nil:
		return WebhookApplied, nil
	case errors.Is(err, domain.ErrDuplicateEvent):
		return WebhookDuplicate, nil
	default:
		return "", err
	}
}
