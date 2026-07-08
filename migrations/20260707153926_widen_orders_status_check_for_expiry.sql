-- +goose Up
-- +goose StatementBegin
ALTER TABLE orders
DROP CONSTRAINT orders_status_check;

ALTER TABLE orders
ADD CONSTRAINT orders_status_check
CHECK (status IN ('created', 'confirmed', 'pending_payment', 'paid', 'payment_failed', 'refunded', 'expired'));
-- +goose StatementEnd

-- +goose Down
-- +goose StatementBegin
ALTER TABLE orders
DROP CONSTRAINT orders_status_check;

ALTER TABLE orders
ADD CONSTRAINT orders_status_check
CHECK (status IN ('created', 'confirmed', 'pending_payment', 'paid', 'payment_failed', 'refunded'));
-- +goose StatementEnd
