-- +goose NO TRANSACTION
-- +goose Up
-- 依使用者決策：允許同一使用者對同一活動的不同票種各自持有一筆已確認
-- reservation（例如同時買 VIP 一張 + 一般席一張）。唯一性從「每人每活動
-- 一筆」放寬成「每人每票種一筆」。
DROP INDEX CONCURRENTLY IF EXISTS idx_reservations_user_activity_confirmed;
CREATE UNIQUE INDEX CONCURRENTLY IF NOT EXISTS idx_reservations_user_tier_confirmed
    ON reservations (user_id, tier_id) WHERE status = 'confirmed';

-- +goose Down
DROP INDEX CONCURRENTLY IF EXISTS idx_reservations_user_tier_confirmed;
CREATE UNIQUE INDEX CONCURRENTLY IF NOT EXISTS idx_reservations_user_activity_confirmed
    ON reservations (user_id, activity_id) WHERE status = 'confirmed';
