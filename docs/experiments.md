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

---

## Experiment: Queue-Level Timeout (Abandon)

### Setup
- FIFO queue with explicit admission control
- Queue size: small (intentionally constrained)
- Queue-level timeout enabled
- Timeout value: ~500ms
- Same optimistic locking logic
- Same database and hardware
- Load test: 20 requests, concurrency = 20

### Results

#### Summary

| Metric            | Value        |
|-------------------|--------------|
| Total Requests    | 20           |
| Total Duration    | 0.63s        |
| Requests / sec    | 31.85        |
| Avg Latency       | 125.7ms      |
| Slowest Request   | 627.6ms      |
| Fastest Request   | 3.3ms        |

#### Status Code Distribution

| Status | Count | Meaning                         |
|-------:|------:|---------------------------------|
| 200    | 2     | Order successfully created      |
| 408    | 3     | Queue wait timeout (abandoned)  |
| 429    | 15    | Queue full (admission rejected) |

#### Latency Distribution

| Percentile | Latency |
|-----------:|---------|
| P50        | 3.6ms   |
| P75        | 318ms   |
| P90        | 505ms   |
| P95        | 628ms   |

### Observation

- Only a small number of requests were able to enter and progress through the
  queue, resulting in two successful order creations (HTTP 200).
- The majority of requests were rejected early with HTTP 429, indicating that
  admission control was effective in preventing queue overload.
- Three requests waited in the queue but exceeded the configured queue-level
  timeout and were explicitly abandoned with HTTP 408.
- Tail latency is tightly bounded by the queue timeout value, with P95 latency
  closely matching the configured timeout.
- Requests that did not enter the queue completed extremely quickly, as shown
  by the low median latency (P50 ≈ 3.6ms).

### Conclusion

This experiment demonstrates that queue-level timeout effectively converts
unbounded waiting into explicit failure.

Rather than allowing requests to accumulate and wait indefinitely, the system
either serves requests promptly or abandons them once the waiting time exceeds
the defined SLA. This keeps tail latency predictable and prevents slow or stalled
requests from degrading overall system behavior.

Queue-level timeout complements admission control by bounding waiting time,
making latency an explicit and controllable system property rather than an
emergent side effect under load.

---

## Experiment: Confirm Flow Correctness Under Concurrency

### Purpose

The confirm flow is the only point in the system where inventory is actually
consumed.

Any correctness issue at this stage can result in overselling, duplicate
orders, or inconsistent system state. These failures are often subtle and only
surface under concurrent access, retries, or partial failures.

This experiment validates that the confirm flow behaves correctly under
realistic failure and concurrency scenarios, and that it provides strong
guarantees even when assumptions about client behavior are violated.

### Setup

- Reservation-based purchase flow
- Inventory deduction and order creation performed only during confirmation
- All confirmation logic executed within a single database transaction
- Database-level constraints:
  - Inventory guarded by conditional update (`remaining_tickets > 0`)
  - Orders protected by unique constraint on `reservation_id`
- Same database and hardware configuration
- Load testing performed using `hey`


### Test Cases

#### Case 1: Concurrent Confirmation of the Same Reservation

**Why this test exists**

Although the system is not expected to receive concurrent confirmations for the
same reservation under normal operation, this scenario can occur due to:

- Client retries after timeouts
- Network duplication or proxy retries
- User double-submission or refresh
- Load balancer replay

The confirm endpoint must therefore be idempotent and safe under duplicate
requests.

**Method**

- Create a single active reservation with sufficient TTL
- Send 100 concurrent confirm requests for the same reservation ID

**Expected Outcome**

- At most one request succeeds
- Inventory is deducted exactly once
- No duplicate orders are created

**Observed Result**

| Status | Count |
|------:|------:|
| 200   | 1     |
| 410   | 99    |
| 500   | 0     |

Inventory and order counts remain correct.

#### Case 2: Concurrent Confirmation of Multiple Reservations

**Why this test exists**

This represents the primary real-world failure mode in ticketing systems:
multiple users attempting to confirm purchases concurrently for limited
inventory.

The system must prevent overselling regardless of confirmation order or
concurrency level.

**Method**

