-- +goose Up
-- +goose StatementBegin
-- Guarded: on fresh installs reservations already has this FK (defined
-- inline in 20260205170922_create_reservations_table.sql), so the previous
-- unconditional ADD CONSTRAINT failed with duplicate_object (42710) on any
-- new database. This migration exists to repair legacy databases where the
-- FK was missing; the guard makes it a no-op everywhere else.
DO $$
BEGIN
    IF NOT EXISTS (
        SELECT 1 FROM pg_constraint
        WHERE conname  = 'fk_reservations_activity'
          AND conrelid = 'reservations'::regclass
    ) THEN
        ALTER TABLE reservations
            ADD CONSTRAINT fk_reservations_activity
            FOREIGN KEY (activity_id) REFERENCES activities(id)
            NOT VALID;
    END IF;
END $$;
-- +goose StatementEnd

-- +goose StatementBegin
-- No-op when the constraint is already validated (the fresh-install path).
ALTER TABLE reservations
    VALIDATE CONSTRAINT fk_reservations_activity;
-- +goose StatementEnd

-- +goose Down
-- +goose StatementBegin
-- Symmetry only: on fresh installs the FK originates from 20260205170922,
-- so rolling back this migration would also remove that FK. Destructive
-- rollbacks are blocked by project policy (.claude hooks).
ALTER TABLE reservations
    DROP CONSTRAINT IF EXISTS fk_reservations_activity;
-- +goose StatementEnd
