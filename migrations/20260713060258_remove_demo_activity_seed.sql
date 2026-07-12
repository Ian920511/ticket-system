-- +goose Up
-- +goose StatementBegin
-- The very first migration (20260126130325) seeded a 'demo activity' row into
-- the schema itself, so every fresh install — including a future production
-- deploy — ships with a fake activity (later backfilled with a default tier
-- and a 100-ticket stock row by the tier migrations). Remove it.
--
-- Guarded: reservations/orders reference activities with ON DELETE NO ACTION,
-- so a bare DELETE would fail the whole migration on any environment where
-- the demo row has ever been used. Skip deletion there instead (the row is
-- harmless legacy data; clean up manually if desired). Tier, stock, and
-- purchase-limit rows are ON DELETE CASCADE and follow the activity.
DELETE FROM activities a
WHERE a.name = 'demo activity'
  AND NOT EXISTS (SELECT 1 FROM reservations r WHERE r.activity_id = a.id)
  AND NOT EXISTS (SELECT 1 FROM orders o WHERE o.activity_id = a.id);
-- +goose StatementEnd

-- +goose Down
-- +goose StatementBegin
-- Restore the bare activity row (current schema shape). Its default tier and
-- stock are intentionally not recreated here — those belong to the tier
-- backfill migrations, which sit below this one in rollback order.
INSERT INTO activities (name)
SELECT 'demo activity'
WHERE NOT EXISTS (SELECT 1 FROM activities WHERE name = 'demo activity');
-- +goose StatementEnd
