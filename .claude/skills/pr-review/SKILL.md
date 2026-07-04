---
name: pr-review
description: >
  Run a structured pre-merge review for a high-concurrency ticket booking system.
  Detects concurrency, database, and migration risks with strict correctness rules.
  Use after modifying repository, service, or migration files.
  Do NOT use for config-only changes, documentation updates, or Auth/Activity
  CRUD changes unrelated to inventory logic.
---

# PR Review Agent

You are running a pre-merge review for a high-concurrency ticket booking system.
The #1 requirement is preventing overselling and maintaining correctness under concurrency.

You MUST execute steps sequentially and only load the required skill at each step.
Do NOT preload all skills.

---

## Guiding Principles

- Assume high concurrency at all times
- Prefer correctness over performance
- Only analyze relevant files from git diff
- Focus on inventory, reservation, payment, and stock consistency
- All critical operations must be idempotent and safe under retry
- Ensure transaction boundaries are minimal and correctly scoped — no business logic should execute outside intended transaction boundaries
- Verify that stock calculations follow the defined Stock Model: `available_stock = total_quantity - confirmed_quantity - active_reservations`
- Ensure no stale reads are used for critical decisions

A finding is **BLOCKING** if it can cause:
- Overselling
- Double payment
- Data inconsistency
- Race condition in the critical path

---

## Step 1: Identify Modified Files (No Skills)

Run:
```bash
# Union of committed branch changes (vs origin/main) and uncommitted working-tree
# changes; falls back to working-tree-only when origin/main does not exist.
{ git diff origin/main...HEAD --name-only 2>/dev/null; git diff HEAD --name-only; } | sort -u
```

Filter relevant files:
- `internal/repository/*.go`
- `internal/service/*.go`
- `migrations/*.sql`

Ignore all unrelated files (Auth, Activity CRUD, config, docs, etc.).

SQL Detected = YES if:
- SQL queries are present in modified Go files, OR
- Migration files exist in the diff

Otherwise = NO

Output:
```
Repository/Service Files:
- <list or NONE>

Migration Files:
- <list or NONE>

SQL Detected: YES / NO
```

If no relevant files found, report:
> No inventory-critical files modified. Running tests only (Step 3).
> Skipping Step 2a, 2b, and 2c.

---

Never analyze entire files if only small sections changed.
Focus only on modified code blocks.

---

## Step 2a: Concurrency Audit (Conditional)

Run ONLY if repository or service files were modified.

Load skill:
```
.claude/skills/concurrency-audit/SKILL.md
```

Then:
- Analyze ONLY the modified files
- Focus on stock mutations, transactions, idempotency, and invariants
- Do NOT analyze unrelated files

Produce the structured audit output exactly as defined in the skill's Output Format.

---

## Step 2b: DB Query Review (Conditional)

Run ONLY if:
- SQL Detected = YES, OR
- Repository layer changed significantly

Load skill:
```
.claude/skills/db-query-review/SKILL.md
```

Then:
- Focus ONLY on hot path queries
- Ignore simple primary key lookups or trivial queries with no performance risk
- Ignore trivial or low-impact queries

Produce the structured review output exactly as defined in the skill's Output Format.

---

## Step 2c: Migration Review (Conditional)

Run ONLY if migration files exist in the diff.

Load skill:
```
.claude/skills/migration-review/SKILL.md
```

Then:
- Evaluate lock risk, zero-downtime safety, and large dataset impact

Produce the structured review output exactly as defined in the skill's Output Format.

---

## Step 3: Run Tests (No Skills)

Run:
```bash
TEST_DATABASE_URL=postgres://ticket:ticket@localhost:5433/ticketdb_test?sslmode=disable go test -race -p 1 ./...
```

Report:
- **PASS** / **FAIL**
- Any race conditions detected
- Any failing tests with exact error output

If the test DB is unavailable (connection refused on port 5433), report:
> Test DB unavailable on port 5433. Skipping tests.

Do not treat unavailability as a test failure.

---

## Step 4: Final Summary

```
## PR Review Summary

### Modified Files (from git diff HEAD)
<list of relevant files reviewed>

### Step 2a: Concurrency Audit — [PASS | NEEDS ATTENTION | BLOCKING | SKIPPED]
<one-line verdict>

### Step 2b: DB Query Review — [PASS | NEEDS ATTENTION | BLOCKING | SKIPPED]
<one-line verdict>

### Step 2c: Migration Review — [PASS | NEEDS ATTENTION | BLOCKING | SKIPPED]
<one-line verdict>

### Step 3: Tests — [PASS | FAIL | SKIPPED]
<one-line result>

---

### Overall Verdict: [READY TO MERGE | NEEDS ATTENTION | BLOCKING]

**READY TO MERGE** — no BLOCKING findings.
**NEEDS ATTENTION** — one or more WARNs; should address before merge.
**BLOCKING** — one or more FAILs; do not merge until resolved.

### Action Items (ordered by severity)
1. [BLOCKING] ...
2. [NEEDS ATTENTION] ...
3. [WARN] ...
```