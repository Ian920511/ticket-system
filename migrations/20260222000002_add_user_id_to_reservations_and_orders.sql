-- +goose Up
ALTER TABLE reservations ADD COLUMN user_id UUID NOT NULL REFERENCES users(id);
ALTER TABLE orders ADD COLUMN user_id UUID NOT NULL REFERENCES users(id);

CREATE UNIQUE INDEX idx_reservations_user_activity_confirmed
  ON reservations (user_id, activity_id)
  WHERE status = 'confirmed';

-- +goose Down
DROP INDEX IF EXISTS idx_reservations_user_activity_confirmed;
ALTER TABLE reservations DROP COLUMN IF EXISTS user_id;
ALTER TABLE orders DROP COLUMN IF EXISTS user_id;
