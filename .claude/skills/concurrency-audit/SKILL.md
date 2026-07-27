---
name: concurrency-audit
description: >
  Audit Go code for concurrency correctness in a high-concurrency ticket system,
  focusing on preventing overselling, race conditions, deadlocks, and
  ticket_stock invariant violations. Use when modifying reservation, stock,
  or payment logic — or any code touching ticket_stock, reservations, or orders.
  Trigger on concurrency-related review, transaction safety, or inventory logic changes.
  Do NOT use for Auth, Activity CRUD, config changes, or any code unrelated to
  inventory, reservation, or payment logic.
---

# Concurrency Audit

You are auditing Go code in a high-concurrency ticket booking system. The #1 requirement is **preventing overselling**. All critical invariants are enforced at the database level; application code must never bypass them.

## Core Invariant

```
available_stock = ticket_stock.total_quantity
               - ticket_stock.confirmed_quantity
               - ticket_stock.active_reservations
```

This holds **per `(activity_id, tier_id)` row**. `ticket_stock`'s primary key is the composite `(activity_id, tier_id)` since `20260712192319_contract_swap_ticket_stock_primary_key.sql` — one activity owns one stock row per ticket tier.

Every stock check must use this derived value. The `activities` table holds **no stock data**.

Reservations and orders carry a `quantity` (`20260712171652`), so every counter moves by `$n`, not by 1.

---

## Hot Path Definition

The reservation creation and confirmation flows are hot paths:
- High concurrency, must be lock-efficient
- Must avoid blocking operations and `SELECT FOR UPDATE`
- Must use conditional UPDATE as the sole concurrency control mechanism

All correctness and optimization rules are most critical in these paths.

---

## Audit Checklist

Work through each item. For each finding, state: **PASS**, **WARN**, **FAIL**, or **N/A**, with a one-line reason. Omit any check that is fully clean with no caveats — only report WARN, FAIL, and N/A items.

### 1. Conditional UPDATE Pattern (Hot Path)
- Stock increments/decrements on `ticket_stock` use a **conditional UPDATE with WHERE guard** — not a SELECT then UPDATE
- The WHERE clause validates availability atomically (e.g., `AND (total_quantity - confirmed_quantity - active_reservations) >= $3` for a quantity of `$3`)
- **No `SELECT FOR UPDATE`** in the main reservation creation path
- After the UPDATE, `RowsAffected() == 0` (or `sql.ErrNoRows` on RETURNING) is treated as sold-out, not as an error to retry blindly

### 1b. Composite Key Addressing (Hot Path)
- Every `ticket_stock` statement — read or write — filters on **both** `activity_id` **and** `tier_id`
- An `activity_id`-only WHERE is a FAIL, not a style issue: it matches every tier of that activity, so one tier's reservation silently moves another tier's counters
- `RETURNING` / drift checks are meaningless if the WHERE addressed more than one row — confirm the predicate pins exactly one stock row

### 2. SELECT FOR UPDATE — Usage Rules
- `FOR UPDATE SKIP LOCKED` is used **only** in batch expiration (`ExpireReservationsBatch`)
- `FOR UPDATE` (without SKIP LOCKED) is allowed only when:
  - Protecting non-stock state transitions (e.g., reservation status change)
  - Enforcing uniqueness or preventing double-processing
- Any use of `FOR UPDATE` in the hot path (reservation creation/confirmation) must be flagged — conditional UPDATE must be used instead

### 3. Transaction Atomicity
- Every state mutation that touches both `ticket_stock` and `reservations`/`orders` is inside a single `db.BeginTx` / `tx.Commit` block
- `defer tx.Rollback()` is present immediately after `BeginTx`
- No stock counter is updated outside a transaction

### 4. Lock Ordering (Deadlock Prevention)
- Within a transaction, operations follow this consistent order:
  1. Read user status (ban check)
  2. Read/validate reservation state
  3. UPDATE ticket_stock (guarded by WHERE)
  4. INSERT/UPDATE reservation or order
