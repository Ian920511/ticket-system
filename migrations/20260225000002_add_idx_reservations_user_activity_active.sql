-- +goose Up
CREATE INDEX IF NOT EXISTS idx_reservations_user_activity_active
    ON reservations (user_id, activity_id)
    WHERE status = 'active';

-- +goose Down
DROP INDEX IF EXISTS idx_reservations_user_activity_active;
