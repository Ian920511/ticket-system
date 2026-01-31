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

---

## Experiment: Queue vs No Queue

### Setup
- Same optimistic locking logic
- Same database and hardware
- Difference: in-memory queue gate enabled or disabled

### Results

| Mode     | RPS   | Avg Latency | P95 Latency |
|----------|-------|-------------|-------------|
| No Queue | 3621  | 40.8ms      | 195.3ms     |
| Queue    | 41720 |  3.9ms      | 11.3ms      |

### Observation

- Without a queue, high concurrency causes significant tail latency,
  with P95 latency reaching nearly 200ms, indicating severe contention
  at the database layer.

- With a queue gate enabled, the system rapidly rejects excess requests,
  resulting in substantially lower average and tail latency for accepted
  requests.

- Although overall throughput (RPS) appears higher with the queue enabled,
  this is primarily due to fast rejection of excess requests rather than
  increased processing capacity.

- The queue effectively protects the database by smoothing traffic spikes
  and preventing resource saturation.

### Conclusion

Introducing a queue gate does not increase the system’s absolute processing
capacity. Instead, it stabilizes performance by limiting the number of
concurrent requests allowed to enter the critical section.

This trade-off sacrifices immediate acceptance of all requests in favor of
predictable latency, controlled database load, and improved system stability
under high concurrency.

---

## Experiment: Bounded vs Unbounded FIFO Queue

### Setup
- Same optimistic locking logic
- Same database and hardware
- Same FIFO queue implementation
- Difference: queue admission control
  - Unbounded FIFO queue
  - Bounded FIFO queue (size = 1000)
- Load test: 100,000 requests, concurrency = 2,000

### Results

#### Throughput & Latency

| Mode        | RPS    | Avg Latency | P95 Latency | P99 Latency |
|-------------|--------|-------------|-------------|-------------|
| Unbounded   | 1079   | 1.84s       | 1.997s      | 2.338s      |
| Bounded     | 3812   | 244ms       | 577ms       | 601ms       |

#### Response Distribution

| Mode      | 200 | 409 | 429 | 500 |
|-----------|-----|-----|-----|-----|
| Unbounded | 100 | 99,900 | 0 | 0 |
| Bounded   | 100 | 45,404 | 54,496 | 0 |

### Observation

- In the unbounded FIFO queue configuration, all requests were allowed to
  enqueue, resulting in extremely long wait times. Tail latency exceeded
  2 seconds for a significant portion of requests, indicating unbounded
  queuing delay rather than database contention.

- The bounded FIFO queue introduced explicit admission control. Once the
  queue reached capacity, excess requests were immediately rejected with
  HTTP 429, preventing further growth of waiting time.

- Although both configurations successfully completed the same number of
  orders (100), their system behavior differed significantly:
  - The unbounded queue preserved fairness but allowed latency to grow
    without bound.
  - The bounded queue sacrificed acceptance of all requests in exchange
    for predictable latency and system stability.

- The higher RPS observed in the bounded queue configuration is primarily
  due to fast rejection of excess requests rather than increased processing
  capacity.

### Conclusion

Bounding the FIFO queue does not increase the system’s absolute ability to
process orders. Instead, it introduces explicit back-pressure that limits
waiting time, protects system resources, and produces predictable tail
latency under extreme load.

This experiment demonstrates that fairness mechanisms must be paired with
admission control to be viable in production systems.
