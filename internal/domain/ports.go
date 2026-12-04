package domain

import "context"

// PaymentGateway is the outbound port to the payment provider.
// Adapters: gateway/fake (local), and the real provider once credentials exist.
type PaymentGateway interface {
	CreateCharge(ctx context.Context, p Payment) (ChargeResult, error)
	GetCharge(ctx context.Context, externalID string) (ChargeResult, error)
}

type ChargeResult struct {
	ExternalID   string
	Status       Status
	PixCopyPaste string
}

// PaymentRepository is the outbound port to persistence.
type PaymentRepository interface {
	Create(ctx context.Context, p *Payment) error
	GetByID(ctx context.Context, id string) (*Payment, error)
	GetByIdempotencyKey(ctx context.Context, key string) (*Payment, error)
	List(ctx context.Context, f ListFilter) ([]Payment, error)
	UpdateStatus(ctx context.Context, id string, from, to Status) error
}

type ListFilter struct {
	Status Status
	Limit  int
	Offset int
}
