-- +goose Up
-- +goose StatementBegin
ALTER TABLE orders
ADD COLUMN reservation_id UUID UNIQUE;

ALTER TABLE orders
ADD CONSTRAINT fk_orders_reservation
FOREIGN KEY (reservation_id) REFERENCES reservations(id);
-- +goose StatementEnd

-- +goose Down
-- +goose StatementBegin
ALTER TABLE orders DROP CONSTRAINT fk_orders_reservation;
ALTER TABLE orders DROP COLUMN reservation_id;
-- +goose StatementEnd
