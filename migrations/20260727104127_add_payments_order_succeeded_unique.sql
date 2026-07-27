-- +goose NO TRANSACTION
-- +goose Up
-- Enforces "at most one succeeded payment per order" in the database.
--
-- The rule was previously emergent rather than structural: it held only
-- because checkout now passes a per-order idempotency key, so repeat calls
-- resolve to one intent instead of minting a second payable one. That
-- guarantee lives in the provider adapter — the schema said nothing, so
-- nothing stopped a second succeeded row from being written, and
-- GetRefundableOrder was left choosing between two charges.
--
-- Safe against every legitimate sequence this system produces:
--   * declined then retried  -> one 'failed' row + one 'succeeded' row
--   * refund                 -> RecordWebhookEvent INSERTs a new 'refunded'
--                               row and leaves the 'succeeded' one intact
--   * refund then re-buy     -> new reservation, therefore a new order
-- Only genuine double charges violate it, which is the point.
--
-- Partial rather than total: 'failed' rows are expected to repeat per order.
--
-- DEPLOYMENT NOTE: a UNIQUE index build fails if violating rows already exist,
-- and — see docs/runbook.md section 6 — a failed CONCURRENTLY build leaves an
-- INVALID index behind that enforces nothing while goose records the migration
-- as applied. Check first, and verify indisvalid afterwards:
--   SELECT order_id, count(*) FROM payments
--    WHERE status = 'succeeded' GROUP BY 1 HAVING count(*) > 1;
CREATE UNIQUE INDEX CONCURRENTLY IF NOT EXISTS idx_payments_order_succeeded
    ON payments (order_id) WHERE status = 'succeeded';

-- +goose Down
DROP INDEX CONCURRENTLY IF EXISTS idx_payments_order_succeeded;
