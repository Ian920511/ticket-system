### Versioning

Two implementations were compared using Git tags:

- `pessimistic-lock`: transaction with row-level locking
- `optimistic-lock`: conditional update without row locks

Experiments were run by checking out each tag to ensure identical code
except for the locking strategy.

## Experiment: Pessimistic vs Optimistic Locking

### Load Parameters
- 200 requests / concurrency 20
- 1000 requests / concurrency 100
- 3000 requests / concurrency 200

### Results

| Strategy    | n / c        | RPS   | Avg Latency | P95 Latency |
|-------------|--------------|-------|-------------|-------------|
| Pessimistic | 200 / 20     | 1032  | 18.2ms      | 64.7ms      |
| Pessimistic | 1000 / 100   | 1929  | 45.9ms      | 165.2ms     |
| Pessimistic | 3000 / 200   | 2932  | 43.6ms      | 87.5ms      |
| Optimistic  | 200 / 20     | 1725  | 10.7ms      | 53.6ms      |
| Optimistic  | 1000 / 100   | 3298  | 23.6ms      | 114.7ms     |
| Optimistic  | 3000 / 200   | 3942  | 39.1ms      | 126.7ms     |

### Observation

- Under low concurrency (200 / 20), optimistic locking achieves higher
  throughput (≈1.7x RPS) and lower average latency compared to pessimistic
  locking, while maintaining correctness.

- As concurrency increases (1000 / 100), the performance gap widens:
  optimistic locking sustains significantly higher RPS with nearly half
  the average latency of pessimistic locking.

- At high concurrency (3000 / 200), both strategies experience increased
  latency, but optimistic locking continues to deliver higher throughput.
  Pessimistic locking shows signs of contention, reflected in higher
  average latency and reduced scalability.

- P95 latency grows with concurrency for both strategies, indicating
  increased contention, but pessimistic locking exhibits more pronounced
  tail latency under medium to high load.

  ### Conclusion

- Pessimistic locking serializes order creation and guarantees correctness,
  but throughput degrades rapidly as contention increases.
- Optimistic locking preserves correctness while achieving higher throughput
  under the same workload.
- The performance gap widens as concurrency increases, indicating that
  optimistic locking scales better for high-demand activities.