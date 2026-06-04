-- +goose Up
-- +goose StatementBegin
ALTER TABLE reservations
    ADD CONSTRAINT fk_reservations_activity
    FOREIGN KEY (activity_id) REFERENCES activities(id)
    NOT VALID;
-- +goose StatementEnd

-- +goose StatementBegin
ALTER TABLE reservations
    VALIDATE CONSTRAINT fk_reservations_activity;
-- +goose StatementEnd

-- +goose Down
-- +goose StatementBegin
ALTER TABLE reservations
    DROP CONSTRAINT fk_reservations_activity;
-- +goose StatementEnd
