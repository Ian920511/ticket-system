-- +goose Up
-- +goose StatementBegin
CREATE INDEX IF NOT EXISTS idx_reservations_active_expires_at
ON reservations (expires_at)
WHERE status = 'active';
-- +goose StatementEnd

-- +goose Down
-- +goose StatementBegin
DROP INDEX IF EXISTS idx_reservations_active_expires_at;
-- +goose StatementEnd
