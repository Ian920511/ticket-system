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

Every stock check must use this derived value. The `activities` table holds **no stock data**.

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
- The WHERE clause validates availability atomically (e.g., `AND (total_quantity - confirmed_quantity - active_reservations) > 0`)
- **No `SELECT FOR UPDATE`** in the main reservation creation path
- After the UPDATE, `RowsAffected() == 0` (or `sql.ErrNoRows` on RETURNING) is treated as sold-out, not as an error to retry blindly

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
- Code does not disable or work around these DB CHECK constraints:
  - `confirmed_quantity >= 0`
  - `active_reservations >= 0`
  - `active_reservations + confirmed_quantity <= total_quantity`
- Application logic does not assume the DB constraint will never fire — it treats a constraint violation as a bug signal

### 9. Uniqueness / Duplicate Prevention
- Duplicate active reservations per user+activity are prevented by both:
  - Application-level check inside the transaction
  - DB unique partial index (`idx_reservations_user_activity_confirmed` or equivalent)
- Double-confirmation or double-payment is blocked by `ON CONFLICT DO NOTHING` on orders insert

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

**Create reservation (stock increment) — current canonical form (matches `reservation_repo.go`):**
```sql
UPDATE ticket_stock
SET active_reservations = active_reservations + 1
WHERE activity_id = $1
  AND (
    total_quantity - confirmed_quantity - (
      SELECT COUNT(*) FROM reservations r
      WHERE r.activity_id = $1 AND r.status = 'active'
    )
  ) > 0
RETURNING active_reservations
-- If ErrNoRows → sold out
-- The live COUNT(*) instead of the active_reservations counter is DELIBERATE
-- (anti-drift; documented in code). Do NOT flag it as a deviation.
-- The counter-arithmetic form `(total_quantity - confirmed_quantity - active_reservations) > 0`
-- becomes canonical only after counter trust is established (roadmap item R-16).
```

**Confirm reservation (swap active → confirmed):**
```sql
UPDATE ticket_stock
SET confirmed_quantity  = confirmed_quantity + 1,
    active_reservations = active_reservations - 1
WHERE activity_id = $1
  AND confirmed_quantity < total_quantity
  AND active_reservations > 0
-- If RowsAffected == 0 → drift or double-confirm
```

**Expire/cancel (stock decrement):**
```sql
UPDATE ticket_stock
SET active_reservations = active_reservations - $2
WHERE activity_id = $1
  AND active_reservations >= $2
-- If RowsAffected == 0 → ErrActiveReservationsDrift
```

**Batch expiration only:**
```sql
SELECT ... FROM reservations
WHERE status = 'active' AND expires_at <= now()
FOR UPDATE SKIP LOCKED
LIMIT $1
```
