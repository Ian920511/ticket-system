-- +goose Up
-- +goose StatementBegin
-- 必須在前一個 migration（每活動恰有一個預設票種）之後執行。
-- 注意：reservations/orders 隨售票持續增長，不像 ticket_stock 那樣列數
-- 有限——目前資料量下單一不分批 UPDATE 可接受；若屆時資料量已經很大，
-- 需要改成 PL/pgSQL 迴圈分批 COMMIT（NO TRANSACTION 搭配 CALL）。
UPDATE reservations r
SET tier_id = tt.id
FROM ticket_tiers tt
WHERE tt.activity_id = r.activity_id AND r.tier_id IS NULL;
-- +goose StatementEnd
-- +goose StatementBegin
UPDATE orders o
SET tier_id = tt.id
FROM ticket_tiers tt
WHERE tt.activity_id = o.activity_id AND o.tier_id IS NULL;
-- +goose StatementEnd

-- +goose Down
-- +goose StatementBegin
-- 警告：這是不分青紅皂白的全面清空，不是只還原本次 Up 動到的列——只在剛
-- 套用此 migration、尚未有真實票種流量時執行才安全（比照 M3/20260706194302
-- 的 Down 先例）。
UPDATE orders SET tier_id = NULL;
-- +goose StatementEnd
-- +goose StatementBegin
UPDATE reservations SET tier_id = NULL;
-- +goose StatementEnd
