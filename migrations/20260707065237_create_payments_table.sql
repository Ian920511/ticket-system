-- +goose Up
-- +goose StatementBegin
CREATE TABLE payments (
    id                  BIGSERIAL PRIMARY KEY,
    order_id            BIGINT NOT NULL REFERENCES orders(id),
    provider            TEXT NOT NULL,
    provider_payment_id TEXT NOT NULL UNIQUE,
    amount_cents        BIGINT NOT NULL CHECK (amount_cents >= 0),
    status              TEXT NOT NULL CHECK (status IN ('succeeded', 'failed', 'refunded')),
    created_at          TIMESTAMPTZ NOT NULL DEFAULT now()
);
-- +goose StatementEnd

-- +goose StatementBegin
CREATE INDEX idx_payments_order_id ON payments(order_id);
-- +goose StatementEnd

-- +goose Down
-- +goose StatementBegin
DROP TABLE payments;
-- +goose StatementEnd
