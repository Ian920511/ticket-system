-- +goose Up
-- +goose StatementBegin
CREATE INDEX IF NOT EXISTS idx_reservations_activity_status
ON reservations (activity_id, status);
-- +goose StatementEnd

-- +goose Down
-- +goose StatementBegin
DROP INDEX IF EXISTS idx_reservations_activity_status;
-- +goose StatementEnd
