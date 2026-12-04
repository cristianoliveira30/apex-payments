package service

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"testing"
	"time"

	"apex-payments/internal/domain"
	"apex-payments/internal/gateway/fake"
	"apex-payments/internal/repository/memory"
)

type failingGateway struct{}

func (failingGateway) CreateCharge(context.Context, domain.Payment) (domain.ChargeResult, error) {
	return domain.ChargeResult{}, errors.New("provider timeout")
}
func (failingGateway) GetCharge(context.Context, string) (domain.ChargeResult, error) {
	return domain.ChargeResult{}, errors.New("provider timeout")
}
func (failingGateway) CancelCharge(context.Context, string, string) (domain.ChargeResult, error) {
	return domain.ChargeResult{}, errors.New("provider timeout")
}
func (failingGateway) RefundCharge(context.Context, string, string) (domain.ChargeResult, error) {
	return domain.ChargeResult{}, errors.New("provider timeout")
}

func validInput() CreateInput {
	return CreateInput{AmountCents: 4990, Method: domain.MethodPix, CustomerName: "Maria", CustomerEmail: "maria@example.com"}
}

func newSvc(paidAfter time.Duration) (*PaymentService, *memory.Repo) {
	repo := memory.New()
	return NewPaymentService(repo, fake.New(paidAfter)), repo
}

func TestCreate(t *testing.T) {
	svc, _ := newSvc(time.Hour)
	p, created, err := svc.Create(context.Background(), validInput())
	if err != nil || !created {
		t.Fatalf("err=%v created=%v", err, created)
	}
	if p.Status != domain.StatusPending || p.ExternalID == "" || p.PixCopyPaste == "" {
		t.Fatalf("unexpected payment: %+v", p)
	}
}

func TestCreateValidation(t *testing.T) {
	svc, _ := newSvc(time.Hour)
	in := CreateInput{AmountCents: 0, Method: "DEBIT", CustomerName: " ", CustomerEmail: "nope"}
	_, _, err := svc.Create(context.Background(), in)
	var ve *domain.ValidationError
	if !errors.As(err, &ve) {
		t.Fatalf("want ValidationError, got %v", err)
	}
	for _, f := range []string{"amount_cents", "method", "customer_name", "customer_email"} {
		if _, ok := ve.Fields[f]; !ok {
			t.Errorf("missing field error %q", f)
		}
	}
}

func TestCreateIdempotent(t *testing.T) {
	svc, _ := newSvc(time.Hour)
	in := validInput()
	in.IdempotencyKey = "order-1"
	first, _, _ := svc.Create(context.Background(), in)
	second, created, err := svc.Create(context.Background(), in)
	if err != nil || created || second.ID != first.ID {
		t.Fatalf("retry should return original: err=%v created=%v ids=%s/%s", err, created, first.ID, second.ID)
	}
}

func TestCreateGatewayFailureMarksFailed(t *testing.T) {
	repo := memory.New()
	svc := NewPaymentService(repo, failingGateway{})
	_, _, err := svc.Create(context.Background(), validInput())
	if !errors.Is(err, domain.ErrGateway) {
		t.Fatalf("want ErrGateway, got %v", err)
	}
	list, _ := repo.List(context.Background(), domain.ListFilter{Limit: 10})
	if len(list) != 1 || list[0].Status != domain.StatusFailed {
		t.Fatalf("want one FAILED payment, got %+v", list)
	}
}

// countingGateway counts charges, to prove concurrent retries charge only once.
type countingGateway struct {
	*fake.Gateway // cancel/refund, unused here
	mu            sync.Mutex
	n             int
}

func (g *countingGateway) CreateCharge(context.Context, domain.Payment) (domain.ChargeResult, error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.n++
	return domain.ChargeResult{ExternalID: fmt.Sprintf("ch_%d", g.n), Status: domain.StatusPending}, nil
}
func (g *countingGateway) GetCharge(context.Context, string) (domain.ChargeResult, error) {
	return domain.ChargeResult{}, nil
}

func TestCancelAndRefund(t *testing.T) {
	ctx := context.Background()
	svc, _ := newSvc(time.Hour)

	pending, _, _ := svc.Create(ctx, validInput())
	if _, err := svc.Refund(ctx, pending.ID, ""); !errors.Is(err, domain.ErrInvalidTransition) {
		t.Fatalf("refund PENDING: want ErrInvalidTransition, got %v", err)
	}
	got, err := svc.Cancel(ctx, pending.ID, "customer gave up")
	if err != nil || got.Status != domain.StatusCanceled {
		t.Fatalf("cancel: %v %+v", err, got)
	}
	if _, err := svc.Cancel(ctx, pending.ID, ""); !errors.Is(err, domain.ErrInvalidTransition) {
		t.Fatalf("cancel twice: want ErrInvalidTransition, got %v", err)
	}

	paid, _, _ := svc.Create(ctx, validInput())
	_, _ = svc.HandleWebhook(ctx, WebhookInput{EventID: "e-paid", ExternalID: paid.ExternalID, Status: domain.StatusPaid})
	if _, err := svc.Cancel(ctx, paid.ID, ""); !errors.Is(err, domain.ErrInvalidTransition) {
		t.Fatalf("cancel PAID: want ErrInvalidTransition, got %v", err)
	}
	if got, err := svc.Refund(ctx, paid.ID, ""); err != nil || got.Status != domain.StatusRefunded {
		t.Fatalf("refund: %v %+v", err, got)
	}
}

