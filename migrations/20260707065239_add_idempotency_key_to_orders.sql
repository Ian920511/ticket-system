-- +goose Up
-- +goose StatementBegin
ALTER TABLE orders
ADD COLUMN idempotency_key UUID UNIQUE;
-- +goose StatementEnd

-- +goose Down
-- +goose StatementBegin
ALTER TABLE orders
DROP COLUMN idempotency_key;
-- +goose StatementEnd
