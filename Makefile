# Single source of truth for test/lint/migration commands (local + CI).

# Test DB is the tmpfs container on 5433 — never 5432 locally (CLAUDE.md rule).
TEST_DATABASE_URL ?= postgres://ticket:ticket@localhost:5433/ticketdb_test?sslmode=disable
# Real-Redis queue integration cases are opt-in: leave empty to skip them.
TEST_REDIS_URL ?=
# Extra go test flags injected by CI (e.g. -coverprofile=...).
GOTEST_FLAGS ?=

.PHONY: test test-integration test-e2e test-all lint migrate-test

# Unit tests: no external services; DB/Redis-gated tests self-skip.
# Env vars are force-cleared so the result is deterministic regardless of shell env.
test:
	TEST_DATABASE_URL= TEST_REDIS_URL= go test -race $(GOTEST_FLAGS) ./...

# Packages that talk to Postgres/Redis (needs postgres-test on 5433 up).
test-integration:
	TEST_DATABASE_URL="$(TEST_DATABASE_URL)" TEST_REDIS_URL="$(TEST_REDIS_URL)" go test -race -p 1 -timeout 120s $(GOTEST_FLAGS) ./internal/repository/... ./internal/queue/... ./internal/service/...

test-e2e:
	TEST_DATABASE_URL="$(TEST_DATABASE_URL)" go test -race -p 1 -timeout 120s $(GOTEST_FLAGS) ./e2e/...

# Everything (the CLAUDE.md canonical command). -p 1: serialize packages sharing the test DB.
# -count=1: bypass the go test cache — cached "ok" replays old results without
# touching the DB at all, which defeats the point of a full verification run.
test-all:
	TEST_DATABASE_URL="$(TEST_DATABASE_URL)" TEST_REDIS_URL="$(TEST_REDIS_URL)" go test -race -p 1 -count=1 $(GOTEST_FLAGS) ./...

lint:
	golangci-lint run

migrate-test:
	goose -dir migrations postgres "$(TEST_DATABASE_URL)" up
