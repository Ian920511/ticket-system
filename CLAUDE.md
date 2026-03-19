# Ticket System AI Context

High-concurrency ticket booking system. The #1 requirement is **preventing overselling**.
Think in terms of concurrency, consistency, and performance — this is NOT a CRUD system.

**Stack**: Go · PostgreSQL (source of truth) · Redis (cache/queue)

---

## Domain Model

```
activities ──< ticket_stock
User → Reservation → Order → Payment
```

**Activity** — event metadata only (id, name); does NOT store stock counters.

**ticket_stock** — owns all inventory for an activity (1:1 with Activity); columns: `activity_id` (FK → activities, UNIQUE), `total_quantity`, `confirmed_quantity`, `active_reservations`. All stock reads and writes must target this table.

**Reservation** — temporary seat hold; status: `active | confirmed | expired`; TTL: 5 min; must expire automatically if unpaid.

**Order** — created after reservation confirmed; represents finalized purchase.

---

## Critical Invariants

```
available_stock = ticket_stock.total_quantity
               - ticket_stock.confirmed_quantity
               - ticket_stock.active_reservations
```

All stock checks must use this derived value — never rely on stale counters or cached values. `activities` table holds no stock data; all inventory reads/writes must operate on `ticket_stock`.

The system must ALWAYS satisfy:
- Sold tickets ≤ total inventory
- Active reservations must not exceed available stock
- Expired reservations must release stock
- No duplicate reservations; no double-confirmation or double-charge

Any code that violates these invariants is incorrect.

---

## Concurrency & Consistency

- Reservation creation uses a conditional UPDATE (with subquery) on `ticket_stock` to atomically increment `active_reservations` — no `SELECT FOR UPDATE` in the main path
- `SELECT ... FOR UPDATE SKIP LOCKED` is used only in batch expiration (`ExpireReservationsBatch`)
- Reservation + stock update must be atomic (single transaction)
- Lock order must be consistent across all code paths to avoid deadlocks
- Transactions must complete within 100ms — no network calls, I/O, or long operations inside
- Never update stock without a lock; never multi-step write outside a transaction
- All critical operations must be safe under retry — never assume exactly-once execution

---

## Uniqueness & Constraints

DB constraints are the final safeguard — never rely solely on application-level checks:
- Unique constraints must prevent duplicate reservations and idempotent operations (e.g., payment confirmation)
- Application logic must assume concurrent inserts can happen at any time

---

## Architecture

```
Handler → Service → Repository → DB
```

- No raw SQL in handlers or services — repositories own all DB access
- Business logic in services; services call repositories, never DB directly
- Exception: simple CRUD handlers (Activity, Auth, User, Order) call repositories directly by design — full service layer only for complex flows (e.g., reservation with queue orchestration)

---

## Auth Middleware Chain

`RequireAuth(secret)` → `RequireActive(userRepo)` → `RequireAdmin` (admin-only)

JWT claims: `user_id`, `email`, `role`, `exp` — user status is NOT in JWT; checked live via DB by `RequireActive`.

---

## Database (PostgreSQL)

- All writes inside transactions
- Isolation level: **Read Committed** (default) — concurrency controlled via conditional UPDATEs and `FOR UPDATE SKIP LOCKED`, not isolation level changes
- Use `EXPLAIN ANALYZE` for slow queries — look for Seq Scan, missing indexes, lock contention
- Index all high-frequency columns; no full table scans on hot paths

**ticket_stock constraints** (DB-enforced):
- `confirmed_quantity >= 0`
- `confirmed_quantity <= total_quantity`
- `active_reservations >= 0`
- `active_reservations + confirmed_quantity <= total_quantity`
- UNIQUE on `activity_id` — one stock row per activity

---

## Queue (Redis)

Used for admission control and ordering only — not a consistency guarantee:
- Strict FIFO via `LPUSH` + `BLMOVE`; per-user deduplication via SETNX with TTL; crash recovery via processing list
- Queue admission does not replace DB validation — DB constraints are always enforced
- Post-admission DB writes are idempotent — enforced by unique DB constraints, not the queue

---

## Common Commands

```bash
go run ./cmd/server   # Dev server
go build ./...        # Build
golangci-lint run     # Lint

# Tests (port 5433 only — never 5432; -p 1 avoids concurrent TRUNCATE)
TEST_DATABASE_URL=postgres://ticket:ticket@localhost:5433/ticketdb_test?sslmode=disable go test -race -p 1 ./...

# Migrate test DB (once after docker restart)
goose -dir migrations postgres "postgres://ticket:ticket@localhost:5433/ticketdb_test?sslmode=disable" up
```

---

## Testing

- Unit tests for all new business logic; integration tests for critical flows (reservation, payment)
- Required edge cases: concurrent requests, expired reservations, insufficient stock
- Not complete until `go test -race -p 1 ./...` passes; test DB is port **5433**, never 5432

---

## Logging & Error Handling

- Structured logging; every entry must include `request_id`, `user_id` (if available), operation context
- Handle all errors explicitly — never swallow; log DB errors with full context; never expose stack traces in responses

---

## Prohibited Actions (confirm before doing)

1. Run migrations or schema changes
2. Drop or truncate any data
3. Modify env config or secrets
4. Commit or push without explicit instruction
5. Rewrite >50 lines without confirming scope

---

## Code Review Checklist

- [ ] Satisfies all Critical Invariants?
- [ ] available_stock computed correctly?
- [ ] Safe under concurrent access?
- [ ] All writes inside transactions?
- [ ] Locks acquired before reading inventory?
- [ ] DB constraints enforce uniqueness?
- [ ] Errors handled and logged?
- [ ] `go test -race -p 1 ./...` passes?

---

## When Analyzing Performance Issues

1. Check logs for slow operations
2. Run `EXPLAIN ANALYZE`; look for Seq Scan, missing indexes, lock wait
3. Suggest concrete fixes: add index, rewrite query, shorten transaction
