package postgres

// Integration tests: run only when DATABASE_URL points to a migrated database.
// See the "Testes" section of the README for the command.

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"os"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"

	"apex-payments/internal/domain"
)

func newRepo(t *testing.T) *Repo {
	url := os.Getenv("DATABASE_URL")
	if url == "" {
		t.Skip("DATABASE_URL not set")
	}
	db, err := pgxpool.New(context.Background(), url)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(db.Close)
	return New(db)
}

func uniq(prefix string) string {
	b := make([]byte, 6)
	_, _ = rand.Read(b)
	return prefix + hex.EncodeToString(b)
}

func newPayment(t *testing.T, r *Repo, key string) *domain.Payment {
	p := &domain.Payment{IdempotencyKey: key, AmountCents: 100, Method: domain.MethodPix,
		Status: domain.StatusPending, CustomerName: "T", CustomerEmail: "t@example.com"}
	if err := r.Create(context.Background(), p); err != nil {
		t.Fatal(err)
	}
	if err := r.AttachCharge(context.Background(), p.ID, domain.ChargeResult{ExternalID: uniq("ext_"), Status: domain.StatusPending}); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestDuplicateIdempotencyKey(t *testing.T) {
	r := newRepo(t)
	key := uniq("key_")
	newPayment(t, r, key)
	err := r.Create(context.Background(), &domain.Payment{IdempotencyKey: key, AmountCents: 1, Method: domain.MethodPix,
		Status: domain.StatusPending, CustomerName: "T", CustomerEmail: "t@example.com"})
	if !errors.Is(err, domain.ErrDuplicateKey) {
		t.Fatalf("want ErrDuplicateKey, got %v", err)
	}
}

func TestApplyEventIsAtomic(t *testing.T) {
	ctx := context.Background()
	r := newRepo(t)
	p := newPayment(t, r, "")

	// Wrong "from": the UPDATE matches no row, so the event insert must roll back.
	ev := uniq("evt_")
	if err := r.ApplyEvent(ctx, ev, p.ID, domain.StatusPaid, domain.StatusRefunded); !errors.Is(err, domain.ErrInvalidTransition) {
		t.Fatalf("want ErrInvalidTransition, got %v", err)
	}
	// Same event id must now be accepted, proving it was not recorded.
	if err := r.ApplyEvent(ctx, ev, p.ID, domain.StatusPending, domain.StatusPaid); err != nil {
		t.Fatalf("event should have been rolled back: %v", err)
	}
	if err := r.ApplyEvent(ctx, ev, p.ID, domain.StatusPending, domain.StatusPaid); !errors.Is(err, domain.ErrDuplicateEvent) {
		t.Fatalf("replay: want ErrDuplicateEvent, got %v", err)
	}
	got, _ := r.GetByID(ctx, p.ID)
	if got.Status != domain.StatusPaid {
		t.Fatalf("status = %s, want PAID", got.Status)
	}
}
