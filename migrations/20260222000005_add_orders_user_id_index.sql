-- +goose Up
-- +goose StatementBegin
CREATE INDEX idx_orders_user_id ON orders (user_id);
-- +goose StatementEnd

-- +goose Down
-- +goose StatementBegin
DROP INDEX IF EXISTS idx_orders_user_id;
-- +goose StatementEnd
