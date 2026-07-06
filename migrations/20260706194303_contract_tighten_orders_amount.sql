-- +goose Up
-- +goose StatementBegin
-- 補漏網之魚：rolling deploy 視窗期間，還沒升級的 pod 可能又寫入了新的
-- NULL 訂單；這步冪等，常見情況下是 no-op。
UPDATE orders o
SET amount_cents = a.price_cents,
    currency     = a.currency
FROM activities a
WHERE o.activity_id = a.id
  AND o.amount_cents IS NULL;
-- +goose StatementEnd

-- +goose StatementBegin
-- DEFAULT 與 NOT NULL 並存不衝突：保留 DEFAULT 純粹是讓既有測試裡
-- 「不知道定價功能」的手寫 SQL insert 不用逐一修改；正式寫入路徑
-- （ConfirmReservation）一律明確帶值，從不依賴這個 DEFAULT。
ALTER TABLE orders
    ALTER COLUMN amount_cents SET DEFAULT 0,
    ALTER COLUMN currency     SET DEFAULT 'TWD';
-- +goose StatementEnd

-- +goose StatementBegin
ALTER TABLE orders
    ALTER COLUMN amount_cents SET NOT NULL,
    ALTER COLUMN currency     SET NOT NULL;
-- +goose StatementEnd

-- +goose StatementBegin
ALTER TABLE orders
    ADD CONSTRAINT chk_orders_amount_nonneg CHECK (amount_cents >= 0);
-- +goose StatementEnd

-- +goose Down
-- +goose StatementBegin
ALTER TABLE orders
    DROP CONSTRAINT IF EXISTS chk_orders_amount_nonneg;
-- +goose StatementEnd

-- +goose StatementBegin
ALTER TABLE orders
    ALTER COLUMN amount_cents DROP NOT NULL,
    ALTER COLUMN currency     DROP NOT NULL;
-- +goose StatementEnd

-- +goose StatementBegin
ALTER TABLE orders
    ALTER COLUMN amount_cents DROP DEFAULT,
    ALTER COLUMN currency     DROP DEFAULT;
-- +goose StatementEnd
