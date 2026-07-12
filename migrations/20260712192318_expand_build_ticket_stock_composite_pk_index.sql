-- +goose NO TRANSACTION
-- +goose Up
-- 在真正換主鍵之前，先把新複合唯一索引建好——比照既有先例
-- （20260710084116_drop_unused_reservations_indexes.sql）的 NO TRANSACTION +
-- CONCURRENTLY 慣例。之後的 PK 交換 migration 只需要「掛上」這個已經蓋好
-- 的索引，不必在持有 ACCESS EXCLUSIVE 鎖的當下重新建索引。
CREATE UNIQUE INDEX CONCURRENTLY IF NOT EXISTS ticket_stock_pkey_new
    ON ticket_stock (activity_id, tier_id);

-- +goose Down
DROP INDEX CONCURRENTLY IF EXISTS ticket_stock_pkey_new;