- Any deviation from this order across code paths is a deadlock risk — flag it

### 5. Transaction Duration (100ms Limit)
- No network calls, HTTP requests, Redis operations, or file I/O inside a transaction
- No `time.Sleep` or blocking operations inside a transaction
- Heavy computation (e.g., loops over large result sets) is not inside a transaction

### 6. Idempotency Under Retry
- INSERT operations use `ON CONFLICT DO NOTHING` or unique constraint guards where appropriate
- Re-running the same operation does not double-count stock (e.g., double-increment `active_reservations`)
- Partial failures leave the DB in a consistent state (rollback restores all changes)

### 7. Drift Detection
- After any conditional UPDATE on `ticket_stock`, `RowsAffected()` is checked
- `RowsAffected() == 0` when decrementing returns `ErrActiveReservationsDrift` (not silently ignored)
- Code does not assume counters are always accurate; reconciliation path exists

### 8. DB Constraints as Final Safeguard
- Code does not disable or work around these `ticket_stock` CHECK constraints (`20260320000001_create_ticket_stock.sql`), each enforced **per row**, i.e. per `(activity_id, tier_id)`:
  - inline column checks: `total_quantity >= 0`, `confirmed_quantity >= 0`, `active_reservations >= 0`
  - `chk_ts_confirmed_le_total` — `confirmed_quantity <= total_quantity`
  - `chk_ts_active_plus_confirmed_le_total` — `active_reservations + confirmed_quantity <= total_quantity`
- Application logic does not assume the DB constraint will never fire — it treats a constraint violation as a bug signal

### 9. Uniqueness / Duplicate Prevention

Uniqueness is scoped to **user + tier**, not user + activity (rescoped in `20260712192321`). Both live reservation states are covered by UNIQUE partial indexes:

| Index | Scope | Migration |
|-------|-------|-----------|
| `idx_reservations_user_tier_active` | `(user_id, tier_id) WHERE status = 'active'` | `20260726114805` |
| `idx_reservations_user_tier_confirmed` | `(user_id, tier_id) WHERE status = 'confirmed'` | `20260712192321` |
| `idx_payments_order_succeeded` | `(order_id) WHERE status = 'succeeded'` — at most one charge per order | `20260727104127` |

- An application-level `SELECT EXISTS` guard followed by a separate INSERT is **check-then-act** and does not prevent duplicates on its own — concurrent callers pass it simultaneously. It is acceptable only as a fast path in front of the DB constraint, never as the guarantee
- Serialisation supplied by Redis (queue SETNX, locks) does **not** count as covering these cases: CLAUDE.md requires the invariant to rest on database constraints, and the guard lives in a different datastore
- Double-confirmation or double-payment is blocked by `ON CONFLICT DO NOTHING` on orders insert plus the unique indexes above
- Flag any new live reservation state that has no corresponding partial unique index

### 10. Isolation Level Awareness
- Code uses **Read Committed** (default) — it does not rely on Repeatable Read or Serializable semantics
- Any phantom-read risk is addressed by conditional UPDATEs (not by changing isolation level)

### 11. Cross-Transaction Safety
- Multiple concurrent transactions must not violate stock invariants
- Conditional UPDATE is the sole authority for stock mutation — no other mechanism may modify stock counters
- Code must not rely on prior reads to guarantee correctness (TOCTOU risk)
- All decisions that affect stock must be enforced within the same SQL statement

### 12. Failure Semantics
- `RowsAffected == 0` must be interpreted based on context — never treated as a generic error:
  - Reservation create → sold out (`ErrSoldOut`)
  - Confirm → drift or double-confirm (`ErrActiveReservationsDrift`)
  - Cancel/expire → drift (`ErrActiveReservationsDrift`)
- Code must not blindly retry on zero rows without checking context
- Each zero-row outcome must map to a specific domain error

