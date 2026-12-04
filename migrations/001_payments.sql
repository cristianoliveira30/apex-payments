CREATE TABLE IF NOT EXISTS payments (
    id              uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    external_id     text UNIQUE,
    idempotency_key text UNIQUE,
    amount_cents    bigint NOT NULL CHECK (amount_cents > 0),
    method          text NOT NULL CHECK (method IN ('PIX', 'CREDIT_CARD', 'BOLETO')),
    status          text NOT NULL CHECK (status IN ('PENDING', 'PAID', 'FAILED', 'CANCELED', 'REFUNDED')),
    description     text NOT NULL DEFAULT '',
    customer_name   text NOT NULL,
    customer_email  text NOT NULL,
    pix_copy_paste  text,
    created_at      timestamptz NOT NULL DEFAULT now(),
    updated_at      timestamptz NOT NULL DEFAULT now()
);

CREATE INDEX IF NOT EXISTS payments_status_created_idx ON payments (status, created_at DESC);
