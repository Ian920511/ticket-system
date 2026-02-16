-- +goose Up
-- +goose StatementBegin
ALTER TABLE activities
ADD COLUMN IF NOT EXISTS active_reservations INT NOT NULL DEFAULT 0;

ALTER TABLE activities DROP CONSTRAINT IF EXISTS chk_active_reservations_nonneg;
ALTER TABLE activities ADD CONSTRAINT chk_active_reservations_nonneg
CHECK (active_reservations >= 0);

ALTER TABLE activities DROP CONSTRAINT IF EXISTS chk_confirmed_le_total;
ALTER TABLE activities ADD CONSTRAINT chk_confirmed_le_total
CHECK (confirmed_tickets <= total_tickets);

ALTER TABLE activities DROP CONSTRAINT IF EXISTS chk_active_plus_confirmed_le_total;
ALTER TABLE activities ADD CONSTRAINT chk_active_plus_confirmed_le_total
CHECK (active_reservations + confirmed_tickets <= total_tickets);
-- +goose StatementEnd

-- +goose Down
-- +goose StatementBegin
ALTER TABLE activities DROP CONSTRAINT IF EXISTS chk_active_plus_confirmed_le_total;
ALTER TABLE activities DROP CONSTRAINT IF EXISTS chk_confirmed_le_total;
ALTER TABLE activities DROP CONSTRAINT IF EXISTS chk_active_reservations_nonneg;

ALTER TABLE activities DROP COLUMN IF EXISTS active_reservations;
-- +goose StatementEnd
