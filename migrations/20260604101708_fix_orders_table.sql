-- +goose Up

-- +goose StatementBegin
DROP INDEX IF EXISTS idx_orders_user_id;
-- +goose StatementEnd

-- +goose StatementBegin
ALTER TABLE orders
    ALTER COLUMN created_at TYPE TIMESTAMPTZ
    USING created_at AT TIME ZONE 'UTC';
-- +goose StatementEnd

-- +goose StatementBegin
ALTER TABLE orders
    ALTER COLUMN reservation_id SET NOT NULL;
-- +goose StatementEnd

-- +goose StatementBegin
ALTER TABLE orders
    ADD CONSTRAINT orders_status_check
    CHECK (status IN ('created', 'confirmed'));
-- +goose StatementEnd

-- +goose Down

-- +goose StatementBegin
ALTER TABLE orders DROP CONSTRAINT IF EXISTS orders_status_check;
-- +goose StatementEnd

-- +goose StatementBegin
ALTER TABLE orders ALTER COLUMN reservation_id DROP NOT NULL;
-- +goose StatementEnd

-- +goose StatementBegin
ALTER TABLE orders
    ALTER COLUMN created_at TYPE TIMESTAMP WITHOUT TIME ZONE
    USING created_at AT TIME ZONE 'UTC';
-- +goose StatementEnd

-- +goose StatementBegin
CREATE INDEX IF NOT EXISTS idx_orders_user_id ON orders(user_id);
-- +goose StatementEnd
