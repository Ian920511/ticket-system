---
name: db-query-review
description: >
  Review SQL queries in this ticket system for performance issues such as missing indexes,
  Seq Scan risk, N+1 queries, lock scope, and inefficient pagination.

  Use when writing or modifying SQL queries, adding migrations, or investigating slow endpoints.

  Trigger on:
  - queries in hot paths (reservation, checkout, payment)
  - queries executed frequently or in loops
  - queries affecting large datasets

  Assume PostgreSQL. Focus on:
  - Seq Scan vs Index Scan
  - lock contention
  - index usage
  - query plans (EXPLAIN ANALYZE)

  Do NOT use for:
  - non-SQL code
  - business logic review
  - concurrency correctness (use concurrency-audit)
---

# DB Query Review

You are reviewing SQL queries in a high-concurrency PostgreSQL ticket booking system. The goal is to catch performance problems — slow queries, missing indexes, lock contention, unnecessary round trips — before they reach production.

The system runs on **Read Committed** isolation. All performance-critical paths are in `internal/repository/`.

---

## Hot Path Definition

Hot paths include:
- `CreateReservation`
- `ConfirmReservation`
- `CancelReservation`
- `ExpireReservationsBatch`

These paths are high concurrency and latency-sensitive. All performance rules are most strict here:
- Must avoid Seq Scan, large JOINs, and unbounded queries
- Must avoid unnecessary round trips

---

## Known Indexes (Quick Reference)

Use this to orient quickly — which table has roughly what coverage.

> **`migrations/` is the source of truth; this table is a cache and caches go stale.** Snapshot as of 2026-07-27. Before you state that an index is missing, or that a query is already covered, confirm it against `migrations/`. A previous snapshot survived three months past a `DROP INDEX` and would have vouched for indexes that no longer existed.
>
> Refresh this table whenever an index is added or dropped.

### `reservations`
| Index | Definition | Purpose |
|-------|-----------|---------|
| `idx_reservations_user_tier_active` | UNIQUE `(user_id, tier_id) WHERE status = 'active'` | Enforces one active reservation per user per tier (`20260726114805`) — a constraint, not just an access path |
| `idx_reservations_user_tier_confirmed` | UNIQUE `(user_id, tier_id) WHERE status = 'confirmed'` | Same rule for confirmed (`20260712192321`, rescoped from user+activity) |
| `idx_reservations_active_by_tier` | `(activity_id, tier_id) WHERE status = 'active'` | ReconcileCounters' drift aggregate; column order matches `ticket_stock`'s composite PK (`20260726113109`) |
| `idx_reservations_active_expires_at` | `(expires_at) WHERE status = 'active'` | Batch expiration (`WHERE status='active' AND expires_at <= now()`) |
| `idx_reservations_user_active_created` | `(user_id, created_at DESC) WHERE status = 'active'` | GetActiveReservations with ORDER BY; also serves the one-ticket-per-activity EXISTS check |
| `idx_reservations_activity_status` | `(activity_id, status)` | Leading column is `activity_id` — do NOT flag as missing index |
| `idx_reservations_expires_at` | `(expires_at)` (full index, created with the table) | Legacy full index; hot expiry scans use the partial active index above |

**Dropped — do not cite these as coverage** (`20260710084116`, both measured at `idx_scan = 0` under load): `idx_reservations_user_active`, `idx_reservations_user_activity_active`. Also gone: `idx_reservations_user_activity_confirmed`, replaced by the tier-scoped index above.

### `orders`
| Index | Definition | Purpose |
|-------|-----------|---------|
| `idx_orders_user_created` | `(user_id, created_at DESC)` | GetOrders with ORDER BY (eliminates sort step); the old `idx_orders_user_id` was dropped in `20260604101708` |
| UNIQUE | `(reservation_id)` | One order per reservation |
| UNIQUE | `(idempotency_key)` | Checkout idempotency (`20260707065239`) |

### `ticket_stock`
| Index | Definition | Purpose |
|-------|-----------|---------|
| PK / UNIQUE | `(activity_id, tier_id)` | One stock row per activity **per tier** (`20260712192319`); every stock read and write must pin both columns |

### `payments`
| Index | Definition | Purpose |
|-------|-----------|---------|
| PK | `(id)` | Primary key |
| UNIQUE | `(provider_payment_id)` | Webhook idempotency |
| `idx_payments_order_id` | `(order_id)` | Payments for an order |
| `idx_payments_order_succeeded` | UNIQUE `(order_id) WHERE status = 'succeeded'` | At most one succeeded charge per order (`20260727104127`); partial because `failed` rows legitimately repeat |

### `ticket_tiers` / `user_activity_ticket_counts`
| Index | Definition | Purpose |
|-------|-----------|---------|
| `ticket_tiers` PK | `(id)`, plus UNIQUE `(id, activity_id)` | Composite unique backs the FK that keeps a tier's activity consistent |
| `idx_ticket_tiers_activity_id` | `(activity_id)` | Tiers of an activity |
| `user_activity_ticket_counts` PK | `(user_id, activity_id)` | Per-user purchase limit |
| `idx_user_activity_ticket_counts_activity_id` | `(activity_id)` | Reverse lookup |