### 13. Observability
- All stock mutations must be logged with: `activity_id`, delta (change amount), resulting counter values
- Failed conditional UPDATEs (`RowsAffected == 0`) must be logged with full context
- High contention or frequent failures must be observable via structured logs or metrics

---

## Output Format

```
## Concurrency Audit: [function/file name]

### Summary
[One paragraph: overall verdict and key risks]

### Findings

| # | Check | Status | Detail |
|---|-------|--------|--------|
| 1 | Conditional UPDATE pattern | ✅ PASS | Uses WHERE guard with inline count |
| 2 | SELECT FOR UPDATE scope | ⚠️ WARN | FOR UPDATE used in non-batch path (line 42) — risky but not immediately overselling |
| 3 | Transaction atomicity | ❌ FAIL | stock update outside tx (line 87) |
...

### Critical Issues (must fix before merge)
[List only FAIL items that could cause overselling or data corruption]

### Warnings (should fix)
[List items that are risky but not immediately dangerous]

### Suggestions (nice to have)
[Minor improvements]
```

---

## Quick Reference: Correct Patterns

These mirror `internal/repository/reservation_repo.go`. Every one of them pins a single stock row with `activity_id` **and** `tier_id`, and moves counters by `$3` (the reservation quantity).

**Create reservation (stock increment):**
```sql
UPDATE ticket_stock
SET active_reservations = active_reservations + $3
WHERE activity_id = $1 AND tier_id = $2
  AND (total_quantity - confirmed_quantity - active_reservations) >= $3
RETURNING active_reservations
-- If ErrNoRows → sold out (appErr.ErrSoldOut), not a system error
```

The guard reads the `active_reservations` counter directly. An earlier revision subtracted a live `COUNT(*)` over `reservations` instead; that form is **obsolete** — flag it if it reappears.

**Confirm reservation (swap active → confirmed):**
```sql
UPDATE ticket_stock
SET confirmed_quantity  = confirmed_quantity + $3,
    active_reservations = active_reservations - $3
WHERE activity_id = $1 AND tier_id = $2
  AND confirmed_quantity + $3 <= total_quantity
  AND active_reservations >= $3
-- If RowsAffected == 0 → ErrActiveReservationsDrift (drift or double-confirm)
```

**Release confirmed stock (refund):**
```sql
UPDATE ticket_stock
SET confirmed_quantity = confirmed_quantity - $3
WHERE activity_id = $1 AND tier_id = $2
  AND confirmed_quantity >= $3
-- If RowsAffected == 0 → ErrConfirmedQuantityDrift
```

**Expire/cancel (stock decrement):**
```sql
UPDATE ticket_stock
SET active_reservations = active_reservations - $3
WHERE activity_id = $1 AND tier_id = $2
  AND active_reservations >= $3
-- If RowsAffected == 0 → ErrActiveReservationsDrift
```

**Counter repair (`ReconcileCounters` only) — the one legitimate absolute assignment:**
```sql
UPDATE ticket_stock
SET active_reservations = $3          -- observed actual, not a delta
WHERE activity_id = $1 AND tier_id = $2
  AND active_reservations = $4        -- expected counter; CAS guard
```
This assigns an absolute value derived from an earlier read, which looks like the read-modify-write that CLAUDE.md forbids. It is **not** — the prior value is re-asserted in the WHERE clause, so the write is a compare-and-swap and a concurrent change makes it a no-op. Every column in the WHERE belongs to the target row, so EvalPlanQual's re-check after a lock wait evaluates against current reality and declines a stale observation.

Do not flag this. **Do** flag any absolute `SET` on a stock counter that lacks the expected-value guard, and any CAS whose WHERE references another table (EvalPlanQual will not re-check those, and the stale-snapshot race returns).

A `check_violation` (SQLSTATE `23514`) here means the repair itself would break the invariant; the tier is recorded as failed and skipped rather than aborting the sweep.

**Batch expiration only:**
```sql
SELECT ... FROM reservations
WHERE status = 'active' AND expires_at <= now()
FOR UPDATE SKIP LOCKED
LIMIT $1
```
