-- +goose Up
CREATE TABLE ticket_stock (
    activity_id         BIGINT PRIMARY KEY REFERENCES activities(id) ON DELETE CASCADE,
    total_quantity      INT    NOT NULL CHECK (total_quantity >= 0),
    confirmed_quantity  INT    NOT NULL DEFAULT 0 CHECK (confirmed_quantity >= 0),
    active_reservations INT    NOT NULL DEFAULT 0 CHECK (active_reservations >= 0),
    CONSTRAINT chk_ts_confirmed_le_total
        CHECK (confirmed_quantity <= total_quantity),
    CONSTRAINT chk_ts_active_plus_confirmed_le_total
        CHECK (active_reservations + confirmed_quantity <= total_quantity)
);

INSERT INTO ticket_stock (activity_id, total_quantity, confirmed_quantity, active_reservations)
SELECT id, total_tickets, confirmed_tickets, active_reservations
FROM activities;

ALTER TABLE activities
    DROP COLUMN total_tickets,
    DROP COLUMN confirmed_tickets,
    DROP COLUMN active_reservations;

-- +goose Down
ALTER TABLE activities
    ADD COLUMN total_tickets        INT NOT NULL DEFAULT 0,
    ADD COLUMN confirmed_tickets    INT NOT NULL DEFAULT 0,
    ADD COLUMN active_reservations  INT NOT NULL DEFAULT 0;

UPDATE activities a
SET total_tickets       = ts.total_quantity,
    confirmed_tickets   = ts.confirmed_quantity,
    active_reservations = ts.active_reservations
FROM ticket_stock ts
WHERE a.id = ts.activity_id;

DROP TABLE ticket_stock;