- Initialize inventory with a single remaining ticket
- Create multiple active reservations for the same activity
- Confirm all reservations concurrently

**Expected Outcome**

- Only one confirmation succeeds
- Inventory never drops below zero
- All other confirmations fail cleanly

**Observed Result**

- Exactly one order is created
- Inventory reaches zero and never becomes negative
- All other confirmations fail with a sold-out response

#### Case 3: Confirmation of an Expired Reservation

**Why this test exists**

Reservations represent temporary intent. Allowing expired reservations to be
confirmed would result in:

- Inventory being consumed after the lease window
- Violation of user expectations
- Incorrect extension of reservation lifetime

**Method**

- Create a reservation with an expiration time in the past
- Attempt to confirm the reservation

**Expected Outcome**

- Confirmation is rejected
- Inventory remains unchanged
- No order is created

**Observed Result**

| Status | Meaning                  |
|------:|--------------------------|
| 410   | Reservation expired      |

No inventory mutation or order creation occurs.

#### Case 4: Failed Confirmation Leaves No Dirty State

**Why this test exists**

Partial failures during confirmation (e.g., inventory exhaustion, expired
reservation) must not leave the system in an inconsistent state.

This test ensures transactional integrity and validates that failed
confirmations are fully rolled back.

**Method**

- Trigger confirmation failures (expired reservation or sold-out inventory)
- Inspect database state after failure

**Expected Outcome**

- No order rows created
- Inventory remains consistent
- Reservation state unchanged if confirmation fails

**Observed Result**

- No partial writes observed
- Orders are only created on successful confirmation
- Inventory remains correct


### Observation

- Confirmation is fully transactional and atomic.
- Inventory is deducted exactly once and only during successful confirmation.
- Duplicate or concurrent confirmations are safely rejected without side
  effects.
- Expired reservations cannot be consumed.
- Failed confirmations leave no residual or inconsistent state.

The confirm flow demonstrates strong correctness guarantees even under
adversarial or unexpected request patterns.

### Conclusion

This experiment validates that the confirm flow is the single, authoritative
point where inventory is consumed and that it behaves correctly under
concurrency, retries, and failure scenarios.

By isolating inventory mutation into a transactional confirmation step and
backing it with database constraints, the system prevents overselling, duplicate
orders, and partial failures.

These guarantees form a critical foundation for building reliable,
reservation-based ticketing systems and enable future extensions such as
cleanup, lease renewal, and distributed confirmation without compromising
correctness.

---

## Experiment: Concurrent Confirm Race Safety

### Load Parameters

#### Phase 1 — Reservation Creation
- 100 requests / concurrency 100
- Endpoint: POST /reservations
- Payload: {"activity_id":3}

#### Phase 2 — Confirm Race
- For each active reservation:
- 50 requests / concurrency 50
- Endpoint: POST /reservations/{id}/confirm
- Executed in parallel for all active reservation IDs

---

### Results

#### Reservation Creation

| Metric         | Value  |
|----------------|--------|
| Total Requests |    100 |
| RPS            |    837 |
| Avg Latency    | 74.8ms |
| Success (201)  |      9 |
| Sold Out (409) |     91 |

---

#### Confirm Race (Per Reservation ID)

| Metric.        |     Value |
|----------------|-----------|
| Requests       | 50        |
| Concurrency    | 50        |
| Success (200)  | 1         |
| Rejected (410) | 49        |
| Avg Latency    | ~60–75ms  |
| P95 Latency    | ~95–105ms |

Each reservation ID exhibited identical behavior.

---

### Observation

- During reservation creation, only 9 reservations were issued,
  indicating inventory constraints were correctly enforced.

- Under concurrent confirm attempts (50 concurrent requests per reservation),
  exactly one confirm succeeded (HTTP 200) and all remaining attempts
  returned HTTP 410.

- No case was observed where more than one confirm succeeded
  for the same reservation.

- No overselling occurred. The value of `confirmed_tickets`
  matched exactly the number of successful confirms.

- Latency remained stable under contention, with no deadlock,
  timeout storm, or runaway tail latency.

- The confirm flow serialized safely at the database level
  via transactional guards and conditional updates.

---

### Conclusion

