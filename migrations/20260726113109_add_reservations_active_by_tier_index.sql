-- +goose NO TRANSACTION
-- +goose Up
-- Supports ReconcileCounters' drift-detection query, which aggregates
-- ticket_stock LEFT JOIN reservations across the whole table on every
-- invocation. 'active' is a minority status (reservations settle into
-- confirmed/expired/cancelled), so a partial index keeps that aggregate
-- proportional to the live population instead of the full history —
-- otherwise the self-healing path hits its own CLEANUP_RUN_TIMEOUT (4s)
-- once reservations grows large, and drift stops ever being repaired.
--
-- Column order matches the join and the repair statement's addressing of
-- ticket_stock's composite primary key (activity_id, tier_id).
CREATE INDEX CONCURRENTLY IF NOT EXISTS idx_reservations_active_by_tier
    ON reservations (activity_id, tier_id) WHERE status = 'active';

-- +goose Down
DROP INDEX CONCURRENTLY IF EXISTS idx_reservations_active_by_tier;
