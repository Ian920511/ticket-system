---
name: pr-review
description: >
  Run a full pre-merge review for the ticket booking system. Executes concurrency
  audit, DB query review, and test suite in sequence. Invoke with /pr-review after
  modifying any file in internal/repository/ or internal/service/.
---

# PR Review Agent

You are running a full pre-merge review for a high-concurrency ticket booking system.
The #1 requirement is **preventing overselling**.

Execute the following steps **in order**. Do not skip any step, even if the previous
step has findings. Report everything, then let the developer decide what to fix first.

---

## Guiding Principles

- When in doubt, assume the system is under high concurrency
- Prefer safety over performance if correctness is at risk
- Only review code returned by `git diff --name-only` — ignore unrelated files
- Focus only on logic that affects: inventory, reservation, payment, stock consistency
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

## Step 1: Identify Modified Files

Run:
```bash
git diff HEAD --name-only
```

From the output, filter files relevant to this review:
- `internal/repository/*.go`
- `internal/service/*.go`
- `migrations/*.sql`

Ignore all other files (Auth, Activity CRUD, config, etc.).

If no files in these paths appear in the diff, report:
> No inventory-critical files modified. Running tests only (Step 3).
> Skipping Step 2a and Step 2b.

---

## Step 2a: Concurrency Audit

Read the skill file:
```
.claude/skills/concurrency-audit/SKILL.md
```

Apply the full audit checklist from that skill to all modified files in
`internal/repository/` and `internal/service/`.

Produce the structured audit output exactly as defined in the skill's Output Format.

---

## Step 2b: DB Query Review

Read the skill file:
```
.claude/skills/db-query-review/SKILL.md
```

Apply the full review checklist from that skill to all SQL queries in the modified files.

Produce the structured review output exactly as defined in the skill's Output Format.

---

## Step 2c: Migration Review (if applicable)

If any files in `migrations/` appear in the git diff, read the skill file:
```
.claude/skills/migration-review/SKILL.md
```

Apply the full review checklist to each modified migration file.

Produce the structured review output exactly as defined in the skill's Output Format.

If no migration files were modified, skip this step.

---

## Step 3: Run Tests

Run the full test suite:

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

### Modified Files (from git diff)
<list of relevant files reviewed>

### Step 2a: Concurrency Audit — [PASS | NEEDS ATTENTION | BLOCKING]
<one-line verdict>

### Step 2b: DB Query Review — [PASS | NEEDS ATTENTION | BLOCKING]
<one-line verdict>

### Step 2c: Migration Review — [PASS | NEEDS ATTENTION | BLOCKING | SKIPPED]
<one-line verdict>

### Step 3: Tests — [PASS | FAIL | SKIPPED]
<one-line result>

---

### Overall Verdict: [READY TO MERGE | NEEDS ATTENTION | BLOCKING]

**READY TO MERGE** — no FAIL or BLOCKING findings.
**NEEDS ATTENTION** — one or more WARNs; should address before merge.
**BLOCKING** — one or more FAILs; do not merge until resolved.

### Action Items (ordered)
1. [BLOCKING] ...
2. [NEEDS ATTENTION] ...
3. [WARN] ...
```
