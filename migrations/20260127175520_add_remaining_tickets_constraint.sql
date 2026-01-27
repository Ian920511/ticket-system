-- +goose Up
-- +goose StatementBegin
ALTER TABLE activities
ADD CONSTRAINT remaining_tickets_non_negative
CHECK (remaining_tickets >= 0);
-- +goose StatementEnd

-- +goose Down
-- +goose StatementBegin
ALTER TABLE activities
DROP CONSTRAINT remaining_tickets_non_negative;
-- +goose StatementEnd
