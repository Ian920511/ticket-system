-- +goose NO TRANSACTION
-- +goose Up
-- R-19: reservations 重疊索引整併。
--
-- reservations 曾掛 3 個高度重疊、皆為 user_id 開頭 + WHERE status='active'
-- 的 partial index（20260225000001、20260225000002、20260304000002 三支
-- migration 各建一個）。經 k6 負載 + pg_stat_user_indexes.idx_scan 量測
-- （含刻意建構 15,000 筆併發 active reservation 的實測規模，因為預設
-- RESERVATION_TTL=30s 使小規模 k6 跑法量不出真實訊號），確認：
--
--   idx_reservations_user_active           -- idx_scan = 0（任何規模下皆未被選用）
--   idx_reservations_user_activity_active  -- idx_scan = 0（同上；其職責已由
--                                              idx_reservations_user_active_created
--                                              以 BitmapOr 方式涵蓋）
--
-- 兩者予以刪除；第三個 idx_reservations_user_active_created 在同一次量測中
-- idx_scan = 400（GetActiveReservations 與 CreateReservation 的一票一活動
-- EXISTS 檢查皆會用到），判定為必要索引，不在刪除範圍內。
--
-- 量測數據見 docs/experiments.md「Reservations Overlapping Index Cleanup (R-19)」。
DROP INDEX CONCURRENTLY IF EXISTS idx_reservations_user_active;
DROP INDEX CONCURRENTLY IF EXISTS idx_reservations_user_activity_active;

-- +goose Down
CREATE INDEX CONCURRENTLY IF NOT EXISTS idx_reservations_user_active
    ON reservations (user_id, expires_at) WHERE status = 'active';
CREATE INDEX CONCURRENTLY IF NOT EXISTS idx_reservations_user_activity_active
    ON reservations (user_id, activity_id) WHERE status = 'active';
