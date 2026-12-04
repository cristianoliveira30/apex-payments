// Package postgres implements domain.PaymentRepository with pgx and plain SQL.
package postgres

import (
	"context"
	"errors"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"apex-payments/internal/domain"
)

type Repo struct{ db *pgxpool.Pool }

func New(db *pgxpool.Pool) *Repo { return &Repo{db: db} }

const cols = `id, coalesce(external_id,''), coalesce(idempotency_key,''), amount_cents, method, status,
	description, customer_name, customer_email, coalesce(pix_copy_paste,''), created_at, updated_at`

func scan(row pgx.Row) (*domain.Payment, error) {
	var p domain.Payment
	err := row.Scan(&p.ID, &p.ExternalID, &p.IdempotencyKey, &p.AmountCents, &p.Method, &p.Status,
		&p.Description, &p.CustomerName, &p.CustomerEmail, &p.PixCopyPaste, &p.CreatedAt, &p.UpdatedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, domain.ErrNotFound
	}
	return &p, err
}

func (r *Repo) Create(ctx context.Context, p *domain.Payment) error {
	row := r.db.QueryRow(ctx, `INSERT INTO payments
		(external_id, idempotency_key, amount_cents, method, status, description, customer_name, customer_email, pix_copy_paste)
		VALUES ($1, nullif($2,''), $3, $4, $5, $6, $7, $8, nullif($9,''))
		RETURNING `+cols,
		p.ExternalID, p.IdempotencyKey, p.AmountCents, p.Method, p.Status, p.Description, p.CustomerName, p.CustomerEmail, p.PixCopyPaste)
	saved, err := scan(row)
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) && pgErr.Code == "23505" && pgErr.ConstraintName == "payments_idempotency_key_key" {
		return domain.ErrDuplicateKey
	}
	if err != nil {
		return err
	}
	*p = *saved
	return nil
}

func (r *Repo) AttachCharge(ctx context.Context, id string, c domain.ChargeResult) error {
	_, err := r.db.Exec(ctx, `UPDATE payments SET external_id = $2, pix_copy_paste = nullif($3,''), status = $4, updated_at = now()
		WHERE id = $1`, id, c.ExternalID, c.PixCopyPaste, c.Status)
	return err
}

func (r *Repo) GetByID(ctx context.Context, id string) (*domain.Payment, error) {
	return scan(r.db.QueryRow(ctx, `SELECT `+cols+` FROM payments WHERE id = $1`, id))
}

func (r *Repo) GetByIdempotencyKey(ctx context.Context, key string) (*domain.Payment, error) {
	return scan(r.db.QueryRow(ctx, `SELECT `+cols+` FROM payments WHERE idempotency_key = $1`, key))
}

func (r *Repo) List(ctx context.Context, f domain.ListFilter) ([]domain.Payment, error) {
	rows, err := r.db.Query(ctx, `SELECT `+cols+` FROM payments
		WHERE ($1 = '' OR status = $1) ORDER BY created_at DESC LIMIT $2 OFFSET $3`,
		string(f.Status), f.Limit, f.Offset)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []domain.Payment{}
	for rows.Next() {
		p, err := scan(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, *p)
	}
	return out, rows.Err()
}

func (r *Repo) GetByExternalID(ctx context.Context, externalID string) (*domain.Payment, error) {
	return scan(r.db.QueryRow(ctx, `SELECT `+cols+` FROM payments WHERE external_id = $1`, externalID))
}

func (r *Repo) ApplyEvent(ctx context.Context, eventID, paymentID string, from, to domain.Status) error {
	return pgx.BeginFunc(ctx, r.db, func(tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, `INSERT INTO webhook_events (event_id, payment_id, status) VALUES ($1, $2, $3)
			ON CONFLICT (event_id) DO NOTHING`, eventID, paymentID, to)
		if err != nil {
			return err
		}
		if tag.RowsAffected() == 0 {
			return domain.ErrDuplicateEvent
		}
		if from == to {
			return nil
		}
		tag, err = tx.Exec(ctx, `UPDATE payments SET status = $3, updated_at = now() WHERE id = $1 AND status = $2`, paymentID, from, to)
		if err != nil {
			return err
		}
		if tag.RowsAffected() == 0 {
			return domain.ErrInvalidTransition // rolls back the event insert
		}
		return nil
	})
}

// UpdateStatus uses optimistic locking on the previous status to avoid lost updates.
func (r *Repo) UpdateStatus(ctx context.Context, id string, from, to domain.Status) error {
	tag, err := r.db.Exec(ctx, `UPDATE payments SET status = $3, updated_at = now() WHERE id = $1 AND status = $2`, id, from, to)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return domain.ErrInvalidTransition
	}
	return nil
}