- The confirm flow guarantees correctness under concurrent race conditions.
- Double-confirm is prevented.
- Overselling is prevented.
- Expired reservations cannot be confirmed.
- Inventory integrity is preserved under high contention.

This validates that the hybrid reservation-confirm model
maintains transactional correctness even during confirm storms.

---

# Experiment: Composite Index Impact on Reservation Availability Query

## Objective

Evaluate the impact of adding a composite index (activity_id, status)
on the reservation availability COUNT subquery used in CreateReservation.

Target Query:

SELECT 
    a.total_tickets - a.confirmed_tickets -
    COALESCE((
        SELECT COUNT(*)
        FROM reservations r
        WHERE r.activity_id = a.id
          AND r.status = 'active'
    ), 0)
FROM activities a
WHERE a.id = $1
FOR UPDATE;

Environment:
- PostgreSQL 16 (Docker)
- Concurrency: 100
- Requests: 1000
- Tool: hey
- TTL: 30 seconds

---

## Scenario 1 — No Index (Small Dataset)

Dataset:
- reservations ≈ 12,000 rows
- active ≈ 10,700 rows

Execution Plan:

Seq Scan on reservations
Execution Time ≈ 3.5 ms

Load Test Result:

Avg Latency ≈ 178 ms  
P95 ≈ 187 ms  
RPS ≈ 534  

Observation:
- Planner selected Seq Scan
- Full table scan required
- COUNT subquery cost dominates

---

## Scenario 2 — Index Added (Small Dataset)

Index:

CREATE INDEX idx_reservations_activity_status
ON reservations (activity_id, status);

Dataset unchanged (~12k rows)

Execution Plan:

Seq Scan on reservations

Reason:
- Table still small
- Planner cost model prefers full scan
- Index lookup + heap access estimated more expensive

Observation:
Index exists but not used. Expected PostgreSQL behavior.

---

## Scenario 3 — Index + Larger Dataset

Dataset:
- reservations ≈ 20,000+
- active ≈ 1,000
- confirmed ≈ 9,000
- expired ≈ 2,000

Execution Plan:

Bitmap Index Scan on idx_reservations_activity_status
→ Bitmap Heap Scan on reservations
Execution Time ≈ 0.63 ms

Load Test Result:

Avg Latency ≈ 182 ms  
P95 ≈ 193 ms  
RPS ≈ 522  

Subquery Execution Time:
Before index ≈ 3 ms  
After index ≈ 0.6 ms  

Observation:
- Planner switched to Bitmap Scan
- Index now used
- COUNT cost reduced by ~5x
- Application latency dominated by queue + transaction overhead

---

## Planner Strategy Evolution

Small table → Seq Scan  
Medium table → Bitmap Scan  
High selectivity → Index Scan  
Low selectivity → Seq Scan  

PostgreSQL dynamically chooses strategy based on:
- Table size
- Selectivity
- Statistics
- Estimated I/O cost

---

## Why Bitmap Scan Appeared

Matching rows ≈ 1,000  
Selectivity ≈ 8%  

Too many rows for plain Index Scan  
Too few for Seq Scan  

Bitmap Scan workflow:
1. Collect row pointers from index
2. Batch heap reads
3. Reduce random I/O

Optimal for medium selectivity.

---

## Performance Interpretation

Without index:
COUNT(active reservations) = O(N)

With composite index:
O(log N + matching rows)

Index does not significantly change single-request latency
but dramatically reduces database scan cost
and improves scalability under higher load.

---

## Conclusion

1. Composite index (activity_id, status) is necessary for scale.
2. Small datasets will still use Seq Scan.
3. As data grows, planner automatically switches to Bitmap Scan.
4. Subquery cost reduced by ~5x.
5. Index future-proofs the system for high-demand scenarios.

---

# Experiment: Replace COUNT-Based Availability with Counter Column

## Objective

Evaluate whether replacing the availability `COUNT(active reservations)` subquery with a counter column
(`activities.active_reservations`) is a better choice for high-concurrency reservation creation.

### Target Query (Before)

Availability computed by counting active reservations per request:

SELECT
  a.total_tickets - a.confirmed_tickets -
  COALESCE((
    SELECT COUNT(*)
    FROM reservations r
    WHERE r.activity_id = a.id
      AND r.status = 'active'
  ), 0)
