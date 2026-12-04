// Package memory is an in-memory PaymentRepository, used in tests.
package memory

import (
	"context"
	"fmt"
	"sort"
	"sync"
	"time"

	"apex-payments/internal/domain"
)

type Repo struct {
	mu       sync.Mutex
	seq      int
	payments map[string]domain.Payment
	events   map[string]bool
}

func New() *Repo {
	return &Repo{payments: map[string]domain.Payment{}, events: map[string]bool{}}
}

func (r *Repo) Create(_ context.Context, p *domain.Payment) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, e := range r.payments {
		if p.IdempotencyKey != "" && e.IdempotencyKey == p.IdempotencyKey {
			return domain.ErrDuplicateKey
		}
	}
	r.seq++
	p.ID = fmt.Sprintf("00000000-0000-0000-0000-%012d", r.seq)
	p.CreatedAt = time.Now().Add(time.Duration(r.seq) * time.Millisecond)
	p.UpdatedAt = p.CreatedAt
	r.payments[p.ID] = *p
	return nil
}

func (r *Repo) AttachCharge(_ context.Context, id string, c domain.ChargeResult) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	p, ok := r.payments[id]
	if !ok {
		return domain.ErrNotFound
	}
	p.ExternalID, p.PixCopyPaste, p.Status, p.UpdatedAt = c.ExternalID, c.PixCopyPaste, c.Status, time.Now()
	r.payments[id] = p
	return nil
}

func (r *Repo) find(match func(domain.Payment) bool) (*domain.Payment, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, p := range r.payments {
		if match(p) {
			return &p, nil
		}
	}
	return nil, domain.ErrNotFound
}

func (r *Repo) GetByID(_ context.Context, id string) (*domain.Payment, error) {
	return r.find(func(p domain.Payment) bool { return p.ID == id })
}

func (r *Repo) GetByIdempotencyKey(_ context.Context, k string) (*domain.Payment, error) {
	return r.find(func(p domain.Payment) bool { return k != "" && p.IdempotencyKey == k })
}

func (r *Repo) GetByExternalID(_ context.Context, id string) (*domain.Payment, error) {
	return r.find(func(p domain.Payment) bool { return p.ExternalID == id })
}

func (r *Repo) List(_ context.Context, f domain.ListFilter) ([]domain.Payment, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := []domain.Payment{}
	for _, p := range r.payments {
		if f.Status == "" || p.Status == f.Status {
			out = append(out, p)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].CreatedAt.After(out[j].CreatedAt) })
	if f.Offset >= len(out) {
		return []domain.Payment{}, nil
	}
	out = out[f.Offset:]
	if len(out) > f.Limit {
		out = out[:f.Limit]
	}
	return out, nil
}

func (r *Repo) UpdateStatus(_ context.Context, id string, from, to domain.Status) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	p, ok := r.payments[id]
	if !ok || p.Status != from {
		return domain.ErrInvalidTransition
	}
	p.Status, p.UpdatedAt = to, time.Now()
	r.payments[id] = p
	return nil
}

func (r *Repo) ApplyEvent(ctx context.Context, eventID, id string, from, to domain.Status) error {
	r.mu.Lock()
	if r.events[eventID] {
		r.mu.Unlock()
		return domain.ErrDuplicateEvent
	}
	r.mu.Unlock()
	if from != to {
		if err := r.UpdateStatus(ctx, id, from, to); err != nil {
			return err
		}
	}
	r.mu.Lock()
	r.events[eventID] = true
	r.mu.Unlock()
	return nil
}