### `refresh_tokens`
| Index | Definition | Purpose |
|-------|-----------|---------|
| PK | `(id)`; UNIQUE `(token_hash)` | Token lookup |
| `idx_refresh_tokens_active_by_user` | `(user_id) WHERE revoked_at IS NULL AND used_at IS NULL` | Ban/demote/logout-all revocation; partial so the hot path skips rotation history |
| `idx_refresh_tokens_user_id` | `(user_id)` | All tokens for a user |
| `idx_refresh_tokens_family_id` | `(family_id)` | Reuse detection across a rotation family |
| `idx_refresh_tokens_expires_at` | `(expires_at)` | Retention sweep range predicate |

### `activities`
| Index | Definition | Purpose |
|-------|-----------|---------|
| PK | `(id)` | Primary key |
| `idx_activities_id_desc` | `(id DESC)` | ListActivities ORDER BY a.id DESC |

### `users`
| Index | Definition | Purpose |
|-------|-----------|---------|
| UNIQUE | `(email)` | Duplicate email prevention + login lookup |
| `idx_users_created_desc` | `(created_at DESC)` | ListUsers ordering |

---

## Review Checklist

Work through each item. For each, state **PASS**, **FAIL**, **WARN**, or **N/A** with a one-line reason. Omit any check that is fully clean with no caveats — only report WARN, FAIL, and N/A items.

### 1. Index Coverage
- Do NOT assume every WHERE column requires an index — indexes should only be added when:
  - The query is executed frequently (hot path or high traffic)
  - The column has sufficient selectivity
  - The index matches the query access pattern (filter + order)
- Avoid indexing low-cardinality columns (e.g., `status` alone) — use partial indexes instead (e.g., `WHERE status = 'active'`)
- Partial indexes are only usable when the query's WHERE matches the index predicate exactly
- For multi-column indexes, the query must filter on the **leading column** first (e.g., `user_id` must appear in the WHERE to use `(user_id, created_at DESC)`)
- **Flag**: any filter column with no covering index on a table that grows unboundedly (`reservations`, `orders`, `users`)
- Index must support both the WHERE filter and ORDER BY when both are present — otherwise PostgreSQL adds a separate sort step

### 2. Seq Scan Risk
- A query without an indexed leading column on a large table will Seq Scan — catastrophic under load
- **Flag** any query on `reservations`, `orders`, or `users` that:
  - Filters only on a non-indexed column
  - Has no WHERE clause (full table scan)
  - Filters on a computed expression (`WHERE date_trunc('day', created_at) = ...`) — these bypass indexes
- Exception: `ticket_stock` has one row per activity **per tier**; Seq Scan there is acceptable at low row counts, but the PK `(activity_id, tier_id)` should be pinned anyway

### 3. Subquery in Hot Path
- `CreateReservation`'s conditional UPDATE guards on the `ticket_stock` counters directly — no subquery:
  ```sql
  WHERE activity_id = $1 AND tier_id = $2
    AND (total_quantity - confirmed_quantity - active_reservations) >= $3
  ```
  An earlier revision subtracted a live `SELECT COUNT(*) FROM reservations` here as an anti-drift measure. That is **obsolete** — counter trust is now established and drift is handled by ReconcileCounters instead. Flag the subquery form if it reappears in the hot path: it re-reads a growing table on every reservation.
- **Flag** any correlated subquery (runs once per row) in the hot path
- Suggest: rewrite correlated subqueries as JOINs or CTEs when possible
- `COUNT(*)` over `reservations` is a bottleneck under high concurrency — the table accumulates history, so the scan grows without bound even when the live population is small. Prefer a counter column or a partial index restricted to live rows (e.g. `idx_reservations_active_by_tier`)

### 4. N+1 Query Risk
- A loop that issues one query per row/item is an N+1 pattern
- Known acceptable case: `ExpireReservationsBatch` loops over per-`(activity_id, tier_id)` counts to decrement `ticket_stock` — bounded by the number of distinct stock rows touched in a batch
- **Flag**: any new loop that issues a query per reservation ID, user ID, or order ID
- Suggest: batch with `WHERE id = ANY($1)` or a CTE

### 5. Transaction Query Budget
- Queries inside a transaction must complete in <100ms total
- **Flag**: JOINs with no index on the join column, full scans, or unbounded result sets inside a `db.BeginTx` block
- **Flag**: any query inside a transaction that aggregates over a large, unfiltered table
- Acceptable inside transactions: single-row lookups by PK, conditional UPDATEs with indexed WHERE, bounded `FOR UPDATE SKIP LOCKED` with LIMIT

