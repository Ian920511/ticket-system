-- +goose Up
-- +goose StatementBegin
DROP TABLE IF EXISTS queue_tokens;
-- +goose StatementEnd

-- +goose Down
-- +goose StatementBegin
CREATE TABLE queue_tokens (
  id UUID PRIMARY KEY,
  activity_id BIGINT NOT NULL REFERENCES activities(id),
  position BIGINT NOT NULL,
  expires_at TIMESTAMP NOT NULL
);
-- +goose StatementEnd
