-- +goose Up
CREATE INDEX idx_activities_id_desc ON activities (id DESC);

-- +goose Down
DROP INDEX IF EXISTS idx_activities_id_desc;
