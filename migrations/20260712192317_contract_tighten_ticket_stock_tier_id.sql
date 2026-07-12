-- +goose Up
-- +goose StatementBegin
ALTER TABLE ticket_stock
    ADD CONSTRAINT chk_ticket_stock_tier_id_not_null CHECK (tier_id IS NOT NULL) NOT VALID;
-- +goose StatementEnd
-- +goose StatementBegin
ALTER TABLE ticket_stock VALIDATE CONSTRAINT chk_ticket_stock_tier_id_not_null;
-- +goose StatementEnd
-- +goose StatementBegin
ALTER TABLE ticket_stock ALTER COLUMN tier_id SET NOT NULL;
-- +goose StatementEnd
-- +goose StatementBegin
ALTER TABLE ticket_stock DROP CONSTRAINT chk_ticket_stock_tier_id_not_null;
-- +goose StatementEnd
-- +goose StatementBegin
-- 關閉「stock 列的 activity_id 跟它 tier 的真實歸屬不一致」這個縫隙。
ALTER TABLE ticket_stock
    ADD CONSTRAINT fk_ticket_stock_tier_activity
    FOREIGN KEY (tier_id, activity_id) REFERENCES ticket_tiers (id, activity_id)
    ON DELETE CASCADE NOT VALID;
-- +goose StatementEnd
-- +goose StatementBegin
ALTER TABLE ticket_stock VALIDATE CONSTRAINT fk_ticket_stock_tier_activity;
-- +goose StatementEnd

-- +goose Down
-- +goose StatementBegin
ALTER TABLE ticket_stock DROP CONSTRAINT IF EXISTS fk_ticket_stock_tier_activity;
-- +goose StatementEnd
-- +goose StatementBegin
ALTER TABLE ticket_stock ALTER COLUMN tier_id DROP NOT NULL;
-- +goose StatementEnd
