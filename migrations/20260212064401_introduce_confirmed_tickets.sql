-- +goose Up
-- +goose StatementBegin
ALTER TABLE activities
ADD COLUMN confirmed_tickets INT NOT NULL DEFAULT 0;

-- +goose StatementEnd

-- +goose Down
-- +goose StatementBegin
ALTER TABLE activities
DROP COLUMN confirmed_tickets;
-- +goose StatementEnd
