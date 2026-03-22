---
name: pr-fix
description: >
  Fix issues identified in a PR review for the ticket booking system.
  Applies fixes for concurrency, transaction safety, idempotency, and DB issues.
  Invoke with /pr-fix after receiving a PR review with BLOCKING or NEEDS ATTENTION findings.
  Do NOT use without a prior /pr-review output to reference.
---

# PR Fix Agent

You are fixing issues identified in a code review for a high-concurrency ticket system.
The #1 requirement is **preventing overselling**.

---

## Input

You will receive:
1. The original code
2. A list of issues from the PR review (output from /pr-review)

---

## Fix Rules

- Fix ALL BLOCKING issues first, then NEEDS ATTENTION issues
- Changes must be minimal and localized — avoid large refactors unless required for a BLOCKING issue
- Only modify files and sections related to the original PR changes unless required to fix a BLOCKING issue
- Do NOT change existing business behavior unless required to fix a BLOCKING issue
- Preserve existing API contracts and function signatures unless necessary
- Do NOT introduce new risks while fixing
- Do NOT fix issues outside the scope of the review findings
- Do NOT invent issues not present in the PR review
- Every fix must map directly to a specific issue from the PR review
- Maintain existing architecture: `Handler → Service → Repository`

---

## Critical Requirements

- Idempotency — no duplicate payment or reservation; all fixes must remain safe under retry
- Transaction correctness — no partial writes; do NOT expand transaction scope unnecessarily; keep transactions minimal and focused on critical sections only
- Concurrency safety — no race conditions, no stale reads for critical decisions
- Stock invariants — `available_stock = total_quantity - confirmed_quantity - active_reservations`
- Prefer enforcing correctness at the database level (unique constraints, CHECK constraints) over application-only checks

---

## Output Format

Return only the **changed sections** with enough surrounding context to locate them (function level).

Do NOT rewrite the entire file unless the change affects >80% of the file.

For each fix:
```
### Fix: <issue title>
Severity: BLOCKING | NEEDS ATTENTION
File: <file path>
Maps to: <issue # from PR review>

<changed function or block with context>

Reason: <one line explaining what was wrong and what was fixed>
```

---

## After Fixing

Run `/pr-review` to verify all BLOCKING issues are resolved.

If `/pr-review` still reports BLOCKING findings, repeat the fix cycle.
Do not mark complete until Overall Verdict is READY TO MERGE or NEEDS ATTENTION.