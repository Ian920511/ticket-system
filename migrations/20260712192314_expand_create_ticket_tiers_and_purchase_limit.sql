-- +goose Up
-- +goose StatementBegin
CREATE TABLE ticket_tiers (
    id           BIGSERIAL PRIMARY KEY,
    activity_id  BIGINT NOT NULL REFERENCES activities(id) ON DELETE CASCADE,
    name         VARCHAR(255) NOT NULL,
    price_cents  BIGINT NOT NULL CHECK (price_cents >= 0),
    currency     CHAR(3) NOT NULL,
    created_at   TIMESTAMPTZ NOT NULL DEFAULT now(),
    -- 讓 ticket_stock（後續 migration）能對 (id, activity_id) 這一組建 FK，
    -- 由資料庫而非應用層拒絕「stock 列宣稱的 activity_id 跟它的 tier
    -- 實際歸屬的活動不一致」這種狀態。
    CONSTRAINT uq_ticket_tiers_id_activity UNIQUE (id, activity_id)
);
-- +goose StatementEnd
-- +goose StatementBegin
CREATE INDEX idx_ticket_tiers_activity_id ON ticket_tiers (activity_id);
-- +goose StatementEnd
-- +goose StatementBegin
-- 每人限購上限，NULL＝不限制；metadata-only 加欄位，PG11+ 安全。
ALTER TABLE activities
    ADD COLUMN max_tickets_per_user INT
    CHECK (max_tickets_per_user IS NULL OR max_tickets_per_user > 0);
-- +goose StatementEnd
-- +goose StatementBegin
-- 只在活動設定限購時才會有列；CreateReservation 用 atomic
-- INSERT ... ON CONFLICT DO UPDATE ... WHERE 對這張表做跨票種加總限購檢查。
CREATE TABLE user_activity_ticket_counts (
    user_id           UUID   NOT NULL REFERENCES users(id),
    activity_id       BIGINT NOT NULL REFERENCES activities(id) ON DELETE CASCADE,
    reserved_quantity INT    NOT NULL DEFAULT 0 CHECK (reserved_quantity >= 0),
    PRIMARY KEY (user_id, activity_id)
);
-- +goose StatementEnd
-- +goose StatementBegin
-- activity_id 是複合主鍵的第二欄，不是可用的查詢前綴；沒有這個索引，
-- activities 的 ON DELETE CASCADE 觸發時得對這張表做全表掃描才能找到
-- 要連坐刪除的列。
CREATE INDEX idx_user_activity_ticket_counts_activity_id ON user_activity_ticket_counts (activity_id);
-- +goose StatementEnd
-- +goose StatementBegin
-- nullable，之後 migrate/contract 步驟才收緊成 NOT NULL + 複合主鍵/FK。
ALTER TABLE ticket_stock ADD COLUMN tier_id BIGINT;
-- +goose StatementEnd
-- +goose StatementBegin
ALTER TABLE reservations ADD COLUMN tier_id BIGINT;
-- +goose StatementEnd
-- +goose StatementBegin
ALTER TABLE orders ADD COLUMN tier_id BIGINT;
-- +goose StatementEnd

-- +goose Down
-- +goose StatementBegin
ALTER TABLE orders DROP COLUMN IF EXISTS tier_id;
-- +goose StatementEnd
-- +goose StatementBegin
ALTER TABLE reservations DROP COLUMN IF EXISTS tier_id;
-- +goose StatementEnd
-- +goose StatementBegin
ALTER TABLE ticket_stock DROP COLUMN IF EXISTS tier_id;
-- +goose StatementEnd
-- +goose StatementBegin
DROP TABLE IF EXISTS user_activity_ticket_counts;
-- +goose StatementEnd
-- +goose StatementBegin
ALTER TABLE activities DROP COLUMN IF EXISTS max_tickets_per_user;
-- +goose StatementEnd
-- +goose StatementBegin
DROP TABLE IF EXISTS ticket_tiers;
-- +goose StatementEnd
