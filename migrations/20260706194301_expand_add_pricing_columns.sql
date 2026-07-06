-- +goose Up

-- +goose StatementBegin
-- activities 兩欄都有常數 DEFAULT，屬 metadata-only 安全變更（PG11+ 不重寫全表），
-- 可一步到位 NOT NULL。舊程式碼不知道這兩欄存在，不受影響。
ALTER TABLE activities
    ADD COLUMN price_cents BIGINT  NOT NULL DEFAULT 0,
    ADD COLUMN currency    CHAR(3) NOT NULL DEFAULT 'TWD';
-- +goose StatementEnd

-- +goose StatementBegin
ALTER TABLE activities
    ADD CONSTRAINT chk_activities_price_nonneg CHECK (price_cents >= 0);
-- +goose StatementEnd

-- +goose StatementBegin
-- orders 沒有常數可回填（舊訂單無歷史價格紀錄），先 nullable——
-- 讓 rolling deploy 期間新舊應用程式碼都能對這個 schema 正常運作。
ALTER TABLE orders
    ADD COLUMN amount_cents BIGINT,
    ADD COLUMN currency     CHAR(3);
-- +goose StatementEnd

-- +goose Down
-- +goose StatementBegin
ALTER TABLE orders
    DROP COLUMN IF EXISTS amount_cents,
    DROP COLUMN IF EXISTS currency;
-- +goose StatementEnd

-- +goose StatementBegin
ALTER TABLE activities
    DROP CONSTRAINT IF EXISTS chk_activities_price_nonneg;
-- +goose StatementEnd

-- +goose StatementBegin
ALTER TABLE activities
    DROP COLUMN IF EXISTS price_cents,
    DROP COLUMN IF EXISTS currency;
-- +goose StatementEnd
