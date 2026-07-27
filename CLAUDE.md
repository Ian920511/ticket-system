# Ticket System

High-concurrency ticket booking system.

The #1 requirement is preventing overselling. Correctness is more important than premature optimization.

Stack: Go · PostgreSQL · Redis

## Work Rules

Before changing code, inspect existing schema, queries, models, and tests.

Follow existing project patterns unless they violate the stock invariant.

You may decide by yourself:

* variable naming
* function extraction
* internal implementation details
* error message wording
* test case count
* adding or editing test files
* small helper functions inside existing files

You must ask before doing any of the following:

* adding new production code files
* adding dependencies
* changing public API contracts
* changing database schema
* adding or modifying migrations
* changing architecture layers
* commit / push
* destructive database operations such as drop, truncate, delete-all, or database reset

Write only the minimum amount of code needed to solve the requested problem.

Do not add abstractions, generic frameworks, or future-proofing unless explicitly requested.

Only modify code related to the requested task. Do not perform opportunistic refactors.

Before coding, explain the expected final behavior: what done looks like.

After coding, run tests until they pass.

## Critical Stock Invariant

PostgreSQL is the source of truth.

Redis may only be used for queueing, caching, rate limiting, or temporary coordination; PostgreSQL must make all final stock and order-state decisions.

All stock reads and writes must target the `ticket_stock` table.

The `activities` table must not contain stock data.

The stock invariant is:

```text
available_stock = ticket_stock.total_quantity
                - ticket_stock.confirmed_quantity
                - ticket_stock.active_reservations
```

The following must always be true:

```text
total_quantity >= 0
confirmed_quantity >= 0
active_reservations >= 0
confirmed_quantity + active_reservations <= total_quantity
```

The invariant holds **per row**, and a `ticket_stock` row is keyed by the composite primary key `(activity_id, tier_id)` — one stock row per ticket tier, not per activity.

Every `ticket_stock` statement must therefore pin both `activity_id` and `tier_id`. An `activity_id`-only predicate matches every tier of that activity and silently moves the wrong counters.

Never implement stock deduction using application-level read-modify-write logic.

Stock safety must be enforced by atomic SQL and, when schema changes are allowed, by database constraints.

## Concurrency Strategy

Reservation creation must use a conditional `UPDATE` on `ticket_stock`.

The stock availability check and `active_reservations` increment must happen in the same SQL statement.

Do not use `SELECT FOR UPDATE` for normal reservation creation.

`SELECT FOR UPDATE SKIP LOCKED` is only allowed for batch expiration workers.

Conditional `UPDATE` with 0 affected rows means insufficient stock, not a system error.

Reservation create, confirm, cancel, and expire operations must update reservation/order state and stock counters in the same database transaction.

Reservation state transitions must be explicit.

Expired or cancelled reservations must never be confirmed.

Transactions must be short-lived.

Inside transactions: DB operations only. No Redis, HTTP, queue, file I/O, sleep, retry loop, or external calls.

Critical operations must be idempotent using database constraints, not application memory.

Idempotency is required for reservation lifecycle and payment/order callbacks.

Use database unique constraints such as `reservation_id`, `order_id`, `payment_id`, or `idempotency_key` to enforce idempotency.

## Testing

The test database uses port `5433`.

Never use port `5432` for tests.

The Makefile is the single entry point for test commands, local and CI:

```bash
make test-all           # everything (needs postgres-test on 5433 up)
make test               # unit only — no DB/Redis; env-gated tests self-skip
make test-integration   # repository + queue + service (needs postgres-test)
make test-e2e           # e2e flow (needs postgres-test)
```

`make test-all` is equivalent to:

```bash
TEST_DATABASE_URL=postgres://ticket:ticket@localhost:5433/ticketdb_test?sslmode=disable go test -race -p 1 ./...
```

Migrate the test database with `make migrate-test`, equivalent to:

```bash
goose -dir migrations postgres "postgres://ticket:ticket@localhost:5433/ticketdb_test?sslmode=disable" up
```

Integration, service, and e2e test `TestMain`s apply the goose migrations automatically (embedded, idempotent) — manual `goose up` is optional for running tests.

Real-Redis queue integration tests additionally require `TEST_REDIS_URL=localhost:6379` (e.g. `TEST_REDIS_URL=localhost:6379 make test-integration`); without it those tests skip silently.

Workflow commands: `/test`, `/commit`, `/migration`, `/db-migrate`.

Any change touching reservation, stock, order, or payment logic must include concurrency or idempotency tests.
