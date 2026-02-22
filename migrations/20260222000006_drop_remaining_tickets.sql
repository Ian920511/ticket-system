-- +goose Up
-- +goose StatementBegin
ALTER TABLE activities DROP CONSTRAINT IF EXISTS remaining_tickets_non_negative;
ALTER TABLE activities DROP COLUMN remaining_tickets;
-- +goose StatementEnd

-- +goose Down
-- +goose StatementBegin
ALTER TABLE activities ADD COLUMN remaining_tickets INT NOT NULL DEFAULT 0;
ALTER TABLE activities ADD CONSTRAINT remaining_tickets_non_negative CHECK (remaining_tickets >= 0);
-- +goose StatementEnd
