package domain

import "context"

// PaymentGateway is the outbound port to the payment provider.
// Adapters: gateway/fake (local), and the real provider once credentials exist.
type PaymentGateway interface {
	CreateCharge(ctx context.Context, p Payment) (ChargeResult, error)
	GetCharge(ctx context.Context, externalID string) (ChargeResult, error)
	CancelCharge(ctx context.Context, externalID, reason string) (ChargeResult, error)
	RefundCharge(ctx context.Context, externalID, reason string) (ChargeResult, error)
}

type ChargeResult struct {
	ExternalID   string
	Status       Status
	PixCopyPaste string
}

// PaymentRepository is the outbound port to persistence.
type PaymentRepository interface {
	// Create returns ErrDuplicateKey if the idempotency key is already taken.
	Create(ctx context.Context, p *Payment) error
	// AttachCharge stores the gateway result on a payment created locally.
	AttachCharge(ctx context.Context, id string, c ChargeResult) error
	GetByID(ctx context.Context, id string) (*Payment, error)
	GetByIdempotencyKey(ctx context.Context, key string) (*Payment, error)
	List(ctx context.Context, f ListFilter) ([]Payment, error)
	UpdateStatus(ctx context.Context, id string, from, to Status) error
	GetByExternalID(ctx context.Context, externalID string) (*Payment, error)
	// ApplyEvent records the webhook event and changes the status atomically.
	// Returns ErrDuplicateEvent if the event was already processed.
	ApplyEvent(ctx context.Context, eventID, paymentID string, from, to Status) error
}

type ListFilter struct {
	Status Status
	Limit  int
	Offset int
}
