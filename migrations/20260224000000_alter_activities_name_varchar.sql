-- +goose Up
-- +goose StatementBegin
ALTER TABLE activities ALTER COLUMN name TYPE VARCHAR(255);
-- +goose StatementEnd

-- +goose Down
-- +goose StatementBegin
ALTER TABLE activities ALTER COLUMN name TYPE TEXT;
-- +goose StatementEnd
