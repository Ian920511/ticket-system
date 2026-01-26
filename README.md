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
