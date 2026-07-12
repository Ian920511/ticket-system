-- +goose Up
-- +goose StatementBegin
ALTER TABLE reservations
    ADD CONSTRAINT chk_reservations_tier_id_not_null CHECK (tier_id IS NOT NULL) NOT VALID;
-- +goose StatementEnd
-- +goose StatementBegin
ALTER TABLE reservations VALIDATE CONSTRAINT chk_reservations_tier_id_not_null;
-- +goose StatementEnd
-- +goose StatementBegin
ALTER TABLE reservations ALTER COLUMN tier_id SET NOT NULL;
-- +goose StatementEnd
-- +goose StatementBegin
ALTER TABLE reservations DROP CONSTRAINT chk_reservations_tier_id_not_null;
-- +goose StatementEnd
-- +goose StatementBegin
ALTER TABLE orders
    ADD CONSTRAINT chk_orders_tier_id_not_null CHECK (tier_id IS NOT NULL) NOT VALID;
-- +goose StatementEnd
-- +goose StatementBegin
ALTER TABLE orders VALIDATE CONSTRAINT chk_orders_tier_id_not_null;
-- +goose StatementEnd
-- +goose StatementBegin
ALTER TABLE orders ALTER COLUMN tier_id SET NOT NULL;
-- +goose StatementEnd
-- +goose StatementBegin
ALTER TABLE orders DROP CONSTRAINT chk_orders_tier_id_not_null;
-- +goose StatementEnd
-- +goose StatementBegin
-- 前一個 migration 已經把 ticket_stock 的複合唯一鍵建好，這裡才能參照。
ALTER TABLE reservations
    ADD CONSTRAINT fk_reservations_ticket_stock
    FOREIGN KEY (activity_id, tier_id) REFERENCES ticket_stock (activity_id, tier_id)
    NOT VALID;
-- +goose StatementEnd
-- +goose StatementBegin
ALTER TABLE reservations VALIDATE CONSTRAINT fk_reservations_ticket_stock;
-- +goose StatementEnd
-- +goose StatementBegin
ALTER TABLE orders
    ADD CONSTRAINT fk_orders_ticket_stock
    FOREIGN KEY (activity_id, tier_id) REFERENCES ticket_stock (activity_id, tier_id)
    NOT VALID;
-- +goose StatementEnd
-- +goose StatementBegin
ALTER TABLE orders VALIDATE CONSTRAINT fk_orders_ticket_stock;
-- +goose StatementEnd

-- +goose Down
-- +goose StatementBegin
ALTER TABLE orders DROP CONSTRAINT IF EXISTS fk_orders_ticket_stock;
-- +goose StatementEnd
-- +goose StatementBegin
ALTER TABLE reservations DROP CONSTRAINT IF EXISTS fk_reservations_ticket_stock;
-- +goose StatementEnd
-- +goose StatementBegin
ALTER TABLE orders ALTER COLUMN tier_id DROP NOT NULL;
-- +goose StatementEnd
-- +goose StatementBegin
ALTER TABLE reservations ALTER COLUMN tier_id DROP NOT NULL;
-- +goose StatementEnd
