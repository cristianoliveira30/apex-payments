// Package fake is an in-memory PaymentGateway used until sandbox credentials exist.
// Charges start PENDING and become PAID after PaidAfter elapses.
package fake

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"sync"
	"time"

	"apex-payments/internal/domain"
)

type Gateway struct {
	PaidAfter time.Duration
	mu        sync.Mutex
	charges   map[string]time.Time
}

func New(paidAfter time.Duration) *Gateway {
	return &Gateway{PaidAfter: paidAfter, charges: map[string]time.Time{}}
}

func (g *Gateway) CreateCharge(_ context.Context, p domain.Payment) (domain.ChargeResult, error) {
	b := make([]byte, 8)
	_, _ = rand.Read(b)
	id := "fake_" + hex.EncodeToString(b)
	g.mu.Lock()
	g.charges[id] = time.Now()
	g.mu.Unlock()
	res := domain.ChargeResult{ExternalID: id, Status: domain.StatusPending}
	if p.Method == domain.MethodPix {
		res.PixCopyPaste = "00020126FAKEPIX" + id
	}
	return res, nil
}

func (g *Gateway) CancelCharge(_ context.Context, id, _ string) (domain.ChargeResult, error) {
	return domain.ChargeResult{ExternalID: id, Status: domain.StatusCanceled}, nil
}

func (g *Gateway) RefundCharge(_ context.Context, id, _ string) (domain.ChargeResult, error) {
	return domain.ChargeResult{ExternalID: id, Status: domain.StatusRefunded}, nil
}

func (g *Gateway) GetCharge(_ context.Context, id string) (domain.ChargeResult, error) {
	g.mu.Lock()
	created, ok := g.charges[id]
	g.mu.Unlock()
	if !ok {
		return domain.ChargeResult{}, errors.New("charge not found at gateway")
	}
	st := domain.StatusPending
	if time.Since(created) >= g.PaidAfter {
		st = domain.StatusPaid
	}
	return domain.ChargeResult{ExternalID: id, Status: st}, nil
}
