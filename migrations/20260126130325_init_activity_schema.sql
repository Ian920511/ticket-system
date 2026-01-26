-- +goose Up
-- +goose StatementBegin
CREATE TABLE activities (
  id BIGSERIAL PRIMARY KEY,
  name TEXT NOT NULL,
  total_tickets INT NOT NULL,
  remaining_tickets INT NOT NULL
);

CREATE TABLE queue_tokens (
  id UUID PRIMARY KEY,
  activity_id BIGINT NOT NULL REFERENCES activities(id),
  position BIGINT NOT NULL,
  expires_at TIMESTAMP NOT NULL
);

CREATE TABLE orders (
  id BIGSERIAL PRIMARY KEY,
  activity_id BIGINT NOT NULL REFERENCES activities(id),
  status TEXT NOT NULL,
  created_at TIMESTAMP NOT NULL DEFAULT NOW()
);

-- seed data
INSERT INTO activities (name, total_tickets, remaining_tickets)
VALUES ('demo activity', 100, 100);

-- +goose StatementEnd


-- +goose Down
-- +goose StatementBegin

DROP TABLE activities;
DROP TABLE queue_tokens;
DROP TABLE orders;

-- +goose StatementEnd
