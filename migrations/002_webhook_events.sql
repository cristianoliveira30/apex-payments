CREATE TABLE IF NOT EXISTS webhook_events (
    event_id    text PRIMARY KEY,
    payment_id  uuid NOT NULL REFERENCES payments (id),
    status      text NOT NULL,
    received_at timestamptz NOT NULL DEFAULT now()
);
