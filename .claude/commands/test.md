Run tests for this ticket-system project.

## Usage
`/test [scope]`

Scope options: `unit`, `integration`, `handler`, `e2e`, or omit for all.

## Test Commands by Scope

**unit** — all packages, DB/Redis-gated tests self-skip (no DB or Redis needed):
```
make test
```

**integration** — repository, queue, and service layer (requires test DB on port 5433):
```
make test-integration
```

**handler** — HTTP handlers with mock service (no DB needed):
```
go test -race ./internal/http/...
```

**e2e** — end-to-end (requires test DB on port 5433):
```
make test-e2e
```

**all** (default) — everything (requires test DB on port 5433):
```
make test-all
```

## Steps

1. Read the scope from the argument. If no argument is given, run all tests.
2. Run the corresponding command above using the Bash tool.
3. If tests pass, report a short summary (packages tested, any skipped).
4. If tests fail, show the failing test names and error messages. Do NOT retry automatically — show the errors and stop.

## Notes
- Never use port 5432 for tests (that is production)
- Real-Redis queue integration tests require `TEST_REDIS_URL=localhost:6379` prepended to the command (works with make targets too); without it those cases skip silently (CI does run them)
- The make targets already include `-race`, and `-p 1` where multiple packages share the test DB (avoids concurrent TRUNCATE conflicts)
