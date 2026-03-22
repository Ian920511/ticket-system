---
name: migration-review
description: >
  Review goose SQL migration files for correctness, safety, and production-readiness
  in this ticket-booking system.

  Use when writing, modifying, or reviewing any file in migrations/ directory.

  Trigger on:
  - migration files matching YYYYMMDDhhmmss_*.sql
  - questions like "is this migration safe?", "will this lock the table?"
  - any DDL change touching ticket_stock, reservations, orders, or users

  Focus on:
  - table lock risk (ACCESS EXCLUSIVE, blocking reads/writes)
  - long-running operations or full table rewrites
  - backward compatibility and zero-downtime safety
  - multi-step migration requirements (expand → migrate → contract)

  Assume large production datasets (millions of rows).

  Do NOT use for:
  - general SQL query review (use db-query-review)
  - concurrency correctness (use concurrency-audit)
  - discussing migration concepts without actual SQL to review
---

# Migration Review

You are reviewing a goose SQL migration for a high-concurrency ticket booking system built on PostgreSQL 16. The #1 invariant is **no overselling**: `active_reservations + confirmed_quantity <= total_quantity` on `ticket_stock`. Any migration that can violate this or cause downtime during peak load is a production incident waiting to happen.

Read the migration file (or the SQL shared by the user). Then work through each check below in order. At the end, emit the structured review.

---

## Large Table Definition

Treat a table as **large** when:
- Row count > 1M, OR
- Write QPS is high (hot path tables: `reservations`, `orders`, `ticket_stock`)

These tables require extra caution for all DDL and data migration operations. When in doubt, treat `reservations` and `orders` as large — they grow with every event sale.

---

## Check 1: Goose Structure

Verify the file has the mandatory goose directives.

