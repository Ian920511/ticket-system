-- +goose Up
-- +goose StatementBegin
CREATE TABLE refresh_tokens (
    id             UUID PRIMARY KEY,
    user_id        UUID NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    token_hash     TEXT NOT NULL UNIQUE,
    family_id      UUID NOT NULL,
    rotated_from   UUID REFERENCES refresh_tokens(id),
    issued_at      TIMESTAMPTZ NOT NULL DEFAULT now(),
    expires_at     TIMESTAMPTZ NOT NULL,
    used_at        TIMESTAMPTZ,
    revoked_at     TIMESTAMPTZ,
    revoked_reason TEXT CHECK (revoked_reason IN ('ban', 'demotion', 'logout', 'reuse_detected')),
    CONSTRAINT chk_refresh_tokens_expires_after_issued CHECK (expires_at > issued_at)
);
-- +goose StatementEnd

-- +goose StatementBegin
CREATE INDEX idx_refresh_tokens_user_id ON refresh_tokens(user_id);
-- +goose StatementEnd

-- +goose StatementBegin
-- Backs the ban/demote/logout-all revocation query; partial so the hot path
-- only scans still-active tokens instead of the whole rotation history.
CREATE INDEX idx_refresh_tokens_active_by_user ON refresh_tokens(user_id)
    WHERE revoked_at IS NULL AND used_at IS NULL;
-- +goose StatementEnd

-- +goose StatementBegin
CREATE INDEX idx_refresh_tokens_family_id ON refresh_tokens(family_id);
-- +goose StatementEnd

-- +goose StatementBegin
-- Backs the retention sweep's expires_at range predicate.
CREATE INDEX idx_refresh_tokens_expires_at ON refresh_tokens(expires_at);
-- +goose StatementEnd

-- +goose Down
-- +goose StatementBegin
DROP TABLE IF EXISTS refresh_tokens;
-- +goose StatementEnd