// wrongStatusGateway answers cancel with a status other than CANCELED.
type wrongStatusGateway struct{ *fake.Gateway }

func (wrongStatusGateway) CancelCharge(_ context.Context, id, _ string) (domain.ChargeResult, error) {
	return domain.ChargeResult{ExternalID: id, Status: domain.StatusPending}, nil
}

func TestCancelGatewayFailureKeepsStatus(t *testing.T) {
	ctx := context.Background()
	for name, gw := range map[string]domain.PaymentGateway{
		"error":        failingGateway{},
		"wrong status": wrongStatusGateway{fake.New(time.Hour)},
	} {
		repo := memory.New()
		p := &domain.Payment{AmountCents: 1, Method: domain.MethodPix, Status: domain.StatusPending, ExternalID: "x"}
		_ = repo.Create(ctx, p)
		_, err := NewPaymentService(repo, gw).Cancel(ctx, p.ID, "")
		if !errors.Is(err, domain.ErrGateway) {
			t.Errorf("%s: want ErrGateway, got %v", name, err)
		}
		if got, _ := repo.GetByID(ctx, p.ID); got.Status != domain.StatusPending {
			t.Errorf("%s: status changed to %s", name, got.Status)
		}
	}
}

func TestCreateConcurrentSameKeyChargesOnce(t *testing.T) {
	gw := &countingGateway{}
	svc := NewPaymentService(memory.New(), gw)
	in := validInput()
	in.IdempotencyKey = "double-click"
	var wg sync.WaitGroup
	for range 20 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if _, _, err := svc.Create(context.Background(), in); err != nil {
				t.Error(err)
			}
		}()
	}
	wg.Wait()
	if gw.n != 1 {
		t.Fatalf("gateway charged %d times, want 1", gw.n)
	}
}

func TestSyncMarksPaid(t *testing.T) {
	svc, _ := newSvc(0)
	p, _, _ := svc.Create(context.Background(), validInput())
	got, err := svc.Sync(context.Background(), p.ID)
	if err != nil || got.Status != domain.StatusPaid {
		t.Fatalf("err=%v status=%v", err, got)
	}
}

func TestSyncIgnoresStaleGatewayStatus(t *testing.T) {
	ctx := context.Background()
	svc, _ := newSvc(time.Hour) // fake gateway still says PENDING
	p, _, _ := svc.Create(ctx, validInput())
	_, _ = svc.HandleWebhook(ctx, WebhookInput{EventID: "e1", ExternalID: p.ExternalID, Status: domain.StatusPaid})
	got, err := svc.Sync(ctx, p.ID)
	if err != nil || got.Status != domain.StatusPaid {
		t.Fatalf("want PAID kept, got err=%v payment=%+v", err, got)
	}
}

func TestGetNotFound(t *testing.T) {
	svc, _ := newSvc(time.Hour)
	if _, err := svc.Get(context.Background(), "missing"); !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("want ErrNotFound, got %v", err)
	}
}

func TestWebhook(t *testing.T) {
	ctx := context.Background()
	svc, repo := newSvc(time.Hour)
	p, _, _ := svc.Create(ctx, validInput())
	ev := WebhookInput{EventID: "e1", ExternalID: p.ExternalID, Status: domain.StatusPaid}

	if res, err := svc.HandleWebhook(ctx, ev); err != nil || res != WebhookApplied {
		t.Fatalf("first: res=%v err=%v", res, err)
	}
	if res, _ := svc.HandleWebhook(ctx, ev); res != WebhookDuplicate {
		t.Fatalf("replay: want duplicate, got %v", res)
	}
	old := WebhookInput{EventID: "e0", ExternalID: p.ExternalID, Status: domain.StatusPending}
	if res, _ := svc.HandleWebhook(ctx, old); res != WebhookIgnored {
		t.Fatalf("out of order: want ignored, got %v", res)
	}
	if got, _ := repo.GetByID(ctx, p.ID); got.Status != domain.StatusPaid {
		t.Fatalf("status should stay PAID, got %v", got.Status)
	}
}

func TestWebhookValidationAndUnknownPayment(t *testing.T) {
	svc, _ := newSvc(time.Hour)
	var ve *domain.ValidationError
	if _, err := svc.HandleWebhook(context.Background(), WebhookInput{}); !errors.As(err, &ve) {
		t.Fatalf("want ValidationError, got %v", err)
	}
	_, err := svc.HandleWebhook(context.Background(), WebhookInput{EventID: "e", ExternalID: "nope", Status: domain.StatusPaid})
	if !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("want ErrNotFound, got %v", err)
	}
}
