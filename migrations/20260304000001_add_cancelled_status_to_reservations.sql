-- +goose Up
-- +goose StatementBegin
ALTER TABLE reservations
DROP CONSTRAINT reservations_status_check;

ALTER TABLE reservations
ADD CONSTRAINT reservations_status_check
CHECK (status IN ('active', 'confirmed', 'expired', 'cancelled'));
-- +goose StatementEnd

-- +goose Down
-- +goose StatementBegin
ALTER TABLE reservations
DROP CONSTRAINT reservations_status_check;

ALTER TABLE reservations
ADD CONSTRAINT reservations_status_check
CHECK (status IN ('active', 'confirmed', 'expired'));
-- +goose StatementEnd