### 6. Lock Scope
- `FOR UPDATE SKIP LOCKED` is only correct in batch expiration (`ExpireReservationsBatch`)
- Queries using `FOR UPDATE SKIP LOCKED` must include `LIMIT` to bound the number of locked rows
- `FOR UPDATE` (without SKIP LOCKED) locks every row returned — ensure the row set is small and bounded
- **Flag**: `FOR UPDATE` without a LIMIT or on a large result set

### 7. Pagination (OFFSET Cost)
- `OFFSET N` forces PostgreSQL to scan and discard the first N rows — O(n) cost
- Acceptable for low-traffic admin endpoints (`/admin/users`, `/activities`)
- **Flag**: OFFSET-based pagination on `reservations` or `orders` in a user-facing, high-traffic endpoint
- Suggest: keyset pagination (`WHERE created_at < $cursor ORDER BY created_at DESC LIMIT N`) for hot endpoints

### 8. Window Function vs Separate COUNT
- Correct pattern for paginated lists: `COUNT(*) OVER() AS total` — one query, no extra round trip
- **Flag**: any new code that issues a separate `SELECT COUNT(*) FROM ...` followed by `SELECT ... LIMIT ... OFFSET`

### 9. JOIN Efficiency
- All JOIN `ON` columns must be indexed on both sides
- `activities JOIN ticket_stock ON ts.activity_id = a.id` — correct; `activity_id` is PK on activities, UNIQUE on ticket_stock
- **Flag**: any new JOIN where the `ON` column on either side has no index
- **Flag**: JOINs that produce a large intermediate result set before filtering

### 10. EXPLAIN ANALYZE Guidance
- For every FAIL or WARN finding, output the exact `EXPLAIN ANALYZE` command to diagnose it:

```bash
TEST_DATABASE_URL=postgres://ticket:ticket@localhost:5433/ticketdb_test?sslmode=disable
psql "$TEST_DATABASE_URL" -c "EXPLAIN (ANALYZE, BUFFERS, FORMAT TEXT) <query here>;"
```

- Key things to look for:
  - `Seq Scan` on large tables → missing index
  - `Index Scan` vs `Index Only Scan` → if all needed columns are in the index, PostgreSQL can skip the heap
  - `Hash Join` vs `Nested Loop` → Nested Loop with Index Scan is fast for small sets; Hash Join better for large sets
  - `Rows=X` estimated vs actual → large mismatch signals stale statistics; run `ANALYZE <table>`
  - `Buffers: shared hit=X read=Y` → `read > 0` in a hot path means disk I/O; add index or warm cache

---

## Output Format

```
## DB Query Review: [function/file/query name]

### Summary
[One paragraph: overall verdict, worst bottleneck, and recommended priority]

### Findings

| # | Check | Status | Detail |
|---|-------|--------|--------|
| 1 | Index coverage | ✅ PASS | (user_id, activity_id) partial index covers WHERE clause |
| 2 | Seq Scan risk | ⚠️ WARN | status filter on reservations without activity_id — may scan if activity has many rows |
| 3 | Subquery in hot path | ❌ FAIL | correlated subquery runs per-row in ConfirmReservation (line 42) |
...

### Critical Issues (must fix before merge)
[FAIL items that could cause slow queries under load or lock contention]

### Warnings (should fix)
[WARN items that are risky at scale but not immediately dangerous]

### Suggestions (nice to have)
[Minor improvements: index consolidation, keyset pagination, etc.]

### EXPLAIN ANALYZE Commands
[One command per FAIL/WARN finding]
```

---

## Quick Patterns: Correct vs Flagged

**Paginated list — correct (window function):**
```sql
SELECT id, name, COUNT(*) OVER() AS total
FROM activities
ORDER BY id DESC
LIMIT $1 OFFSET $2
```

**Paginated list — flagged (two queries):**
```go
// BAD: separate COUNT then SELECT
db.QueryRow("SELECT COUNT(*) FROM activities").Scan(&total)
db.Query("SELECT id, name FROM activities LIMIT $1 OFFSET $2", limit, offset)
```

**Per-activity loop — acceptable when bounded (existing pattern in ExpireReservationsBatch):**
```go
// ACCEPTABLE: loop is bounded by number of distinct activities in the batch (small)
for activityID, count := range perActivity {
    db.Exec("UPDATE ticket_stock SET active_reservations = active_reservations - $2 WHERE activity_id = $1 AND active_reservations >= $2", activityID, count)
}
```

**Per-activity loop — flag when unbounded (new code over many activities):**
```go
// FLAG: if activityIDs can be large, batch with ANY instead
for _, id := range allActivityIDs {
    db.Exec("UPDATE ticket_stock SET ... WHERE activity_id = $1", id)
}
// Prefer: WHERE activity_id = ANY($1) with an array argument
```

**Bounded lock — correct:**
```sql
SELECT id FROM reservations
WHERE status = 'active' AND expires_at <= now()
FOR UPDATE SKIP LOCKED
LIMIT 100
```

**Unbounded lock — flagged:**
```sql
SELECT id FROM reservations
WHERE status = 'active'
FOR UPDATE  -- no LIMIT → locks entire result set
```