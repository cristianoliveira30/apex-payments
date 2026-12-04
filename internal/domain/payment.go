// Package domain holds the core business types. It has no external dependencies.
package domain

import (
	"errors"
	"time"
)

type Status string

const (
	StatusPending  Status = "PENDING"
	StatusPaid     Status = "PAID"
	StatusFailed   Status = "FAILED"
	StatusCanceled Status = "CANCELED"
	StatusRefunded Status = "REFUNDED"
)

type Method string

const (
	MethodPix        Method = "PIX"
	MethodCreditCard Method = "CREDIT_CARD"
	MethodBoleto     Method = "BOLETO"
)

func (s Status) Valid() bool {
	switch s {
	case StatusPending, StatusPaid, StatusFailed, StatusCanceled, StatusRefunded:
		return true
	}
	return false
}

func (m Method) Valid() bool {
	return m == MethodPix || m == MethodCreditCard || m == MethodBoleto
}

// allowed lists the valid state transitions; anything else is rejected.
var allowed = map[Status][]Status{
	StatusPending: {StatusPaid, StatusFailed, StatusCanceled},
	StatusPaid:    {StatusRefunded},
}

func (s Status) CanTransitionTo(next Status) bool {
	for _, n := range allowed[s] {
		if n == next {
			return true
		}
	}
	return false
}

type Payment struct {
	ID             string    `json:"id"`
	ExternalID     string    `json:"external_id,omitempty"`
	IdempotencyKey string    `json:"-"`
	AmountCents    int64     `json:"amount_cents"`
	Method         Method    `json:"method"`
	Status         Status    `json:"status"`
	Description    string    `json:"description"`
	CustomerName   string    `json:"customer_name"`
	CustomerEmail  string    `json:"customer_email"`
	PixCopyPaste   string    `json:"pix_copy_paste,omitempty"`
	CreatedAt      time.Time `json:"created_at"`
	UpdatedAt      time.Time `json:"updated_at"`
}

var (
	ErrNotFound          = errors.New("payment not found")
	ErrInvalidTransition = errors.New("invalid status transition")
	ErrGateway           = errors.New("payment gateway error")
	ErrDuplicateEvent    = errors.New("event already processed")
	ErrDuplicateKey      = errors.New("idempotency key already used")
)

// ValidationError carries field-level messages for 422 responses.
type ValidationError struct{ Fields map[string]string }

func (e *ValidationError) Error() string { return "validation failed" }
