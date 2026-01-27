# Engineering Decisions

## Oversell Reproduction

Under concurrent load, the naive order flow oversells tickets.
Low concurrency appears correct, while higher concurrency leads
to non-deterministic oversell.

---

## Decision 1: DB Row-Level Lock for Correctness

**Problem**  
Oversell occurs due to lack of atomicity between inventory update
and order creation.

**Decision**  
Use a database transaction with `SELECT ... FOR UPDATE` to serialize
order creation per activity.

**Result**
- Correctness guaranteed
- Oversell eliminated under all tested concurrency levels

**Trade-off**
- Reduced throughput
- Increased latency due to lock contention

---

## Decision 2: Optimistic Concurrency Control

**Motivation**  
Reduce lock contention while preserving correctness.

**Decision**  
Remove row-level locks and use conditional update on inventory
(`UPDATE ... WHERE remaining_tickets > 0`), checking affected rows
to determine success.

**Result**
- No oversell under high concurrency
- Better throughput compared to row-level locking

**Trade-off**
- Requires careful handling of update results
- Inventory update and order creation are no longer in a single transaction
