-- +goose Up
CREATE INDEX IF NOT EXISTS idx_reservations_user_active
    ON reservations (user_id, expires_at)
    WHERE status = 'active';

-- +goose Down
DROP INDEX IF EXISTS idx_reservations_user_active;
