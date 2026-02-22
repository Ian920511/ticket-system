-- +goose Up
-- +goose StatementBegin
ALTER TABLE reservations ALTER COLUMN activity_id TYPE BIGINT;
-- +goose StatementEnd

-- +goose Down
-- +goose StatementBegin
ALTER TABLE reservations ALTER COLUMN activity_id TYPE INT;
-- +goose StatementEnd
