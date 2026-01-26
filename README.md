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
