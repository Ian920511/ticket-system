-- +goose NO TRANSACTION
-- +goose Up
-- Enforces "one active reservation per user per tier" in the database.
--
-- The rule already existed, but only as a SELECT EXISTS guard inside
-- CreateReservation followed by a separate INSERT — check-then-act, which
-- concurrent callers pass simultaneously. The existing UNIQUE partial index
-- idx_reservations_user_tier_confirmed covers status='confirmed' only, so
-- nothing at the database level covered status='active'. In production the
-- Redis queue's per-user SETNX happened to serialise one user's in-flight
-- requests and hid the gap, but that is an application-layer guard on a
-- different datastore; CLAUDE.md requires these invariants to rest on
-- database constraints. Reproduced by
-- TestConcurrentCreateReservation_SameUserSameTier_AtMostOneActive.
--
-- Mirrors idx_reservations_user_tier_confirmed's shape so the two partial
-- indexes together cover both live states a reservation can occupy.
--
-- DEPLOYMENT NOTE: a UNIQUE index build fails if duplicates already exist.
-- On a database that has been serving traffic, check first and resolve any
-- rows this would reject before applying:
--   SELECT user_id, tier_id, count(*) FROM reservations
--    WHERE status = 'active' GROUP BY 1, 2 HAVING count(*) > 1;
-- CONCURRENTLY also means a failed build leaves an INVALID index behind that
-- must be dropped before retrying.
CREATE UNIQUE INDEX CONCURRENTLY IF NOT EXISTS idx_reservations_user_tier_active
    ON reservations (user_id, tier_id) WHERE status = 'active';

-- +goose Down
DROP INDEX CONCURRENTLY IF EXISTS idx_reservations_user_tier_active;
