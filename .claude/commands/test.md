Run tests for this ticket-system project.

## Usage
`/test [scope]`

Scope options: `unit`, `integration`, `handler`, `e2e`, or omit for all.

## Test Commands by Scope

**unit** — queue, config, retry, validator (no DB or Redis needed):
```
go test -race ./internal/queue/... ./internal/config/... ./internal/retry/... ./internal/validator/...
```

**integration** — repository and service layer (requires test DB on port 5433):
```
TEST_DATABASE_URL=postgres://ticket:ticket@localhost:5433/ticketdb_test?sslmode=disable go test -race -p 1 ./internal/repository/... ./internal/service/...
```

**handler** — HTTP handlers with mock service (no DB needed):
```
go test -race ./internal/http/...
```

**e2e** — end-to-end (requires test DB on port 5433):
```
TEST_DATABASE_URL=postgres://ticket:ticket@localhost:5433/ticketdb_test?sslmode=disable go test -race ./e2e/...
```

**all** (default) — everything:
```
TEST_DATABASE_URL=postgres://ticket:ticket@localhost:5433/ticketdb_test?sslmode=disable go test -race -p 1 ./...
```

## Steps

1. Read the scope from the argument. If no argument is given, run all tests.
2. Run the corresponding command above using the Bash tool.
3. If tests pass, report a short summary (packages tested, any skipped).
4. If tests fail, show the failing test names and error messages. Do NOT retry automatically — show the errors and stop.

## Notes
- Never use port 5432 for tests (that is production)
- Real-Redis queue integration tests require `TEST_REDIS_URL=localhost:6379` prepended to the command; without it those cases skip silently (CI does run them)
- Use `-p 1` when running multiple packages to avoid concurrent TRUNCATE conflicts
- The `-race` flag is always required