FROM activities a
WHERE a.id = $1
FOR UPDATE;

### Target Query (After)

Availability computed from a single activity row:

SELECT
  total_tickets - confirmed_tickets - active_reservations
FROM activities
WHERE id = $1
FOR UPDATE;

---

## Environment

- PostgreSQL (local)
- Tool: hey
- Requests: 1000
- Concurrency: 100
- Endpoint: POST /reservations
- Payload: {"activity_id":4}

---

## Scenario A — COUNT + Composite Index (Large Active Set)

Dataset (for activity_id = 4):
- active reservations ≈ 200,000 rows (for this single activity)

Execution Plan Summary:
- LockRows on activities
- SubPlan executes COUNT(*)
- Aggregate over reservations
- Index Only Scan on idx_reservations_activity_status
- Heap Fetches occurred heavily (index-only scan degraded)

Key Metrics (from EXPLAIN ANALYZE):
- Reservations scanned: ≈ 200,000 rows
- Heap Fetches: ≈ 200,000
- Buffers: shared hit ≈ 2031
- Execution Time: ≈ 51.210 ms

Observation:
- Availability check cost scales with active rows for that activity.
- Even with a composite index, COUNT still must visit every matching index entry.
- Under write-heavy / newly inserted data, index-only scans may require heap visibility checks,
  leading to large heap fetch counts and amplified cost.

---

## Scenario B — Counter Column (Same Activity)

Dataset (for activity_id = 4):
- active_reservations stored on activities row (no reservations scan required)

Execution Plan Summary:
- LockRows on activities only
- No SubPlan
- No Aggregate
- No reservations table access

Key Metrics (from EXPLAIN ANALYZE):
- Reservations scanned: 0
- Buffers: shared hit ≈ 2
- Execution Time: ≈ 0.089 ms

Observation:
- Availability check becomes constant-time (single-row read + lock).
- Cost no longer grows with active reservation count.
- Removes reservations index/heap scanning from the hot path.

---

## Load Test Result — Counter Version (hey)

Load Parameters:
- Requests: 1000
- Concurrency: 100
- Endpoint: POST /reservations
- Payload: {"activity_id":4}

Result:
- RPS ≈ 953.57
- Avg Latency ≈ 100.1 ms
- P95 ≈ 125.2 ms
- P99 ≈ 148.8 ms
- Success (201) = 1000 / 1000

Observation:
- Under concurrency=100, the system sustained ~953 RPS with stable tail latency.
- Server-side processing dominated response time (resp wait ~99.6 ms),
  indicating availability check overhead is not the dominant component anymore.

---

## Key Comparison

Availability Query Cost (DB):

COUNT version:
- Execution Time ≈ 51.210 ms
- Buffers hit ≈ 2031
- Scans active rows ≈ 200,000
- Heap Fetches ≈ 200,000
- Complexity: O(N_active)

Counter version:
- Execution Time ≈ 0.089 ms
- Buffers hit ≈ 2
- Scans reservations = 0
- Heap Fetches = 0
- Complexity: O(1)

Estimated speedup on availability check:
- 51.210 ms → 0.089 ms ≈ 575× faster

---

## Why This Matters (Production Interpretation)

COUNT-based availability is inherently coupled to the volume of active reservations.
As N_active grows, each request forces more index scanning and potentially more heap I/O.
This produces:
- higher CPU usage
- higher buffer pressure
- worse tail latency under contention

The counter-based approach decouples availability cost from reservation volume:
- predictable, bounded work per request
- no reservations-table scan on the hot path
- improved scalability headroom as traffic and active volume increase

---

## Conclusion

1. COUNT + composite index reduces scan cost versus no index, but still scales linearly with active volume.
2. With large active sets, COUNT becomes a major DB bottleneck (51 ms for availability alone).
3. Counter column reduces availability check to a single-row operation (~0.089 ms, ~575× faster).
4. Under concurrency=100, the counter version sustained ~953 RPS with stable p95/p99 latency.
5. Therefore, replacing COUNT with an activity-level counter is the superior design for high-concurrency ticket reservation systems.
