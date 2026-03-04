-- +goose Up
CREATE INDEX idx_users_created_desc ON users(created_at DESC);

-- +goose Down
DROP INDEX IF EXISTS idx_users_created_desc;