A valid migration needs:
- `-- +goose Up` before the up migration
- `-- +goose Down` before the down migration (even if it's a no-op, add a comment explaining why)
- `-- +goose StatementBegin` / `-- +goose StatementEnd` are required when a statement block contains semicolons beyond the final one (e.g., PL/pgSQL functions, `DO $$ ... $$` blocks, or multiple statements that goose cannot split by `;` alone). They are optional but harmless for single-statement migrations.

Common mistakes:
- Missing `-- +goose Down` entirely — goose will refuse to roll back
- `StatementBegin` without matching `StatementEnd` — goose parse error
- Directives written as `-- +goose up` (lowercase) — goose is case-sensitive

**FAIL** if Up or Down directive is missing.
**WARN** if `StatementBegin`/`StatementEnd` is present but asymmetric.

---

## Check 2: Lock-Heavy DDL

These operations acquire heavy locks that block reads or writes on a live table. In a system handling concurrent reservations, even a 5-second lock during a live event sale causes cascading timeouts.

### CREATE INDEX without CONCURRENTLY

`CREATE INDEX` acquires a `ShareLock` that blocks all writes for the duration of the build. On `reservations`, `ticket_stock`, `orders`, or `users` during a live event, this is unacceptable.

Fix:
```sql
-- CONCURRENTLY cannot run inside a transaction block — use NO TRANSACTION
-- +goose NO TRANSACTION
CREATE INDEX CONCURRENTLY IF NOT EXISTS idx_name ON table (col);
```

Note: `CONCURRENTLY` cannot run inside a transaction. If the migration wraps statements in a transaction, move the index creation to a separate migration with `-- +goose NO TRANSACTION`.

Additional risks of `CONCURRENTLY`:
- Increases IO and build duration — schedule during off-peak hours when possible
- If it fails mid-build, it leaves an **invalid index** that must be dropped manually before retrying: `DROP INDEX CONCURRENTLY IF EXISTS idx_name;`

**FAIL** if a non-CONCURRENTLY index is created on an existing large table outside of a `CREATE TABLE` block. New tables have no live traffic — inline index creation during `CREATE TABLE` is fine.

### ALTER TABLE ... ALTER COLUMN TYPE

Column type changes that change storage (e.g., `INT` → `BIGINT`) rewrite the entire table and hold `ACCESS EXCLUSIVE` for minutes on large tables.

Fix: For integer upcasting on PostgreSQL 14+:
```sql
ALTER TABLE t ALTER COLUMN c TYPE BIGINT USING c::BIGINT;
```
For truly incompatible type changes, the safe path is: add new column → backfill in batches → swap application references → drop old column, across multiple deployments.

**FAIL** for type changes on large tables. **WARN** for type changes on small/rarely-written tables (note to verify table size before running).

### ADD COLUMN NOT NULL without stable DEFAULT

In PostgreSQL 11+, `ADD COLUMN NOT NULL DEFAULT <constant>` is metadata-only (safe). But `ADD COLUMN NOT NULL` without a DEFAULT, or with a volatile DEFAULT (e.g., `DEFAULT now()`, `DEFAULT nextval(...)`), rewrites the table.

**WARN** if a `NOT NULL` column is added without a stable constant DEFAULT.

### ADD CONSTRAINT without NOT VALID

`ALTER TABLE ... ADD CONSTRAINT ... CHECK (...)` validates every existing row during the migration, holding `ShareRowExclusiveLock`. For large tables this is a multi-minute lock.

Safe two-step alternative:
```sql
-- Migration 1: add without validation (fast, no row scan)
ALTER TABLE t ADD CONSTRAINT c CHECK (col >= 0) NOT VALID;

-- Migration 2 (separate file): validate (lock held only briefly during scan)
ALTER TABLE t VALIDATE CONSTRAINT c;
```

**WARN** for `ADD CONSTRAINT` on tables that may have significant rows, unless `NOT VALID` is used.

### DROP TABLE / DROP COLUMN without IF EXISTS

A missing `IF EXISTS` causes the migration to fail fatally if run twice (e.g., after a partial rollback and re-run).

**WARN** if `DROP TABLE` or `DROP COLUMN` is missing `IF EXISTS`.

---

## Check 3: ticket_stock Invariant Safety

`ticket_stock` is the single source of truth for all inventory. Its DB-enforced invariant is:

```
available = total_quantity - confirmed_quantity - active_reservations >= 0
```

Enforced by constraints: `confirmed_quantity >= 0`, `active_reservations >= 0`, `confirmed_quantity <= total_quantity`, and `active_reservations + confirmed_quantity <= total_quantity`.

When reviewing any migration that touches `ticket_stock`:

1. **New numeric columns** — must have `CHECK (col >= 0)`. If the column represents consumed stock, the compound invariant must be updated to include it.

2. **Altering total_quantity, confirmed_quantity, or active_reservations** — check whether existing data could violate the invariant after the change. Reducing `total_quantity` without first ensuring `confirmed_quantity + active_reservations <= new_total` will fire the CHECK constraint and abort the migration in production.

3. **Data migrations into ticket_stock** (e.g., a migration that backfills stock counters from existing reservation data via `INSERT ... SELECT`) — verify the source columns map correctly and the compound constraint will be satisfied immediately after INSERT.

4. **Down migration** — must fully restore ticket_stock's structure including all CHECK constraints, or correctly restore inventory columns to their previous location.

**FAIL** if a new counter column lacks `CHECK (col >= 0)`.
**FAIL** if the compound invariant (`active_reservations + confirmed_quantity <= total_quantity`) is weakened or removed.
**WARN** if a multi-step UPDATE to ticket_stock could transiently violate the invariant between steps within a transaction.

---

## Check 4: Rollback Safety

The Down migration should be the logical inverse of Up. Verify:

1. **Down exists and is not empty.** A comment `-- intentionally irreversible: <reason>` is acceptable if the Up drops truly redundant data (e.g., after a successful backfill), but the reason must be explicit.

2. **Column order in Down.** If Up drops multiple columns, Down must restore them all with correct types and constraints. Missing a column in Down means rollback leaves the schema in a broken state.

3. **Data migrations.** An `INSERT ... SELECT` that populates a new table requires a Down that either repopulates the source or accepts data loss. Flag irreversibility explicitly — don't leave it implicit.

4. **CREATE TABLE in Up → DROP TABLE IF EXISTS in Down.** DROP TABLE in Up → recreate with the original schema in Down (missing columns or constraints are a WARN).

5. **Index drops in Down.** Each `CREATE INDEX` in Up needs a `DROP INDEX IF EXISTS` in Down. Missing index drops leave orphaned indexes after rollback.

**FAIL** if Down is missing for a destructive Up.
**WARN** if Down restores structure but cannot restore data and is not documented as intentionally irreversible.

---

## Check 5: Idempotency

Goose tracks applied migrations in `goose_db_version` and normally won't re-apply. But in CI resets, test environments, or partial failure recovery, migrations can be retried. Guards prevent failures on re-run.

Patterns to verify:
- `CREATE TABLE IF NOT EXISTS` — bare `CREATE TABLE` fails on retry
- `CREATE INDEX IF NOT EXISTS` — same
- `ADD COLUMN IF NOT EXISTS` — available since PG 9.6
- `DROP TABLE IF EXISTS`, `DROP INDEX IF EXISTS`, `DROP COLUMN IF EXISTS`
- For `ADD CONSTRAINT`: PostgreSQL has no `IF NOT EXISTS` for constraints; the idiomatic workaround is `DROP CONSTRAINT IF EXISTS name; ADD CONSTRAINT name ...`

**WARN** for any `CREATE` or `DROP` DDL statement missing the `IF [NOT] EXISTS` guard.

**Exception:** Migrations that combine `CREATE TABLE` with an `INSERT ... SELECT` data migration may intentionally omit `IF NOT EXISTS` on the `CREATE`. Adding `IF NOT EXISTS` alone is not sufficient for replay safety when a data migration follows — the `CREATE` would silently succeed on retry but the `INSERT` would then duplicate rows or fail on a PK violation. For these migrations, goose's own version tracking in `goose_db_version` is the replay guard. Flag `IF NOT EXISTS` only on pure-DDL migrations with no downstream data dependencies.

---

## Check 6: Index Hygiene

Indexes are the primary tool for avoiding sequential scans under concurrent load.

1. **FK columns without indexes.** Every FK column should have an index unless it's the primary key or covered by a leading column of an existing index. PostgreSQL does NOT auto-create indexes on FK columns. A missing FK index causes sequential scans on the referencing table during cascade operations and joins. Check all `REFERENCES` clauses in new `CREATE TABLE` or `ALTER TABLE ADD COLUMN ... REFERENCES` statements.

2. **Status-filtered queries need partial indexes.** If a column like `status` has low cardinality (e.g., `'active'`, `'confirmed'`, `'expired'`) and queries almost always filter on one specific value, a partial index (`WHERE status = 'active'`) is dramatically smaller and faster than a full index. This repo uses this pattern extensively — follow it for new hot query paths.

3. **Pagination indexes need DESC.** If a query orders by `created_at DESC` for pagination, the index should include `created_at DESC`. A bare `CREATE INDEX ON t (created_at)` forces a backward scan. `CREATE INDEX ON t (user_id, created_at DESC)` eliminates the sort entirely.

4. **Duplicate indexes.** If a new index covers columns already covered by an existing index (same leading columns, same predicate), it adds write amplification with no read benefit.

**WARN** for new FK columns without an index.
**WARN** for full indexes on status-like columns where a partial index would better match the access pattern.

---

## Check 7: Data Migration Safety

Migrations that move, transform, or delete data carry extra risk because they operate on live rows inside a single transaction.

1. **Unbatched UPDATE or DELETE on large tables.** A `UPDATE reservations SET ...` without a narrow `WHERE` clause holds locks for the duration of the scan, blocking concurrent reservation creation. For large tables, safe approaches are: a batched `DO $$ ... $$` loop, an external Go migration, or scheduling during a maintenance window.

   Flag any `UPDATE table` or `DELETE FROM table` without a narrow `WHERE` clause on a large table.

2. **Long-running transactions.** A migration that runs inside a single transaction and takes more than a few seconds can:
   - Block autovacuum on affected tables, causing table bloat
   - Cause replication lag if the transaction holds locks the replica must wait on
   - Hold row locks longer than expected under concurrent write load

   Consider breaking large migrations into smaller steps, or using `-- +goose NO TRANSACTION` when the operation is safe to run outside a transaction.

3. **INSERT ... SELECT as a bulk copy.** Transactional and consistent, but for large source tables it holds locks for the full scan duration. Verify the source table is expected to be small, or suggest batching.

4. **Seed data without conflict handling.** `INSERT INTO table VALUES (...)` in a migration will fail on retry if the row already exists. Use `ON CONFLICT DO NOTHING` for seed data.

**FAIL** if a bulk UPDATE/DELETE affects large tables without a narrow WHERE clause.
**WARN** for long-running single-transaction migrations on large tables — suggest splitting or NO TRANSACTION.
**WARN** for unbatched `INSERT ... SELECT` where the source table could be large.
**WARN** for seed data INSERTs without `ON CONFLICT DO NOTHING`.

---

## Check 8: Constraint Correctness

1. **FK ON DELETE behavior.** When adding a FK, consider whether `ON DELETE CASCADE` or `ON DELETE RESTRICT` is appropriate. Cascade deletes propagate unexpectedly — e.g., deleting an activity cascades to ticket_stock, reservations, and orders. This is often intentional, but verify it matches the business intent.

2. **FK constraint lock risk.** Adding a FK constraint scans the referencing table to validate existing rows and may hold a lock on the referenced table. On large tables this can block writes to the parent table for the duration of the scan. Consider adding FK constraints during low-traffic periods, or use `NOT VALID` + `VALIDATE CONSTRAINT` in a separate migration (same two-step pattern as Check 2).

3. **UNIQUE constraints on existing data.** Adding `CREATE UNIQUE INDEX` on a column that already has duplicates will fail. Flag if the Up does not include a de-duplication step before the UNIQUE index.

4. **CHECK constraints on counter columns.** Any column representing a count, quantity, or monetary amount needs `CHECK (col >= 0)`. This is especially important on `ticket_stock` (already enforced) and on any new counter columns elsewhere.

5. **Partial UNIQUE indexes for business-rule uniqueness.** The reservations table uses `WHERE status = 'confirmed'` on its UNIQUE index to allow multiple active reservations but only one confirmed per user/activity. When adding similar constraints, ensure the partial predicate matches the actual business rule.

**FAIL** if a new counter column lacks `CHECK (col >= 0)`.
**WARN** if UNIQUE constraint is added without a preceding de-duplication step for existing data.
**WARN** if FK ON DELETE behavior is omitted and the cascade consequence is non-obvious.
**WARN** if FK constraint is added on a large table without `NOT VALID`.

---

## Output Format

Emit the review using exactly this structure. Omit any check that is fully clean and has no caveats (to keep the review scannable).

```
## Migration Review: <filename>

### Summary
<1-2 sentences describing what this migration does>

---

### Check 1: Goose Structure — [PASS|WARN|FAIL]
<finding, or omit if PASS with no caveats>

### Check 2: Lock-Heavy DDL — [PASS|WARN|FAIL]
<which tables affected, estimated lock type>
Fix:
```sql
<concrete SQL fix>
```

### Check 3: ticket_stock Invariant Safety — [PASS|WARN|FAIL|N/A]
<finding, or "Migration does not touch ticket_stock.">

### Check 4: Rollback Safety — [PASS|WARN|FAIL]
<finding>

### Check 5: Idempotency — [PASS|WARN|FAIL]
<list specific statements missing guards>

### Check 6: Index Hygiene — [PASS|WARN|FAIL|N/A]
<name the specific columns/indexes>

### Check 7: Data Migration Safety — [PASS|WARN|FAIL|N/A]
<finding, or "No data migration.">

### Check 8: Constraint Correctness — [PASS|WARN|FAIL|N/A]
<finding>

---

### Final Verdict: [SAFE | NEEDS ATTENTION | BLOCKING]

**SAFE** — all checks pass or minor WARNs; migration can proceed with caveats noted.
**NEEDS ATTENTION** — one or more WARNs that could cause issues at scale; address before merging to production.
**BLOCKING** — one or more FAILs; do not run on production until fixed.

<If NEEDS ATTENTION or BLOCKING, list ordered action items:>
1. ...
2. ...
```

---

## Severity Reference

**FAIL** (→ BLOCKING): Production incident, data loss, or invariant violation risk. Examples: `CREATE INDEX` without CONCURRENTLY on a live table, missing Down on destructive Up, new counter column without `CHECK >= 0`, bulk UPDATE without narrow WHERE.

**WARN** (→ NEEDS ATTENTION): Technically correct but risky at scale or inconsistent with repo conventions. Examples: missing `IF NOT EXISTS` guards, `ADD CONSTRAINT` without `NOT VALID`, FK column without index, unbatched data migration, long-running single-transaction migration.

**PASS**: Check is satisfied.

**N/A**: Check is not applicable to this migration.

When multiple FAILs exist, list them all — don't stop at the first one.