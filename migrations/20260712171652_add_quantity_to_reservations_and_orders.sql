-- +goose Up
-- +goose StatementBegin
-- reservations/orders 的 quantity 都用常數 DEFAULT 1，屬 metadata-only 安全變更
-- （PG11+ 不重寫全表），可一步到位 NOT NULL——同 20260706194301 為
-- activities.price_cents/currency 建立的先例。DEFAULT 1 不是佔位符，是真正正確
-- 的回填值：現有每一筆 reservation/order 本來就隱含代表 1 張票，這是系統一直
-- 以來的假設，不是近似。ticket_stock 的 CHECK 不需要改動——它的兩條跨欄限制比較
-- 的是總量而非列數，本來就與 quantity 無關。
ALTER TABLE reservations
    ADD COLUMN quantity INT NOT NULL DEFAULT 1 CHECK (quantity > 0);
-- +goose StatementEnd

-- +goose StatementBegin
ALTER TABLE orders
    ADD COLUMN quantity INT NOT NULL DEFAULT 1 CHECK (quantity > 0);
-- +goose StatementEnd

-- +goose Down
-- +goose StatementBegin
ALTER TABLE orders
    DROP COLUMN IF EXISTS quantity;
-- +goose StatementEnd

-- +goose StatementBegin
ALTER TABLE reservations
    DROP COLUMN IF EXISTS quantity;
-- +goose StatementEnd
