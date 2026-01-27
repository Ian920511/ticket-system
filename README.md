## Ticket System Demo

Goal: explore high concurrency order creation & consistency issues.

- Go + PostgreSQL
- Intentionally naive implementation
- Will break under load

## Oversell Reproduction

Under concurrent load, the naive implementation oversells tickets.

Observed behavior:
- Low concurrency: orders == tickets sold
- Medium concurrency: orders exceed available tickets
- High concurrency: non-deterministic oversell (orders >> tickets)

This demonstrates lack of correctness guarantees under concurrency.

## Correctness Fix (DB-level)

To guarantee correctness under concurrency, order creation was wrapped in
a database transaction with row-level locking:

- SELECT ... FOR UPDATE on activities
- Check remaining tickets inside transaction
- Decrement inventory and create order atomically

Result:
- No oversell under any tested concurrency
- Orders count never exceeds total tickets

## Decision: Remove Row Lock, Use Conditional Update

To reduce lock contention while preserving correctness, the row-level lock
(`SELECT ... FOR UPDATE`) was removed.

Instead, inventory decrement is done via a conditional UPDATE:

- UPDATE activities SET remaining_tickets = remaining_tickets - 1
  WHERE remaining_tickets > 0
- Check affected rows to determine success

Only requests that successfully decrement inventory are allowed to create orders.

### Result

- No oversell under high concurrency
- Reduced lock contention compared to row-level locking
- Correctness preserved at the database write boundary

### Trade-off

- Requires careful handling of affected rows
- Order creation and inventory update are no longer in a single transaction