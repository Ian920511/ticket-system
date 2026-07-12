-- +goose Up
-- +goose StatementBegin
-- 定價完全搬到 ticket_tiers；沒有任何 FK/CHECK 依賴這兩欄，唯一的既有
-- 讀取點（ConfirmReservation/Checkout 的訂單金額快照）已經改讀
-- ticket_tiers.price_cents/currency。刻意排在整個票種 migration 序列最後，
-- 確保 tier-aware 的應用程式碼已經完全上線。
ALTER TABLE activities
    DROP COLUMN IF EXISTS price_cents,
    DROP COLUMN IF EXISTS currency;
-- +goose StatementEnd

-- +goose Down
-- +goose StatementBegin
ALTER TABLE activities
    ADD COLUMN price_cents BIGINT NOT NULL DEFAULT 0 CHECK (price_cents >= 0),
    ADD COLUMN currency    CHAR(3) NOT NULL DEFAULT 'TWD';
-- +goose StatementEnd
