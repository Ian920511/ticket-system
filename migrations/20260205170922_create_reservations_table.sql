-- +goose Up
-- +goose StatementBegin
CREATE TABLE reservations (
  id UUID PRIMARY KEY,
  activity_id INT NOT NULL,
  status TEXT NOT NULL CHECK (status IN ('active', 'confirmed')),
  expires_at TIMESTAMPTZ NOT NULL,
  created_at TIMESTAMPTZ NOT NULL DEFAULT now(),

  CONSTRAINT fk_reservations_activity
    FOREIGN KEY (activity_id)
    REFERENCES activities(id)
);

CREATE INDEX idx_reservations_expires_at ON reservations (expires_at);
-- +goose StatementEnd

-- +goose Down
-- +goose StatementBegin
DROP TABLE reservations;
-- +goose StatementEnd
