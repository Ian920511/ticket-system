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

---

## Experiment: Batch Expire Cleanup with SKIP LOCKED vs Per-Row Expire (Counter-Based)

### Objective

Validate that switching reservation expiration cleanup from a per-row loop
(SELECT IDs → expire each reservation in its own transaction) to a batch-based
cleanup (single transaction per batch using `FOR UPDATE SKIP LOCKED`) provides
significantly higher throughput while remaining safe under concurrency.

This experiment focuses on the **new batch cleanup** query plan and on **wall-clock
drain time** measurements with the same dataset size.

---

### Background

After introducing `activities.active_reservations`, expiration cleanup is no longer
“lifecycle-only”: it must also decrement the counter when `active -> expired`
happens.

Two cleanup implementations were compared:

1) **Legacy (Per-row) Cleanup**
- Repeatedly:
  - SELECT expired active reservation IDs (LIMIT batchSize)
  - For each ID:
    - UPDATE reservation to expired (and decrement counter) in its own transaction

2) **Batch Cleanup (Bulk)**
- Repeatedly:
  - In one transaction:
    - Pick expired active rows with `FOR UPDATE SKIP LOCKED` (LIMIT batchSize)
    - Bulk UPDATE those rows to expired
    - Group by activity_id and decrement `active_reservations` accordingly
  - Commit once per batch

Key difference: **transactions / commits**
- Legacy: ~1 transaction per row (dominant overhead)
- Batch: ~1 transaction per batch (amortized overhead)

---

### Environment

- PostgreSQL (local)
- Cleanup mode: “drain until empty” (run cleanup repeatedly until no more expired rows)
- Dataset size: **200,000 expired active reservations**
- Goal metric: drain time and throughput (rows/sec)

---

### Dataset

A backlog of expired reservations was prepared:

- `reservations` rows: 200,000
- status: `active`
- expires_at: already expired (`<= now()` at runtime)
- activity: concentrated on one activity in this run (activity_id = 4)

Note: Because counters are enforced, the activity counter must match the number
of active reservations prior to expiration (otherwise drift is detected and the
batch transaction is rolled back).

---

### Execution Plan (Batch Cleanup)

The batch cleanup uses:
- index-backed selection by `expires_at` for active rows
- row locking to safely partition work across workers
- a bulk update for 1000 rows per batch
- aggregation by activity_id to update counters efficiently

Plan excerpt summary (EXPLAIN ANALYZE):

- `CTE picked`:
  - `Index Scan using idx_reservations_active_expires_at`
  - `LIMIT 1000`
  - `LockRows` (due to `FOR UPDATE SKIP LOCKED`)
  - Actual: picked 1000 rows in ~1.2 ms

- `CTE updated`:
  - `Update on reservations`
  - Actual: updated 1000 rows in ~17 ms total (dominant per-batch cost)

- Final:
  - `HashAggregate` groups updated rows by `activity_id`
  - Actual: single group in this run

Key observations from the plan:

- The picker uses `idx_reservations_active_expires_at` with condition `expires_at <= now()`,
  so it does not scan the full table to find expired rows.
- `FOR UPDATE` causes `LockRows`, enabling multi-worker safety and preventing duplicate work.
- Per-batch cost is dominated by the UPDATE work, not selection.

(Plan shown was for a single batch of 1000 rows; total drain repeats the batch
operation until the backlog is cleared.)

---

### Load Parameters

Drain mode (both implementations):

- Run cleanup repeatedly until the number of expired rows processed in the next call is 0.
- Batch size during drain: 1000 (implied by the plan output showing LIMIT 1000).

Measurements captured:

- `expired`: total number of reservations transitioned `active -> expired`
- `elapsed`: wall-clock time from the start of drain to completion
- `throughput`: `expired / elapsed_seconds`

---

### Results

#### Batch Cleanup (Bulk)

Log output:

- `[cleanup] drain done: expired=200000 elapsed=3.683229042s throughput=54300.18 rows/sec`

Derived metrics:

- expired = 200,000 rows
- elapsed = 3.683229042 seconds
- throughput = 200,000 / 3.683229042 = 54,300.18 rows/sec

#### Legacy Cleanup (Per-row)

Log output:

- `[cleanup] legacy drain done: expired=200000 elapsed=3m3.350626666s throughput=1090.81 rows/sec`

Derived metrics:

- expired = 200,000 rows
- elapsed = 3 minutes 3.350626666 seconds
  - = (3 * 60) + 3.350626666
  - = 183.350626666 seconds
- throughput = 200,000 / 183.350626666 = 1,090.81 rows/sec

---

### Comparison

| Implementation | Expired Rows | Elapsed Time | Throughput (rows/sec) |
|---------------|-------------:|-------------:|-----------------------:|
| Batch (bulk)  | 200,000      | 3.68 s       | 54,300.18              |
| Legacy        | 200,000      | 183.35 s     | 1,090.81               |

Speedup:

- Throughput improvement = 54,300.18 / 1,090.81 ≈ **49.8×**
- Time-to-drain improvement = 183.35 / 3.68 ≈ **49.8×**

---

### Why the Improvement Occurs

1) Transaction amortization (largest factor)

- Legacy cleanup performs a very large number of transactions (effectively one per row).
  Commit/round-trip overhead dominates runtime.

- Batch cleanup performs far fewer transactions (one per batch).
  With batch size = 1000 and 200,000 rows:
  - number of batch transactions ≈ 200,000 / 1000 = 200 transactions
  - instead of ~200,000 transactions

This converts O(N) commit overhead into O(N/batchSize).

2) Efficient selection path

- The batch picker uses `idx_reservations_active_expires_at` and `ORDER BY expires_at`,
  quickly locating expired rows.
- `FOR UPDATE SKIP LOCKED` prevents multiple workers from picking the same rows,
  enabling safe concurrency without duplicate work.

3) Bulk update locality

- Updating rows in a batch reduces repeated planning, repeated lock acquisition,
  and round-trip latency.
- Postgres can process the update set more efficiently than 200k isolated updates.

---

### Definitions (Metrics Explanation)

- **expired**:
  - total number of reservations whose status was successfully transitioned
    from `active` to `expired` during the drain run.

- **elapsed**:
  - wall-clock time measured from the start of the drain function to the end,
    including all database calls, transaction commits, and loops.

- **throughput**:
  - rows processed per second.
  - computed as: `expired / elapsed_seconds`.

These metrics were logged directly from the drain wrapper in the cleanup service.

---

### Conclusion

Using the same dataset size (200,000 expired reservations), batch cleanup achieved:

- **3.68 seconds** to expire 200,000 rows (~54,300 rows/sec)

Whereas the legacy per-row cleanup required:

- **183.35 seconds** (~3m03s) (~1,091 rows/sec)

The batch-based cleanup is therefore the better choice for production:

- ~**50× higher throughput**
- fewer transactions and commits
- safer multi-worker scaling via `FOR UPDATE SKIP LOCKED`
- predictable backlog drain capability during spikes

This validates the decision to adopt batch expiration cleanup in a counter-based
reservation lifecycle system.

---

## Experiment: Load Test Scaling — 30 VU vs 1,000 VU

### Setup

- Tool: k6, two concurrent scenarios (`browse` + `reservation_flow`)
- `browse`: constant VUs — GET /activities + GET /activities/:id, sleep 0.3s
- `reservation_flow`: ramping VUs — register → login → reserve → confirm, sleep 1s
- Same application stack and hardware (local machine)
- Rate limiter disabled (`RATE_LIMIT_ENABLED=false`)

### Load Parameters

| Parameter           | 30 VU Run        | 1,000 VU Run       |
|---------------------|------------------|--------------------|
| browse VUs          | 30               | 1,000              |
| reservation VUs     | 10 (ramp 0→10→0) | 333 (ramp 0→333→0) |
| Total max VUs       | 40               | 1,333              |
| Duration            | 5 min            | 5 min              |
| Tickets (activity)  | 500              | 17,000             |

### Results

#### Thresholds

| Metric                 | Threshold | 30 VU     | 1,000 VU   |
|------------------------|-----------|-----------|------------|
| browse p(95)           | < 300ms   | ✓ 16.11ms | ✗ 534.47ms |
| reservation_flow p(95) | < 1,000ms | ✓ 94.31ms | ✗ 1.29s    |
| error rate             | < 5%      | ✓ 2.44%   | ✓ 0.08%    |

#### HTTP Latency

| Metric | 30 VU browse | 1,000 VU browse | 30 VU reservation | 1,000 VU reservation |
|--------|--------------|-----------------|-------------------|----------------------|
| avg    | 4.39ms       | 104.8ms         | 46.51ms           | 2.11s                |
| med    | 2.24ms       | 10.06ms         | 58.89ms           | 311.66ms             |
| p90    | 10.48ms      | 318.24ms        | 87.3ms            | 917.23ms             |
| p95    | 16.11ms      | 534.47ms        | 94.31ms           | 1.29s                |
| max    | 94.89ms      | 11.67s          | 142.15ms          | 60s                  |

#### Throughput

| Metric              | 30 VU  | 1,000 VU  |
|---------------------|--------|-----------|
| Total HTTP requests | 65,016 | 1,211,213 |
| RPS                 | 216    | 3,697     |
| Timed-out requests  | 0      | 984       |
| Data received       | 38 MB  | 831 MB    |

### Diagnostic Methodology

The 1,000 VU run crossed both latency thresholds. The root cause is identified in four steps.

**Step 1 — Detect the pattern: median vs p95 gap**

```
browse:  med=10ms   p90=318ms   p95=534ms
```

The median is 10ms but p95 is 534ms — a 53× gap between the 50th and 95th percentile.
If queries themselves were slow, all requests would be affected equally and the median
would also be high. A fast median with a slow tail indicates a **bimodal distribution**:
most requests complete quickly when a resource is immediately available; a minority wait
in a queue for that resource to free up.

This pattern is specific to **contention on a limited shared resource**.

**Step 2 — Eliminate alternatives**

| Hypothesis      | Evidence against                                             |
|-----------------|--------------------------------------------------------------|
| Query is slow   | med=10ms: query executes fine when a connection is available |
| Network latency | Local machine — no network path                              |
| GC / runtime    | Would raise the median uniformly, not only the tail          |
| CPU saturation  | Same effect — would slow all requests, not just the tail     |

Elimination leaves one candidate: the **DB connection pool**.

**Step 3 — Match against configuration**

- `DB_MAX_OPEN_CONNS = 25` (default)
- Concurrent VUs = 1,333

1,333 goroutines competing for 25 connections. Requests that acquire a connection
immediately complete in ~10ms; requests that wait in the pool queue accumulate into
the p90–p95 tail. The fast median reflects the majority that do not wait.

**Step 4 — Confirm with timeout evidence**

```
WARN: request timeout  (concentrated at t≈288s–326s, ramp-down phase)
max = 60s = SERVER_WRITE_TIMEOUT default
```

The 60-second maximum equals the server's `WriteTimeout`, not a k6 timeout.
These are requests stuck waiting for a DB connection until the server forcibly closed
the connection. The concentration at ramp-down is consistent: requests enqueued at
peak load are still waiting as VUs decrease, and surface as hard timeouts rather than
slow successes.

**Diagnostic summary**

```
med fast + p95 slow  →  bimodal distribution  →  shared resource contention
         ↓
eliminate: query / network / GC / CPU  →  DB connection pool
         ↓
config: 1,333 VUs vs 25 connections  →  confirmed
         ↓
max = 60s = WriteTimeout  →  stuck waiting for connection, not business logic
```

### Observation

- At 30 VU (40 total), connection pool pressure is negligible: 40 VUs against 25 connections
  produces occasional brief waits, reflected in the modest p95=16ms for browse.

- At 1,000 VU (1,333 total), the 25-connection pool becomes the single binding constraint.
  browse p95 degrades from 16ms to 534ms (33×) despite being pure read queries with no
  queue involvement.

- reservation p95 degrades from 94ms to 1,290ms (13.7×). The smaller multiplier compared
  to browse is because reservation already had higher baseline latency from queue processing;
  the connection pool wait compounds with, rather than dominates, the existing overhead.

- Error rate improves from 2.44% to 0.08%. The 30 VU baseline included rate-limit 429
  responses; the 1,000 VU run disables the rate limiter. Functional correctness is unchanged
  in both runs.

- 984 requests (0.08%) hit the WriteTimeout boundary. These are the extreme tail of the
  connection pool queue, not logic failures. All business checks (register, reserve, confirm)
  maintain 100% check pass rate.

- The browse median moves only from 2ms to 10ms (5×) despite a 33× VU increase, confirming
  that query execution time scales well. Latency degradation is entirely in connection
  acquisition, not in query logic.

### Conclusion

1. The 30 VU baseline passes all thresholds with large margin, confirming that query
   performance and system logic are sound at low load.

2. Scaling to 1,333 VUs exposes `DB_MAX_OPEN_CONNS=25` as the single binding bottleneck.
   No application code or query logic changes are required; the limit is a configuration
   ceiling.

3. The key diagnostic signal is the bimodal latency distribution: a fast median (~10ms)
   alongside a slow tail (p95=534ms). This pattern distinguishes connection pool exhaustion
   from slow queries, GC pauses, or network issues — each of which would degrade the median
   as well.

4. To sustain latency SLOs at this scale, `DB_MAX_OPEN_CONNS` must be sized to match
   peak concurrency, or connection-aware backpressure must be introduced ahead of the pool.

5. The `QUEUE_TIMEOUT` setting creates a secondary ceiling for the reservation scenario:
   requests that survive the connection pool wait may still be rejected by the queue,
   contributing to the higher reservation tail latency relative to browse.

---

## Experiment: Queue-Full Rejection Latency — Fixed-Interval Retry vs Jittered Exponential Backoff (R-05)

### Objective

Quantify the effect of replacing the server-side retry policy (fixed 5 attempts x 5s)
with exponential backoff + full jitter (4 attempts, base 200ms, cap 3s) plus a
per-request budget (`REQUEST_TIMEOUT=10s`) on:

1. the latency of queue-full rejections (429) — roadmap acceptance: p99 must drop, and
2. retry synchronization — rejected bursts must no longer retry in lockstep.

### Environment

- Apple Silicon (darwin/arm64), API run as a host binary (not containerized)
- `before` = commit `cebf2e6` (R-04; retry: fixed 5x5s, no request deadline)
- `after`  = commit `bcc88d3` (HEAD incl. R-05; R-06 Redis client settings judged
  non-binding here — local Redis ops are sub-ms and the pool never saturated;
  R-07/R-08 have no runtime effect)
- DB: tmpfs `postgres-test` (5433), recreated + re-migrated + re-seeded between runs;
  Redis: local, `ticket:queue:*` keys cleared between runs
- Config for both runs: `QUEUE_SIZE=30`, `QUEUE_TIMEOUT=500ms`, rate limiting off,
  `LOG_LEVEL=warn`; `after` additionally has the shipped `REQUEST_TIMEOUT=10s` default
- Load: k6 v1.6.1, `loadtest/queue-full.js` — ramp to 120 VUs over 10s, hold 80s;
  each VU registers its own user, then loops create-reservation -> cancel (cancel
  releases the one-active-reservation rule so pressure on the queue is sustained);
  activity stock 1,000,000 (no sell-out noise)
- Spike detection: 1s sampling of `reservation_create_total{result="queue_full"}`
  from `:9090/metrics`; analysis window = seconds 20–100 (steady load)

### Results — client-observed latency (k6)

| Metric | before (5s fixed) | after (jitter backoff) | change |
|---|---|---|---|
| 429 reject latency p99 | **20.01s** | **1.25s** | **-93.8% (16x)** |
| 429 reject latency avg / med | 20.0s / 20.0s | 711ms / 708ms | -96.4% |
| 429 reject latency max | 20.01s | 1.38s | |
| success (201) latency p99 | 10.1s | 1.18s | -88.3% |
| success (201) latency max | 20.12s | 1.5s | |
| requests | 51,980 (546.7/s) | 49,971 (550.4/s) | ~equal demand |
| iterations completed | 25,914 | 28,063 | +8.3% |
| 201 / 429 / 408 / 5xx | 25,824 / 90 / 0 / 0 | 21,666 / 6,397 / 0 / 0 | see interpretation |

The before run's reject latency is a degenerate distribution at exactly 20s: every
429 is a request that slept through all four fixed 5s backoffs. Successful requests
were taxed the same way — a success on the n-th attempt cost n x 5s, which is why the
success p99 was 10.1s and the max 20.12s.

### Results — retry synchronization (server-side queue-full events, 1s resolution)

| Statistic (window 20–100s) | before | after |
|---|---|---|
| queue-full events | 1,559 (19.2/s) | 41,218 (508.9/s) |
| per-second coefficient of variation | 0.30 | **0.07** |
| mean rate by second-mod-5 phase | 21.2 / 26.4 / 21.2 / 13.4 / 13.9 | 503 / 495 / 507 / 520 / 519 |
| phase peak/trough ratio | **2.0x (5s-periodic bursts)** | **1.05x (flat)** |

The before series has visible 5-second periodicity — retry cohorts waking in lockstep
(raw deltas cycle ~[12,12,24,26,14]) — exactly the thundering-herd signature. The
after series is statistically flat: full jitter removed all periodic structure.

### Interpretation

1. **Acceptance met.** p99 queue-reject latency dropped 16x (20.01s -> 1.25s) and the
   5s-periodic retry bursts are gone (phase asymmetry 2.0x -> 1.05x, CV 0.30 -> 0.07).
2. **The 429 count rising from 90 to 6,397 is the intended semantics, not a regression.**
   The old policy absorbed the wait server-side: VUs sat parked for up to 20s inside a
   handler, which throttled instantaneous demand and let most requests eventually
   squeeze through — few 429s, but everyone slow, and ~120 connections pinned. The new
   policy spends its whole retry budget in <=1.4s and then hands the wait to the client
   via `Retry-After: 1`. Same offered load (~550 req/s), faster failure, +8.3% more
   iterations completed.
3. **`REQUEST_TIMEOUT=10s` never triggered** (0 x 408; after max latency 1.5s): under
   queue-full the backoff budget, not the request deadline, is binding. The deadline
   remains a backstop for slow-DB scenarios.
4. Server-side queue-full events grew ~26x because attempts now return instantly
   instead of sleeping 5s between tries; each event is O(one Lua call) in Redis, and
   the flat 509/s rate shows the queue gate absorbing it without periodic stress.

### Conclusion

Fixed-interval retries turned queue saturation into a 20-second stall for every
affected request and synchronized the retry herd on a 5s clock. Jittered exponential
backoff converts the same saturation into sub-1.4s rejections with a statistically
flat retry distribution, at the honest cost of surfacing more 429s for clients to
pace themselves with `Retry-After`. R-05 acceptance criteria are met.

---

## Experiment: RequireActive TTL Status Cache — Auth Throughput and DB Load (R-15)

### Objective

Quantify the effect of putting a 30s in-process TTL cache (`AUTH_STATUS_CACHE_TTL`) in front of
`RequireActive`'s per-request `SELECT status FROM users WHERE id=$1` lookup, on the two things the
roadmap's acceptance criteria name:

1. **DB load** on the `users` table — must drop, and
2. **auth-endpoint throughput** — must increase.

Measured on `GET /v1/users/me`, chosen because its handler (`GetMe`) reads only the `reservations`
and `orders` tables — so the *only* `users`-table access per request is `RequireActive`'s own status
check, isolating the cache's effect on that table with no confounding queries.

### Environment

- Apple Silicon (darwin/arm64), API run as a host binary (not containerized)
- `before` / `after` are **not two commits** — R-15 is uncommitted at measurement time, so the two
  binaries are built from the same working tree with the R-15 changes `git stash push -u`'d away for
  `before` and restored for `after`. (This document's first experiment likewise compared by git tag
  rather than commit; the comparison mechanism follows what's practical at measurement time.)
- DB: tmpfs `postgres-test` (5433); between runs the six domain tables are truncated and the `users`
  table + index stat counters are reset via `pg_stat_reset_single_table_counters` so `idx_scan`/
  `seq_scan` start at 0. Redis: local.
- Config for both runs: rate limiting off (so setup()'s serial registration isn't throttled),
  `LOG_LEVEL=warn`; `after` additionally has the shipped `AUTH_STATUS_CACHE_TTL=30s` default.
- Load: k6 v1.6.1. Two profiles:
  - **paced** — `loadtest/status-cache.js`, `constant-vus` 100 for 5m with `sleep(0.1)` per iteration
    (10× the 30s TTL, so steady-state hit ratio spans ~10 cache cycles); all 100 VUs registered and
    logged in once in `setup()`, so the measured window excludes bcrypt register/login cost.
  - **burst** — no think-time, `constant-vus` 200 for 30s, to drive the server to its throughput
    ceiling (the paced profile is demand-bound below the ceiling, so it cannot show a throughput
    delta on its own — see Interpretation).
- DB-load signal: `users`-table `seq_scan + idx_scan` from `pg_stat_user_tables` after each paced run
  (Postgres plans this 100-row table as a Seq Scan, so the table-level sum — not any single index —
  is the ground truth for "how many times the row was read"). Hit ratio: after-only, from
  `auth_status_cache_total{result}` at `:9090/metrics`.

### Results — DB load on the `users` table (paced, 5m)

| Metric | before (no cache) | after (30s TTL cache) | change |
|---|---|---|---|
| `users`-table reads (`seq_scan + idx_scan`) | **279,395** | **1,164** | **−99.6% (240×)** |
| GetMe iterations completed | 279,292 | 284,173 | ~equal offered load |
| reads per iteration | ~1.00 | ~0.004 | 1 status query/req → ~1 per 240 req |

Before, the `users`-table read count tracks the iteration count almost exactly (279,395 vs 279,292) —
one status lookup per request, as expected. After, the 1,164 reads are the 1,000 cache misses (100
users × ~10 TTL cycles over 5 minutes) plus setup's 100 logins and background health/stat noise.

### Results — cache hit ratio (after-only, paced)

| `auth_status_cache_total` | count |
|---|---|
| `result="hit"` | 283,173 |
| `result="miss"` | 1,000 |
| hit ratio | **99.65%** |

The 1,000 misses match the analytic prediction exactly: 100 distinct users, each entry expiring once
per 30s TTL across a 300s run = 100 × 10 = 1,000 cold lookups; everything else is served from cache.

### Results — throughput and latency

Paced (100 VUs, `sleep(0.1)` — realistic think-time, demand-bound):

| Metric | before | after |
|---|---|---|
| throughput (req/s) | 899.7 | 915.3 |
| latency med / p95 / p99 | 4.57 / 18.8 / 27.4 ms | 3.22 / 15.4 / 26.6 ms |

Burst (200 VUs, no think-time — driven to the server's ceiling):

| Metric | before | after | change |
|---|---|---|---|
| throughput (req/s) | **2,450** | **3,523** | **+43.8%** |
| latency med | 43.4 ms | 28.6 ms | −34.1% |
| latency p95 / p99 | 95.5 / 127.2 ms | 74.7 / 103.4 ms | −18.7% p99 |

### Interpretation

1. **Acceptance met on both counts.** `users`-table DB load dropped 240× (−99.6%) at a 99.65% cache
   hit ratio, and saturated throughput rose 43.8% (2,450 → 3,523 req/s) with lower latency across the
   distribution.
2. **The paced profile shows no throughput delta by design, and that's the honest reading, not a null
   result.** At 100 VUs × 100ms think-time the offered load (~1,000 req/s) sits below the server's
   ceiling, so both builds serve it in full — throughput is demand-bound, not server-bound, and the
   two numbers (899.7 vs 915.3) are within noise. The cache's win at this load level is entirely the
   DB-load reduction; it converts a per-request DB round trip into headroom. The burst profile exists
   precisely to cash that headroom out as throughput by removing the think-time and pushing past the
   ceiling.
3. **Why the throughput gain is 44% and not 240×.** The DB-load metric is scoped to the `users` table,
   which the cache eliminates almost entirely. But `GetMe` still issues its two other queries
   (`reservations`, `orders`) on every request regardless of the cache — those are unchanged. So the
   cache removes one of three DB round trips per request; the ~44% saturated-throughput gain is
   consistent with lifting roughly a third of the per-request DB work off the hot path.
4. **A machine-suspend event invalidated a first burst run and was discarded.** The laptop slept
   mid-probe (30s test, 15m+ wall clock, a single request with `max=15m1s`); the reported burst
   numbers are from a clean re-run with the machine awake. Noted for honesty about the measurement
   process, not as a result.

### Conclusion

Caching `RequireActive`'s status lookup for 30s removes essentially all of the `users`-table read load
it generated (240× fewer reads, 99.65% hit) and, once the server is actually saturated, converts that
freed DB work into a 43.8% throughput gain with lower latency. At realistic think-time load the gain is
latent (demand-bound) and shows up purely as DB headroom — the burst profile is what demonstrates it
becomes throughput under pressure. The cost is a bounded ban-enforcement delay (≤ TTL), which the in-tx
write-path check makes irrelevant to stock safety (see Decision 28). R-15 acceptance criteria are met.

## Experiment: LIMIT/OFFSET + COUNT(*) OVER() vs. Keyset Pagination (R-17)

### Objective

R-17's acceptance criterion is `EXPLAIN ANALYZE` evidence that deep pagination moves from O(offset) to
O(page) for the two list endpoints being migrated: `GET /v1/activities` (`ActivityRepo.ListActivities`)
and `GET /v1/orders` (`OrderRepo.GetOrders`). Both old queries share a `COUNT(*) OVER()` window function
with no `PARTITION BY`/inner `ORDER BY`, which is expected to force Postgres to materialize the entire
matching row set on every call — the honest question this experiment answers is not just "is a deep
offset slower than a shallow one" but "is the *old* query already expensive at any offset, and is the
*new* query flat at any depth."

### Environment

- `postgres-test` (tmpfs, port 5433), Postgres 16, via `docker exec psql`.
- Seed: 50,000 activities (+ matching `ticket_stock` rows) and 50,000 orders for a single seed user
  (one reservation/activity per order, `created_at` spaced 1 second apart descending from `now()`, so
  ordering is deterministic). `ANALYZE` run on all four tables after seeding.
- Each query run twice; the numbers below are the second (warm) run. All eight plans captured with
  `EXPLAIN (ANALYZE, BUFFERS)` in the same `psql` session.
- "Shallow" = `OFFSET 0` / first page. "Deep" = `OFFSET 49900` for the old queries, and — for a fair
  comparison — a cursor positioned at the equivalent depth (`after_id`/`after_created_at`+`after_id`
  found via a one-time, untimed lookup query) for the new ones. New queries fetch `LIMIT 21` (`limit`
  20 + 1, matching the repo's fetch-and-trim `hasMore` technique) rather than 20.
- Cleanup: none needed — the next `make test-integration` run's `truncateAll(t)` clears the seed data as
  a side effect of ordinary test hygiene (CLAUDE.md's ask-before-destructive-ops rule doesn't apply to
  the test DB's own established per-test truncation).

### Results — activities

| # | Query | Execution Time | Plan shape |
|---|---|---|---|
| 1 | OLD, `OFFSET 0` | 27.696 ms | `WindowAgg` over a full `Merge Join` of all 50,000 rows |
| 2 | OLD, `OFFSET 49900` | 26.671 ms | same — `WindowAgg` still materializes all 50,000 rows |
| 3 | NEW, first page (no cursor) | 0.021 ms | `Merge Join`, `Limit` short-circuits after 21 rows |
| 4 | NEW, deep cursor (`after_id`, same depth as #2) | 0.034 ms | `Index Scan` on `idx_activities_id_desc` (`id < :cursor`), `Nested Loop` into `ticket_stock`, `Limit` after 21 rows |

### Results — orders

| # | Query | Execution Time | Plan shape |
|---|---|---|---|
| 5 | OLD, `OFFSET 0` | 11.824 ms | `WindowAgg` over a full `Index Scan` of the user's 50,000 rows |
| 6 | OLD, `OFFSET 49900` | 15.129 ms | same — `WindowAgg` still materializes all 50,000 rows |
| 7 | NEW, first page (no cursor) | 0.032 ms | `Index Scan` on `idx_orders_user_created`, `Incremental Sort` (presorted on `created_at`) for the `id` tie-break, `Limit` after 21 rows |
| 8 | NEW, deep cursor (`after_created_at`+`after_id`, same depth as #6) | 0.024 ms | `Index Cond: created_at <= :cursor` on `idx_orders_user_created`, residual `Filter: ROW(created_at, id) < ROW(...)` removes exactly 1 row, `Limit` after 21 rows |

### Interpretation

1. **The old queries are uniformly expensive, not offset-scaling.** Activities: 27.696 ms at offset 0
   vs. 26.671 ms at offset 49900 — statistically the same. Orders: 11.824 ms vs. 15.129 ms — noise-level
   difference, not a 49,900-row-deep penalty. This confirms the predicted mechanism: with no
   `PARTITION BY` and no `ORDER BY` inside `OVER()`, `WindowAgg` must compute the count over the *entire*
   input relation before `Limit` can even start trimming — every plan literally shows
   `rows=50000 loops=1` flowing into the `WindowAgg` node regardless of where `OFFSET` lands. The
   textbook "O(offset) scan-then-discard" framing undersells the old query's cost: it is already O(N)
   on its *first* row, at *any* offset.
2. **The new queries are flat regardless of depth, and the depth is what R-17 was measuring.**
   Activities: 0.021 ms (first page) vs. 0.034 ms (deep cursor, same nominal depth as the OLD #2 case) —
   both sub-millisecond, both bounded by fetching 21 rows through an index. Orders: 0.032 ms vs. 0.024 ms
   — same story. This is the O(page) result the acceptance criterion asks for: cost is a function of
   `limit`, not of how far into the dataset the cursor points.
3. **The `id` tie-break lands exactly where predicted.** Plan #8 shows Postgres pushing
   `created_at <= :cursor` down as an index condition on `idx_orders_user_created` (no new index
   needed, confirming the plan's index analysis), then applying the full `(created_at, id) < (...)`
   comparison as a residual `Filter` that removes exactly **1 row** — i.e. the tie-break costs one extra
   row check, not a sort or scan blowup. This is concrete evidence for the design's claim that
   `idx_orders_user_created`'s missing `id` column doesn't matter in practice.
4. **Speedup magnitude**: activities first-page 27.696 ms → 0.021 ms (≈1,319×); orders deep-cursor
   15.129 ms → 0.024 ms (≈630×). These numbers are illustrative of the mechanism, not a promise about
   production latency — real activity/order counts are far below 50,000 today, so the *practical* win at
   current scale is smaller; the point of the experiment is that the new query's cost no longer grows
   with dataset size the way the old one's did.

### Conclusion

Both migrated endpoints move from a query that is already O(N) on every call (window-function
materialization, ~12–28 ms uniformly across offsets at 50k rows) to a query that is O(page) regardless
of position (~0.02–0.03 ms, bounded by `limit+1` rows through an existing index). No new index was
required for either table. R-17's acceptance criterion — `EXPLAIN ANALYZE` evidence of the O(offset) →
O(page) shift — is met for both endpoints.

---

## Experiment: DB Connection Pool Sizing — 25 vs 50 vs 100 (R-18)

### Sizing Formula — Starting Point

Two starting-point lenses, per the roadmap's instruction to begin from a formula rather than guessing:

1. **Core-count formula** (`connections ≈ cores × 2 + effective_spindle_count`): the local test machine
   has 8 cores (`sysctl -n hw.ncpu`); for SSD/NVMe storage, effective spindle count is conventionally
   ~1. This gives **8×2+1 = 17** — a number *lower* than the already-proven-insufficient default of 25.
   This undershoot is diagnostic, not a formula error: the formula estimates the point past which more
   connections mostly add CPU context-switching overhead for queries *concurrently executing* on the DB
   server. It says nothing about client-side request-queueing depth, which is this system's actual
   bottleneck — 1,333 concurrent HTTP callers queueing for a much smaller number of short-lived
   connections, as the original experiment above already established. The formula is a reasonable
   starting anchor per the roadmap's instruction, but it is not expected to be the right answer here, and
   it wasn't.

2. **Budget-allocation lens** (the roadmap's stated alternative): Postgres's `max_connections=100`
   (image default, unmodified) with `superuser_reserved_connections=3` leaves a ~97-connection ceiling
   for a single instance before Postgres itself starts refusing connections.

25/50/100 was chosen to bracket both lenses: below the core-count formula's neighborhood, at a plausible
middle value, and at the practical ceiling of the budget-allocation lens.

### Setup

- Tool: k6, same two scenarios as the original Load Test Scaling experiment above, reused via
  `loadtest/load.js` (now parameterized: `BROWSE_VUS`/`RESERVATION_VUS` env vars, added by this task;
  defaults unchanged at 30/10 for light local runs).
- `BROWSE_VUS=1000 RESERVATION_VUS=333` — reproduces the original experiment's 1,333-total-VU
  pool-saturation scale.
- Containerized api via `docker compose up -d --force-recreate api` between runs, with
  `DB_MAX_OPEN_CONNS`/`DB_MAX_IDLE_CONNS`/`DB_CONN_MAX_LIFETIME`/`DB_CONN_MAX_IDLE_TIME` passed through
  as environment overrides. (`docker-compose.yml` previously did not pass any of these through at all —
  the containerized api always used the Go-level defaults regardless of `.env`; fixed as part of this
  task, since otherwise the tuning work would be inert under docker-compose.)
- `DB_MAX_IDLE_CONNS` held fixed at **10** across all three runs — deliberate. Under the sustained
  saturation this sweep creates, a returned connection is immediately reacquired by the next queued
  goroutine before it idles long enough to hit the idle cap, so this keeps the sweep a genuine
  single-variable experiment on `DB_MAX_OPEN_CONNS` (confirmed by the pool metrics below: `idle=0`
  throughout peak load in every run).
- Rate limiter disabled (`RATE_LIMIT_ENABLED=false`).
- Postgres `max_connections=100`, `superuser_reserved_connections=3` — image defaults, untouched.
- Activity: 17,000 tickets (unchanged from the original experiment; `load.js`'s `setup()`).

**Methodology correction found during this experiment.** `loadtest/load.js`'s `reservationFlow()`
checked the register response for HTTP `200`, but `POST /v1/register` actually returns `201 Created`
(matching its own Swagger annotation and `ConfirmReservation`'s sibling check, which correctly expects
`201`). Since that check gated whether the function continued, the `reservation_flow` scenario had —
since the commit that reduced its VU counts for local testing — never once reached login/reserve/confirm;
it only ever retried `register()` in a loop, sleeping 1s between attempts. `git blame` confirms this
predates this task. It was fixed (`200` → `201`) here because it directly blocks this experiment's own
goal of measuring the real write path; a discarded pre-fix N=25 run showed a 0% pass rate on that check
for 100% of `reservation_flow` iterations (23,057 out of 23,057), confirming the bug was total, not
partial. **The original "Load Test Scaling — 30 VU vs 1,000 VU" experiment's `reservation_flow` numbers
above almost certainly have the same flaw** — those figures should be read as register-retry-loop
latency, not full register→login→reserve→confirm latency. This also means the results below are not
directly comparable to that experiment's table: this sweep's `browse` p95 is measurably worse at the same
`DB_MAX_OPEN_CONNS=25` (1.20s here vs. 534ms there) because this run has genuine reserve/confirm write
traffic competing for the same connections, which the original run never actually generated. This sweep
is the more realistic measurement of the two.

### Load Parameters

| Parameter              | N=25 Run | N=50 Run | N=100 Run |
|-------------------------|----------|----------|-----------|
| DB_MAX_OPEN_CONNS        | 25       | 50       | 100       |
| DB_MAX_IDLE_CONNS        | 10       | 10       | 10        |
| browse VUs               | 1,000    | 1,000    | 1,000     |
| reservation VUs (peak)   | 333      | 333      | 333       |
| Total max VUs            | 1,333    | 1,333    | 1,333     |
| Duration                 | 5 min    | 5 min    | 5 min     |
| Tickets (activity)       | 17,000   | 17,000   | 17,000    |

### Results

#### Thresholds

| Metric                 | Threshold | N=25      | N=50      | N=100     |
|--------------------------|-----------|-----------|-----------|-----------|
| browse p(95)              | < 300ms   | ✗ 1.20s   | ✗ 629ms   | ✗ 582ms   |
| reservation_flow p(95)    | < 1,000ms | ✗ 10.75s  | ✗ 10.47s  | ✗ 10.46s  |
| error rate                 | < 5%      | ✓ 0.71%   | ✓ 0.53%   | ✓ 0.58%   |

#### HTTP Latency

| Metric | N=25 browse | N=50 browse | N=100 browse | N=25 reservation | N=50 reservation | N=100 reservation |
|--------|-------------|-------------|---------------|-------------------|--------------------|----------------------|
| avg    | 279ms       | 159ms       | 179ms         | 2.48s             | 2.17s              | 2.51s                |
| med    | 80.5ms      | 58.4ms      | 81.4ms        | 655ms             | 558ms              | 667ms                |
| p90    | 766ms       | 397ms       | 388ms         | 10.35s            | 10.23s             | 10.26s               |
| p95    | 1.20s       | 629ms       | 582ms         | 10.75s            | 10.47s             | 10.46s               |

#### Throughput

| Metric              | N=25    | N=50      | N=100   |
|----------------------|---------|-----------|---------|
| Total HTTP requests   | 727,635 | 1,002,368 | 940,982 |
| RPS                   | 2,420   | 3,244     | 3,055   |
| http_req_failed       | 0.71%   | 0.53%     | 0.58%   |
| Data received         | 1.1 GB  | 1.6 GB    | 1.6 GB  |

#### DB Pool Metrics at Peak Load

Sampled from `:9090/metrics` (`db_connections_*`, backed by `sql.DB.Stats()`) every 30s during each run.

| N   | db_connections_open (steady state) | db_connections_idle | db_connections_waited_total (run delta) | Notable |
|-----|--------------------------------------|----------------------|--------------------------------------------|---------|
| 25  | 25, pinned                           | 0                    | 521K → 1.07M (+549K)                       | Fully saturated the entire run |
| 50  | 50, one brief dip to 36              | 0 (dip: 4)           | 98K → 841K (+743K)                         | Fully saturated almost the entire run |
| 100 | 100, brief dips to 47/59/75          | 0 (dips always held exactly 10 idle) | 34K → 775K (+741K)       | Fully saturated most of the run; **a concurrent admin `psql` connection was refused — `sorry, too many clients already`** — while the api's own pool held exactly 100 connections, confirming zero headroom left in Postgres's `max_connections=100` |

#### ConnMaxIdleTime Reclaim (post-N=100 run, no further load)

| t+     | db_connections_open / idle |
|--------|------------------------------|
| 0 min  | 10 / 10                      |
| 3 min  | 10 / 10                      |
| 6 min  | 1 / 1                         |

`SetConnMaxIdleTime(5m)` — new in this task, previously absent from the codebase entirely — measurably
reclaims connections: the drop from 10→1 lands after the 5-minute idle threshold (between t+3 and t+6),
not before, confirming real behavior rather than a compiling no-op. (The immediate 100→10 drop at t+0 is
`MaxIdleConns=10` capping the steady-state idle pool the instant load stops — a separate, pre-existing
mechanism, not evidence of `ConnMaxIdleTime`.)

### Observation

- **`browse` (read-only) scales predictably with pool size, with clear diminishing returns.** 25→50
  connections cuts browse p95 by 48% (1.20s → 629ms); 50→100 cuts it by only 7.5% further
  (629ms → 582ms). This is the inflection point the roadmap asked this sweep to find: the first 25
  additional connections buy most of the available improvement, and the next 50 buy comparatively little.

- **`reservation_flow` does not respond to pool size at all** — p95 stays inside a 3% band (10.75s →
  10.47s → 10.46s) across all three runs. `POST /v1/register` (`bcrypt.GenerateFromPassword`) and
  `POST /v1/login` (`bcrypt.CompareHashAndPassword`) both run at `bcrypt.DefaultCost` — CPU-bound work,
  independent of DB connections. With up to 333 concurrent `reservation_flow` VUs each generating a
  fresh user and logging in every iteration, and only 8 CPU cores on the test machine, this is consistent
  with bcrypt hashing — not DB connection availability — dominating that scenario's tail latency.
  Increasing `DB_MAX_OPEN_CONNS` further would not be expected to help this scenario; that is a separate
  CPU-capacity question outside this item's scope.

- **Throughput does not improve monotonically past 50.** RPS rises 25→50 (2,420 → 3,244, +34%) but
  *dips* 50→100 (3,244 → 3,055, −5.8%). Connections past the useful point add Postgres-side bookkeeping
  overhead (connection/lock-manager contention) without a corresponding benefit — a concrete instance of
  the general "more connections ≠ more throughput past a point" caution behind connection-pooling
  guidance.

- **100 connections leaves zero headroom in Postgres's own budget.** At `DB_MAX_OPEN_CONNS=100` under
  peak load, the api's pool alone reached exactly 100 open connections — precisely Postgres's
  `max_connections=100` — and a concurrent admin `psql` connection attempt was refused outright. This is
  the risk the roadmap's own phrasing anticipated ("Postgres 端 max_connections 的預算分配") and it is now
  empirically confirmed rather than theoretical: running at 100 is unsafe in practice, since it starves
  out any other legitimate connection (migrations, monitoring, a second replica).

### Dual-Replica Connection Budget

Formula: `per-replica DB_MAX_OPEN_CONNS ≈ (max_connections - headroom) / N`, where `headroom` reserves
`superuser_reserved_connections` (3, default) plus a margin for admin/migration/monitoring connections
(`migrate-test`, `psql`, health tooling) — call it 10 total.

| Replicas (N) | Effective budget = (100 − 10) / N | vs. this sweep's empirical sweet spot (50) |
|--------------|--------------------------------------|-----------------------------------------------|
| 1            | 90                                   | Untested at this sweep; the 100-run's throughput dip suggests 90 may not help much over 50 either — the sweep's own 50 recommendation stands for N=1 |
| 2            | 45                                   | Close to 50 — reassuring alignment between the formula and the empirical result |
| 3            | 30                                   | Between this sweep's 25 and 50 runs — expect some of the 25-run's pool pressure (browse p95 ≈ 1s territory) to reappear |

This is documented math, not a live multi-replica k6 run — out of scope for this S-sized item. R-18's own
acceptance criteria is an experiments.md section plus a `.env.example` update, not a live dual-replica
sweep; that belongs to Phase 2's overall done-definition (2 replicas + full k6 suite), likely a dedicated
later task once a second replica is actually stood up (R-20-adjacent).

### Conclusion

1. The default `DB_MAX_OPEN_CONNS=25` is confirmed, again, as an unnecessarily tight ceiling for
   `browse`-style read traffic at high concurrency — but it is not the root cause of `reservation_flow`'s
   tail latency, which is dominated by bcrypt CPU cost instead.

2. **`DB_MAX_OPEN_CONNS=50`** is the recommended value. It captures the large majority of the available
   pool-related latency improvement (the 25→50 step delivers a 48% browse p95 reduction; 50→100 delivers
   only 7.5% more), without 100's throughput regression or its complete consumption of Postgres's
   connection budget.

3. **`DB_MAX_IDLE_CONNS=10`** is unchanged. The sweep held it fixed by design (see Setup), and since all
   three runs saturate the pool during load (`idle=0`), this dimension wasn't exercised by the sweep
   itself — 10 remains a reasonable steady-state floor for post-load idle capacity.

4. **`DB_CONN_MAX_IDLE_TIME=5m`** (new setting, added by this task) is confirmed working empirically:
   idle connections measurably reclaim after the 5-minute window (10 → 1 between t+3min and t+6min
   post-load).

5. For a future multi-replica deployment, start from the Dual-Replica Connection Budget table above, but
   re-sweep rather than assume the formula holds exactly — this experiment only validates the
   single-instance case.

6. Separately from pool sizing: `loadtest/load.js`'s `reservationFlow()` had a latent register-status
   check bug (expected `200`, actual `201`) that silently prevented the scenario from ever exercising
   login/reserve/confirm since the commit that reduced its VU counts. Fixed here as a prerequisite for
   this experiment; also affects how the original Load Test Scaling experiment's `reservation_flow`
   numbers should be read (see Setup above).

## Experiment: Reservations Overlapping Index Cleanup (R-19)

### Objective

`reservations` is the hottest write table in the system, but carried three heavily overlapping partial
indexes — all leading with `user_id`, all `WHERE status = 'active'` — added by three separate migrations:

| Index | Definition | Migration |
|---|---|---|
| `idx_reservations_user_active` | `(user_id, expires_at) WHERE status='active'` | `20260225000001` |
| `idx_reservations_user_activity_active` | `(user_id, activity_id) WHERE status='active'` | `20260225000002` |
| `idx_reservations_user_active_created` | `(user_id, created_at DESC) WHERE status='active'` | `20260304000002` |

Every reservation state transition (create/confirm/cancel/expire) pays the write cost of maintaining all
three. The roadmap explicitly forbids deciding which to drop by inspection alone: measure
`pg_stat_user_indexes.idx_scan` after a k6 run, drop only what shows zero usage, and use
`DROP INDEX CONCURRENTLY` since this table cannot tolerate a blocking lock.

### Setup

- Tool: k6, `loadtest/load.js`, same `BROWSE_VUS=1000 RESERVATION_VUS=333` scale as R-18 (reused for
  consistency and because it's already proven to generate substantial write volume).
- **Script change**: `reservationFlow()` previously never called `GET /v1/users/me` — the query backing
  `idx_reservations_user_active_created` per that migration's own comment. Added a `getMe(token)` call
  (already exported, unused, in `loadtest/utils.js`) right after `createReservation` succeeds and before
  `confirmReservation`, so the measurement actually exercises all three candidate indexes' real access
  patterns instead of silently missing one.
- Environment: docker-compose `postgres` (5432, `ticketdb`), `DB_MAX_OPEN_CONNS=50` (R-18 default),
  `RESERVATION_TTL=30s` (code default, not overridden by docker-compose.yml).
- `pg_stat_reset()` run immediately before each measurement pass for a clean `idx_scan` baseline.

### Methodology problem found during this experiment

A first pass — `pg_stat_reset()` then one `BROWSE_VUS=1000 RESERVATION_VUS=333` run of the (now-fixed)
script — reported **zero** `idx_scan` for all three candidates, including
`idx_reservations_user_active_created`, even though the `get_me 200` check confirmed `GET /v1/users/me`
was called 5,659 times successfully. Taken at face value, the literal roadmap instruction ("one k6 pass,
zero-scan → drop") would say to drop all three, including the one a migration comment explicitly says is
required.

Root cause, confirmed via direct inspection: `reservations` after that run held 16,540 rows but only
1,888 kB (≈236 pages) — and, more importantly, all four `WHERE status='active'` partial indexes
(including the out-of-scope `idx_reservations_active_expires_at`, used by batch expiry) only ever index
the *currently-active* subset, not full table history. With `RESERVATION_TTL=30s` and `load.js`'s flow
confirming almost immediately after creating, the concurrently-active population at any instant during
the run was only a handful of rows — far too small for Postgres's planner to prefer any of the
`user_id`-led partial indexes over a trivially-cheap alternative. This is a **data-scale confound in the
measurement, not evidence of true production usage** — exactly the kind of mistake the roadmap's
"measure, don't guess" instruction exists to prevent, just one level deeper than expected (the *first*
measurement was misleading too).

Verified directly with `EXPLAIN ANALYZE` against a real, matching row:

```
-- 1 concurrently-active row in the whole table
Sort  (cost=8.16..8.16 rows=1 width=40) (actual rows=1 loops=1)
  ->  Index Scan using idx_reservations_active_expires_at on reservations
        Index Cond: (expires_at > now())
        Filter: (user_id = '...'::uuid)
```

— `GetActiveReservations` reached for the *other*, out-of-scope `expires_at`-led active index instead of
any of the three candidates, purely because the active subset was tiny.

**Fix**: rebuilt the measurement at a realistic concurrently-active scale (~15,000 rows, matching the
order of magnitude the pre-R-16 `experiments.md` entries needed before bitmap/index scans started
winning over sequential scans for this table). Two ways this was done, both verified to leave
`ticket_stock` byte-for-byte consistent afterward (`confirmed_quantity`/`active_reservations` checked
before and after against `SELECT COUNT(*) ... WHERE status='active'`):

1. A combined k6 script (`register → login → createReservation → getMe → createReservation-again`,
   deliberately never confirming) run against real user accounts, exercising both target query shapes
   while genuinely concurrent — real API calls only, so `ticket_stock.active_reservations` stays
   consistent and self-heals via the normal expire path once `RESERVATION_TTL` elapses. This bracketed
   the crossover point (~700–1,000 concurrent active rows was still not enough to flip the plan choice).
2. A direct bulk `INSERT ... SELECT DISTINCT user_id ... LIMIT 15000` of genuinely `'active'` rows
   (verified against real, existing, FK-valid `user_id`s) to reach realistic scale immediately, followed
   by `ANALYZE`, then real query executions (not just `EXPLAIN`) against 200 real user IDs from that
   batch, then immediate cleanup (`DELETE ... WHERE status='active'`) and a `ticket_stock` consistency
   check. This path never touches `ticket_stock` (it isn't in the write path for a raw `INSERT`), so the
   before/after check confirms no drift was introduced.

### Results — `idx_scan` at small scale (single default-scale k6 run, ~16.5k total rows, active population ≈ 0–5 concurrently)

| Index | idx_scan |
|---|---|
| `idx_reservations_user_active` | 0 |
| `idx_reservations_user_activity_active` | 0 |
| `idx_reservations_user_active_created` | 0 |
| `idx_reservations_active_expires_at` (out of scope) | 16,155 |
| `idx_reservations_activity_status` (out of scope) | 893 |

### Results — `idx_scan` at realistic scale (15,000 concurrently-active rows, 200 real executions of both target query shapes)

| Index | idx_scan |
|---|---|
| `idx_reservations_user_active` | **0** |
| `idx_reservations_user_activity_active` | **0** |
| `idx_reservations_user_active_created` | **400** (200 × `GetActiveReservations` + 200 × `CreateReservation`'s EXISTS check, via `BitmapOr`) |
| `idx_reservations_user_activity_confirmed` (out of scope) | 200 |

`EXPLAIN ANALYZE` at this scale confirms the plan choice directly:

```
-- GetActiveReservations, 15,000 concurrently-active rows
Index Scan using idx_reservations_user_active_created on reservations
  Index Cond: (user_id = '...'::uuid)
  Filter: (expires_at > now())

-- CreateReservation's one-ticket-per-activity EXISTS check, same scale
Bitmap Heap Scan on reservations
  Recheck Cond: ((user_id=... AND activity_id=20 AND status='confirmed')
                 OR (user_id=... AND status='active'))
  ->  BitmapOr
        ->  Bitmap Index Scan on idx_reservations_user_activity_confirmed
        ->  Bitmap Index Scan on idx_reservations_user_active_created
```

Notably, `idx_reservations_user_activity_active` — the index whose columns `(user_id, activity_id)` look
like the most literal match for the EXISTS check — is *not* the one the planner picks for the active leg
even at this scale. `idx_reservations_user_active_created` covers it instead via `BitmapOr`, leaving
`idx_reservations_user_activity_active` with zero scans in every scenario tested (0, 1, ~700–1,000, and
15,000 concurrently-active rows).

### Results — write-path p95, before vs. after dropping the two unused indexes

Same `BROWSE_VUS=1000 RESERVATION_VUS=333` k6 run, before migration vs. after `docker compose up -d
--build api` picked up the new migration (rebuild required — `migrations/` is baked into the image at
build time, so `--force-recreate` alone is not sufficient, unlike R-18's env-var-only changes).

| Metric | Before (8 indexes) | After (6 indexes) | Δ |
|---|---|---|---|
| `reservation_flow` p95 | 10,434.5ms | 10,413.5ms | −21ms (flat, within noise) |
| `reservation_flow` p90 | 10,100.2ms | 10,061.3ms | flat |
| `reservation_flow` med | 454.9ms | 444.2ms | flat |
| `browse` p95 | 946.0ms | 945.4ms | flat |
| `http_req_failed` | 0.508% | 0.499% | flat |
| `get_me 200` check | 5,659/5,659 pass | present, passing | — |

No regression — the flat-to-slightly-improved numbers are consistent with removing two indexes' write
maintenance cost against a write path whose latency is otherwise dominated by `bcrypt.DefaultCost` (per
R-18), not index count.

### Conclusion

1. **Dropped** (zero `idx_scan` at every tested scale, including a realistic 15,000-row concurrently-active
   population): `idx_reservations_user_active` and `idx_reservations_user_activity_active`. Migration:
   `migrations/20260710084116_drop_unused_reservations_indexes.sql`, using `DROP INDEX CONCURRENTLY` (and
   `-- +goose NO TRANSACTION`, this repo's first use of both — required since `CONCURRENTLY` cannot run
   inside a transaction block).

2. **Kept**: `idx_reservations_user_active_created` — confirmed necessary at realistic scale for both
   `GetActiveReservations` (`GET /v1/users/me`) directly and as `CreateReservation`'s EXISTS-check active
   leg via `BitmapOr`. A single small-scale k6 pass alone would have wrongly flagged this one too; the
   fix was recognizing that `WHERE status='active'` partial indexes on this table are sized by
   *concurrently*-active reservation count, not total historical row count, and `RESERVATION_TTL=30s`
   combined with `load.js`'s immediate-confirm flow keeps that population too small to matter unless
   deliberately built up for the measurement.

3. **Methodological note for future index-cleanup work on this table**: "one k6 pass, check `idx_scan`"
   is necessary but not sufficient when the index in question is a `WHERE status='active'`-style partial
   index gated by a short TTL — the measurement must independently ensure the *concurrently-active*
   population reaches a realistic order of magnitude, not just that overall request volume is high.

4. All existing tests (`make test-all`) pass unchanged after the drop — expected, since no application
   SQL text or transaction logic changed, only which existing, already-correct index the planner picks.

---

## Experiment: Legacy vs ZSET Queue A/B + Dual-Replica k6 — Phase 2 Done Definition (R-14/R-18 closure)

Date: 2026-07-10

### Objective

Close the three deferred acceptance items that R-14, R-16 and R-18 all pointed at "a later A/B task":

1. Full k6 suite against **two API replicas sharing one Redis and one Postgres** (Phase 2 done definition).
2. **starvation = 0, oversell = 0** under two replicas.
3. **1-vs-2 replica throughput comparison**, plus the legacy-vs-ZSET A/B that gates retiring the
   legacy `RedisQueue` (Decision 26 planned "A/B, then retire").

### Setup

- Machine: Apple M3 MacBook Air — API container(s), Postgres 16, Redis 7 and the k6 host binary
  (v1.6.1) all share this one machine. This bounds what "throughput scaling" can even mean here;
  see Caveats.
- API: docker-compose containers against the compose `postgres` (5432 `ticketdb`) — same convention
  as the R-18 pool sweep. Replica 2 comes from `docker-compose.dual.yml` (new): same image/env,
  published on 8081/9091.
- Pools: single-replica runs `DB_MAX_OPEN_CONNS=50` (R-18 result); dual-replica runs **45 per
  replica**, the live validation of R-18's documented budget `(max_connections − headroom)/N =
  (100 − 10)/2`.
- Queue config: defaults (`QUEUE_SIZE=1000`, `QUEUE_ADMISSION_WINDOW=8`, lease 6s, slot 10s);
  `RATE_LIMIT_ENABLED=false`; `REQUEST_TIMEOUT=10s` (default).
- Scripts: `load.js` at the R-18 scale (`BROWSE_VUS=1000 RESERVATION_VUS=333`, 5m) for runs 1–3;
  new `hotspot.js MODE=sellout` for run 4. Dual-replica traffic is spread by VU across
  `BASE_URL=http://localhost:8080,http://localhost:8081` (new comma-list support in `utils.js`;
  `setup()` stays pinned to the first host).
- Each run creates its own fresh activity; queue/DB state checked after each run.

### Results — Run 1–3: load.js, 1,333 VUs

| | Run 1: legacy, 1 replica | Run 2: ZSET, 1 replica | Run 3: ZSET, 2 replicas |
|---|---|---|---|
| Total RPS | 3,146.5 | 3,428.8 (+9.0% vs R1) | 3,517.2 (+2.6% vs R2) |
| browse p95 | 645.3 ms | 628.7 ms | **483.9 ms (−23% vs R2)** |
| reservation_flow p95 | 10.53 s | 9.05 s | 10.29 s |
| http_req_failed | 0.51% (4,826) | **0.05% (555)** | 0.26% (2,772) |
| reservations created | 3,995 | **7,933 (+98.6%)** | 4,077 (2,215 + 1,862) |
| `queue_timeout` results | 4,823 | 402 | 1,031 (443 + 588) |
| `error` results (500) | 3 | 161 | 1,740 (840 + 900) |
| post-run integrity | — | counters == rows, invariant 0, queues drained | counters == rows (4,077), invariant 0, queues drained |

Legacy-vs-ZSET (Run 1 vs 2, the retirement gate): ZSET admits `W=8` concurrently instead of the
dispatcher's strict one-at-a-time, so at the same offered load it **doubles successful
reservations, cuts queue timeouts 12×, and still improves total RPS** — a clear pass.

1-vs-2 replicas (Run 2 vs 3): total RPS barely moves (+2.6%) because both replicas share one
M3's CPU and the write path is bcrypt-bound (already established in R-18) — two replicas on one
laptop cannot demonstrate capacity scaling, only **correctness under two replicas**, which is the
Phase 2 gate. What does move: browse p95 improves 23% (two Go runtimes for the read path), and
the reservation successes split 54/46 across replicas — both replicas' waiters are admitted from
the shared queue with **no single-replica starvation**, the exact failure mode the legacy queue
would have produced here.

### Results — Run 4: hotspot.js sellout, 2 replicas (400 users, 200 tickets)

| Outcome | Count |
|---|---|
| 201 Created | **200** (== stock, exactly) |
| 409 sold out | **200** (== the rest, exactly) |
| 429 / 408 / 500 / hung (status 0) | **0 / 0 / 0 / 0** |
| iterations completed | 400 / 400 |
| create_reservation p95 | 1.32 s (includes queue wait at W=8) |

SQL verification (the experiments-file convention: counters vs actual rows): the activity ended
with exactly **200 reservation rows ever created** for 200 tickets; after their 30s TTL expired,
`ticket_stock` returned to `confirmed=0 active=0` with 200 `expired` rows — counters consistent
through the full lifecycle. Global invariant violations: 0. Both `ticket:queue:v2:z` and
`:processing` ZCARD = 0 after every run (no stranded waiters).

**Phase 2 done definition: all three items pass.** (FIFO-within-window semantics are additionally
pinned by the deterministic two-OS-process test `TestRedisZSetQueue_DualProcess_NoStarvation`.)

### Caveat: the 500s under saturation are an error-mapping gap, not a queue defect

The `error` column (3 → 161 → 1,740) is worth being honest about. Every sampled case is a
request-level `REQUEST_TIMEOUT` (10s) firing **mid-transaction** once the system is saturated:
the context cancellation surfaces as `pq: canceling statement due to user request` or
`sql: transaction has already been committed or rolled back`, neither of which the handler maps,
so the user sees 500 instead of the clean 408/429 they'd get if the same budget expired while
queueing. The legacy queue "hid" this by rejecting most of those requests earlier
(`queue_timeout`: 4,823); ZSET lets them reach the DB, where dying is uglier. Transactions roll
back cleanly (integrity checks above), but this reclassification is now the dominant saturation
failure mode — concrete, quantified input for **R-27 (unified error mapping)**: map
context-cancellation-shaped DB errors on the create path to 408.

Second honest note: reservation_flow p95 pinning at ~10s in runs 1 and 3 is the REQUEST_TIMEOUT
ceiling acting as the de-facto saturation limiter, not a latency measurement of healthy service.

---

## Experiment: Single-Activity Hot Row — COUNT(*) vs Counter WHERE at the HTTP Level (R-16 closure)

Date: 2026-07-10

### Objective

R-16 switched `CreateReservation`'s availability check from a cross-table
`COUNT(*)` subquery to the `ticket_stock` counter for **correctness** (Decision 27's EvalPlanQual
race), deferring the promised k6 before/after. This closes it: same HEAD binary vs a scratch
worktree binary with only the WHERE clause surgically reverted (1 file, +6/−1), so the comparison
isolates the SQL change from every other Phase 2 improvement.

### Setup

- Host binaries against the 5433 tmpfs test DB (the R-05/R-15 convention), fresh
  migrate + seed per run; ZSET queue in both binaries.
- Hot-row regime: one activity (100k stock) pre-populated with **15,000 concurrently-active
  reservations** in a single transaction that keeps `active_reservations` == row count (so the
  reconcile safety net has nothing to "fix") with `expires_at = now()+30m` (so the cleanup worker
  leaves them alone). Population size follows the R-19 lesson: the COUNT cost is a function of
  the *concurrently-active* population, which a default-TTL k6 run keeps near zero.
- Load: new `hotspot.js MODE=churn` — pre-registered users loop reserve→cancel on the one
  activity (bcrypt kept out of the measurement window; both statements hit the same stock row).

### Methodology trap (kept per house convention)

The first attempt ran `POOL=50` VUs against `W=8` admission and measured the **opposite** sign
(counter version slower). Two compounding artifacts: (a) with 42 of 50 VUs always waiting,
HTTP-level latency is dominated by WaitTurn's adaptive polling quantization, not by SQL; (b) the
runs were sequential after four heavy 1,333-VU runs on a fanless laptop — thermal/order effects
of the same magnitude as the signal. Fix: `POOL=8` == `W` (every VU admitted immediately; request
latency ≈ processing time) and **interleaved rounds** (head → old → head → old).

### Results (POOL=8, 60s per run, two interleaved rounds)

| binary | create avg | create p95 | create max | iterations/s |
|---|---|---|---|---|
| counter (HEAD) r1 | 11.05 ms | 16.52 ms | 77.8 ms | 480.6 |
| counter (HEAD) r2 | 10.73 ms | 16.20 ms | 63.4 ms | 494.1 |
| COUNT(*) r1 | 12.82 ms | 23.05 ms | 171.3 ms | 422.3 |
| COUNT(*) r2 | 13.02 ms | 20.21 ms | 261.1 ms | 416.4 |

Counter WHERE: **+14–19% reservation throughput, p95 −20–28%, and max tail 3–4× shorter**, stable
across rounds. Zero API errors and zero failed requests in all four runs; cancel (which never had
a COUNT) is flat ~12ms p95 in both binaries — the delta is the availability check itself.

### Interpretation — consistent with the earlier 575× microbench, not a contradiction

The per-request COUNT penalty here is ≈ +2 ms — far from the microbench's 51 ms — because the
cost is **O(N_active)** and the regimes differ: the microbench measured ~200,000 active rows
(heap fetches ≈ 200k); this run holds 15,000 (≈ 51 ms × 15/200 ≈ 3.8 ms theoretical, index-assisted
in practice). The k6-level numbers say: at a *moderate* hot-activity population the switch already
buys double-digit throughput; at microbench-scale populations the old query's per-request cost
alone would exceed this system's entire p95 budget. The switch's primary justification remains
the deterministic correctness fix (Decision 27); this experiment prices the performance side at
two population scales.

## Experiment: POST /v1/refresh Throughput, Latency, and DB Load (R-26)

### Objective

Decision 30 shipped without a k6 run (noted there as a known gap). Unlike R-15's status-cache
comparison, `/v1/refresh` is a brand-new endpoint — there is no prior build to compare against, so
this isn't a before/after. The question this answers instead: does the endpoint itself perform
acceptably under paced and burst load, and what does the 15-minute-access-TTL-driven refresh
traffic actually cost in DB reads/writes, so the "no k6 run for this decision" gap in Decision 30
can be closed with real numbers rather than left as an estimate.

### Environment

- Apple Silicon (darwin/arm64). API run as a host binary (`go build ./cmd/api`), not the
  already-running docker-compose `ticket-api` container — that container predates this session's
  code (no `/v1/refresh` route yet) and is wired to the persistent `ticketdb` on port 5432, which
  this measurement must not pollute with load-test users. The host binary instead points at
  `postgres-test` (tmpfs, 5433) on alternate ports (`SERVER_ADDR=:8090`, `METRICS_ADDR=:9091`) so it
  doesn't collide with the running container, and shares the existing local Redis (6379, unused by
  `/v1/refresh` itself — no queue or rate-limit path is on this route).
- Unlike R-15/R-16/R-18's `TRUNCATE`-and-reset methodology (this environment's destructive-DB-op
  guard rightly blocks an agent from running a raw `psql TRUNCATE` without asking first), this
  experiment reads `pg_stat_user_tables` before and after each run and reports the **delta**
  instead of resetting counters — methodologically equivalent, no destructive statement needed.
  Load-test rows are left in `postgres-test`; the next `make test-integration`/`make test-all` run's
  `truncateAll(t)` clears them as an ordinary side effect (same "no cleanup needed" precedent as the
  R-19 experiment above).
- `RATE_LIMIT_ENABLED=false` (so `setup()`'s serial registrations aren't throttled), `DB_MAX_OPEN_CONNS`
  left at its default (50) — deliberately not tuned for this run, since the pool's behavior under
  saturation is itself one of the things being observed.
- Load: k6 v1.6.1, `loadtest/refresh.js` (new script, mirrors `status-cache.js`'s two-profile shape).
  Each VU registers + logs in once in `setup()`, then repeatedly calls `/v1/refresh`, carrying the
  *rotated* token from each response into the next iteration (unlike `status-cache.js`'s reused,
  never-consumed JWT — a refresh token is consumed on every successful call, so the same token
  cannot be replayed across iterations without tripping reuse-detection).
  - **paced** — 100 VUs, 5m, `sleep(0.1)` (matches `status-cache.js`'s own scale/duration).
  - **burst** — 200 VUs, 30s, no think-time, driven to the throughput ceiling.

### Results — paced (100 VUs, 5m, sleep 0.1s)

| Metric | Value |
|---|---|
| Successful iterations | 278,539 (100.00% — 0 failures) |
| Throughput | 896.5 req/s |
| Latency avg / med | 7.44 / 5.42 ms |
| Latency p90 / p95 / p99 / max | 13.53 / 19.1 / 36.76 / 225.5 ms |
| `refresh_tokens` reads (`idx_scan`) | +859,572 (≈ 3.1/iteration — see Interpretation) |
| `refresh_tokens` writes (`n_tup_ins` + `n_tup_upd`) | +278,555 insert / +278,455 update (≈ 1 each per iteration, as expected: one rotated-in INSERT, one rotated-out UPDATE) |
| `users` reads (`seq_scan`, this run planned as Seq Scan — see Interpretation) | +557,110 (≈ 2.0/iteration) |
| `auth_refresh_rotation_total{result="rotated"}` | 278,539 (matches iteration count exactly) |

### Results — burst (200 VUs, 30s, no think-time)

| Metric | Value |
|---|---|
| Successful iterations | 109,826 (100.00% — 0 failures) |
| Throughput | 2,138.5 req/s |
| Latency avg / med | 54.66 / 42.16 ms |
| Latency p90 / p95 / p99 / max | 108.36 / 137.36 / 205.1 / 519.68 ms |
| `users` reads (`idx_scan` this time, not `seq_scan` — see Interpretation) | +218,674 (≈ 1.99/iteration) |
| `db_connections_waited_total` (delta) | +93,470 |
| `db_connections_open` / `db_connections_in_use` (point-in-time, during run) | 50 / 50 (pool fully saturated) |

### Interpretation

1. **The endpoint itself is cheap and reliable at both scales — 0 failures across 388,365 total
   refresh calls.** Paced latency (p99 = 36.76 ms) is in the same ballpark as R-15's `GetMe`
   paced p99 (26.6 ms after caching) despite `/refresh` doing strictly more work (a 3-statement
   read-modify-write transaction vs. two read-only queries) — the rotation's self-contained
   conditional UPDATE (Decision 30) evidently isn't a meaningful tax at this scale.
2. **`refresh_tokens` itself shows ≈3.1 index touches per iteration (859,572/278,539), not the ≈2
   a naive count of "one UPDATE by `token_hash`, one INSERT with a unique check on `token_hash`"
   would predict — held with less confidence than point 3 below, not run down to a specific cause.**
   The table carries five indexes (PK `id`, unique `token_hash`, plus `user_id`, the partial
   `idx_refresh_tokens_active_by_user` on `user_id WHERE revoked_at IS NULL AND used_at IS NULL`, and
   `family_id`); the partial index's predicate references `used_at`, so Statement 1's `UPDATE ...
   SET used_at = now()` plausibly can't take Postgres's HOT (heap-only-tuple) update path — flipping
   a row out of a partial index's predicate requires touching that index, not just the heap. Plausible,
   not confirmed with `EXPLAIN (ANALYZE, BUFFERS)` on the actual statements; reported as an honest
   "the ratio is a bit higher than the simplest model, here's a candidate reason" rather than a
   proven mechanism.
3. **Users-table reads run at ≈2/iteration, not 1 — a real, explainable structural cost, not a bug.**
   `RotateToken` issues exactly one explicit `SELECT status, email, role FROM users WHERE id=$1`
   per success. The second read is the implicit foreign-key existence check Postgres performs when
   `refresh_tokens.user_id REFERENCES users(id)` is validated on the rotated-in `INSERT` — every
   refresh's replacement row re-verifies its own FK, which costs a second, separate lookup into
   `users`. This ratio held almost exactly at 2.0 in *both* runs (557,110/278,539 ≈ 2.00 paced;
   218,674/109,826 ≈ 1.99 burst) despite the two runs using different physical access paths (see
   next point), which is itself evidence this is a structural per-call cost, not an artifact of one
   query plan.
4. **The paced run planned the `users` lookup as a Seq Scan; the burst run (on a larger, by-then
   ~300-row table) planned it as an Index Scan — inferred from the counters, not confirmed with
   `EXPLAIN ANALYZE` at each point in time, so held with the same confidence as an inference, not a
   proven fact.** Consistent with the R-15 experiment's own note that Postgres plans this table as a
   Seq Scan at ~100 rows; plausibly autovacuum/auto-analyze updated the table's row-count estimate
   between the two runs (100 paced-only users, then +200 more from burst's own `setup()`) and
   crossed the planner's cost-model threshold. Either way, the *ratio* (≈2 reads/iteration) is the
   load-bearing number, not which physical path Postgres chose to get there.
5. **The DB connection pool (`DB_MAX_OPEN_CONNS=50`, default, untuned for this run) is the binding
   constraint under burst, exactly as R-18 found for the reservation path — but it degrades into
   wait, not failure.** 93,470 wait events against a 50-connection pool during a 200-VU burst, and
   0 failed requests: every request that had to wait for a connection got one and completed
   successfully, just at higher latency (burst p99 205 ms vs. paced p99 37 ms). This is the pool
   doing exactly its job — bounding concurrency without shedding load — not a defect.
6. **The "no k6 run for this decision" gap (Decision 30) is closed, and its "~4x more `/refresh`
   traffic" framing was arithmetically wrong, corrected there:** 24h/15m = 96, not 4 — see the
   correction in Decision 30's Trade-offs.

### Conclusion

`/v1/refresh` handles both realistic (100 VUs, think-time) and saturating (200 VUs, no think-time)
load with 100% success and latency comparable to this codebase's other lightweight auth-adjacent
endpoints. The per-call DB cost is small and well-understood (3 statements, 2 of which touch
`users` — one explicit, one an implicit FK check on insert); the only real pressure point observed
is DB-connection-pool saturation under burst, which degrades gracefully (added latency, not
failures) and is the same, already-known bottleneck class R-18 identified for the reservation path,
not something new this feature introduced. No before/after comparison is possible here (no prior
`/refresh` existed to compare against) — this experiment stands as the first real measurement of a
brand-new endpoint, not a regression check.

## Experiment: Sellout at Scale — 3,000-Way Simultaneous Burst and a 30,000-Arrival Spike (2026-07-14)

### Objective

Two questions the earlier 400-user sellout run (Run 4 above) leaves open:

1. **Closed model, genuinely concurrent**: with every user *simultaneously* parked in the
   admission queue (not 100 VUs multiplexing 400 users), does "sold == stock exactly, everyone
   else gets a clean answer" still hold at 3,000 concurrent connections?
2. **Open model, oversubscribed 30×**: when arrivals keep coming at a fixed rate regardless of
   how the system responds — the honest shape of a sale opening — does backpressure keep every
   answer fast and definitive under *unchanged production queue settings*?

### Setup

- Single api replica (docker compose), Apple M3 / 16 GB, k6 v1.6.1 on the same host — same
  same-machine caveat as every experiment in this file: generator and SUT share CPU.
- `RATE_LIMIT_ENABLED=false` (single-IP load generation, per loadtest convention).
- **`RESERVATION_TTL=15m`** for both runs (default 30s): reserve-and-hold semantics require the
  hold to outlive the measurement window, otherwise early reservations expire mid-run and
  returned stock makes `201 > stock` — a churn test, not a sellout test. Real ticketing holds
  are minutes, not 30s; the dev default is short purely for local convenience. Compose
  passthrough for `RESERVATION_TTL`/`REQUEST_TIMEOUT` was added for this (same gap-shape R-18
  fixed for `DB_MAX_*` and R-28 for `RATE_LIMIT_*`).
- **Pre-minted tokens** (new `TOKENS_FILE` support in hotspot.js + a scratch bulk seeder): users
  are bulk-inserted with one shared bcrypt hash and handed locally-signed HS256 tokens
  (30,000 users + tokens in 509 ms). Rationale: 30k in-band register+login calls are ~75 min of
  bcrypt that would blow both `setupTimeout` and the 15m JWT window, and a real sale's crowd is
  logged in *before* the gate opens — login cost does not belong in this measurement window.
  Tokens live in a k6 `SharedArray` (one copy; returning them from `setup()` would be
  re-serialized into every VU).
- `VUS` override added to hotspot.js sellout mode: `VUS=POOL` makes the burst genuinely
  POOL-way concurrent (the historical `min(POOL, 100)` cap multiplexed users over 100
  connections — fine for outcome-counting, wrong for a "N simultaneous connections" claim).

### Run 1 — sellout, 3,000 simultaneous users, 1,000 tickets (closed model)

Config: `QUEUE_SIZE=4000` (capacity sized to hold the whole burst), `REQUEST_TIMEOUT=45s`
(projected drain ≈ 20–40 s at W=8 with deep-queue poll cadence; 10s would 408 the honest tail).

| Outcome | Count |
|---|---|
| 201 Created | **1,000** (== stock, exactly) |
| 409 sold out | **2,000** (everyone else) |
| 408 / 429 / 5xx / status-0 (hung) | **0 / 0 / 0 / 0** |

3,000/3,000 iterations completed in **39.2 s** wall. Buyers: median 6.28 s, p95 12.27 s
(dominated by queue wait — 3,000 people through a W=8 gate). Everyone (incl. sold-out): median
19.83 s, p95 36.92 s, max 38.9 s < 45 s timeout — the *last* person in a 3,000-deep queue still
got a definitive answer. SQL afterwards: `active_reservations` counter = 1,000 = SUM of active
reservation rows; whole-DB invariant violations = 0.

Observed drain ≈ 76 admissions/s — gated by the deep-queue poll cadence (rank-based adaptive
interval, ~100 ms near the front), not by DB work. Consistent with W(8) / 0.1 s ≈ 80/s.

### Run 2 — spike, 30,000 arrivals at 400/s over 75 s, 1,000 tickets (open model)

Config: **production queue settings untouched** — `QUEUE_SIZE=1000`, `REQUEST_TIMEOUT=10s`,
W=8. 30,000 distinct pre-logged-in users, `constant-arrival-rate` (arrivals do not slow down
when responses do), 2,500 pre-allocated VUs.

| Outcome | Count |
|---|---|
| 201 Created | **1,000** (== stock, exactly) |
| 409 sold out | **29,001** |
| 408 / 429 / 5xx / status-0 / dropped iterations | **0 / 0 / 0 / 0 / 0** |

30,001 arrivals (400/s × 75 s + rounding), all answered; sustained **389 answered req/s**.
Buyers: median **1.61 ms**, p95 3.82 ms. Rejected: median 2.0 s, **max 2.13 s** — one
deep-queue poll cycle: enqueue → first poll misses → 2 s sleep → admitted → definitive 409.
In-flight (≈ queue depth) peaked at **808**, under the 1,000 cap — hence zero 429 even at 30×
oversubscription. SQL: counter = rows = 1,000, zero invariant violations; both queue ZSETs
drained to ZCARD 0 after the run.

Why Run 2's admissions (~400/s) outpace Run 1's (~76/s): in the open model the queue stays
shallow (~hundreds), so most pollers sit near the front on fast poll intervals; in the closed
model all 3,000 wait from t=0 and the back of the queue polls at the slow cadence. Same code,
different queue-depth regime — poll cadence, not DB capacity, is the admission throughput knob
in both.

### Caveats (honesty notes)

1. Same-host load generation, as always in this file — absolute latencies are optimistic for
   buyers (no real network), pessimistic under CPU contention; the *counting* claims
   (201 == stock, zero 5xx, zero hangs) are unaffected.
2. Run 2's peak depth (808) is ~80% of `QUEUE_SIZE`. At a higher arrival rate (~500–600/s) or
   slower drain, 429s would appear — by design. "Zero 429 at 400/s" is a measured point, not a
   promise.
3. `409` here means the sold-out branch of the conditional UPDATE (plus post-admission
   diagnosis); with all-distinct users the duplicate/limit 409 branches cannot fire, so the
   bucket is unambiguous.
4. Tokens were minted with the server's own `JWT_SECRET` and standard claims (2 h exp) — the
   auth path exercised per request (HS256 verify + `RequireActive` DB/status check) is the
   production one; only the *issuance* was offloaded.

## Experiment: Cleanup Reclaim Throughput vs. Reservation Creation Rate

Date: 2026-07-27

### Objective

`CleanupService`'s capacity was only ever stated as arithmetic:
`maxBatchesPerTick(10) × CLEANUP_BATCH_SIZE(100)` per `CLEANUP_INTERVAL(5s)` = **200 rows/sec per
pod**. Nobody had measured it, and the arithmetic assumes a batch costs nothing.

Two things make that worth checking. A batch is one transaction doing a `FOR UPDATE SKIP LOCKED`
scan, a data-modifying CTE across `reservations` and `orders`, and a stock decrement per tier —
if it costs more than 400 ms then `CLEANUP_RUN_TIMEOUT(4s)` binds before the batch count does and
the real ceiling is *lower* than quoted. And `maxBatchesPerTick` is hardcoded
(`cleanup_service.go:44`) — the only cleanup parameter that is not configurable — so whatever the
gap is between the two limits, nothing can use it.

This matters because reclaim is the *only* path back for a silently abandoned reservation.
Cancelling releases stock synchronously, but a bot or a closed browser tab does not cancel, and
in a ticket rush that is the common case, not the exception. If reclaim runs slower than
creation, `active_reservations` stays above reality and the tier reports sold out while seats are
actually free.

### Setup

- Test Postgres on 5433 (tmpfs), the usual convention.
- Backlog seeded in bulk: N users and N already-lapsed `active` reservations on one tier, with
  `ticket_stock.active_reservations` set to match so the per-tier decrement lands on a consistent
  counter. One user per reservation because `idx_reservations_user_tier_active` permits a single
  active reservation per (user, tier).
- Two independent measurements:
  1. `BenchmarkExpireReservationsBatch` (`internal/repository`) — one batch of 100, averaged over
     draining a whole backlog. Backlog is `100 × b.N`, so `-benchtime=Nx` selects its size.
  2. `TestCleanupServiceRealDB_TickThroughput` (`internal/service`) — one real `runOnce()` against
     a 5,000-row backlog, i.e. the whole tick including its loop and break conditions.

### Results — per-batch cost does not degrade with backlog

| Backlog | ns/op | ms per 100-row batch |
|---|---|---|
| 5,000 | 38,238,147 | 38.2 |
| 20,000 | 38,026,417 | 38.0 |
| 50,000 | 37,811,486 | 37.8 |

Flat across a 10× range, and marginally *faster* at the largest size — noise, not a trend. This is
`idx_reservations_active_expires_at` (partial, `WHERE status='active'`) doing its job: the scan
reads ~100 index entries regardless of how many rows are behind them. Worth stating because the
R-19 experiment established the opposite for `COUNT(*)`-shaped queries, whose cost *is* a function
of the active population — the difference is `LIMIT 100` on an ordered index.

### Results — one real tick

```
tick reclaimed 1000 rows in 381ms
  per-row cost      : 381µs
  duty cycle        : 7.6% of the 5s tick interval
  run-timeout budget: 9.5% of 4s used
  sustained rate    : 200 rows/sec per pod (1000 rows every 5s)
  rows the run-timeout would allow: 10493 (10.5x the hardcoded batch cap)
```

### Interpretation

**The quoted 200 rows/sec/pod is correct**, and `maxBatchesPerTick` — not the run timeout — is what
sets it. 10 batches × 38 ms = 381 ms, which is **9.5% of the 4-second budget the tick already
grants itself**. The worker stops because a constant says 10, having spent a fifteenth of its own
deadline; the other 90% is unreachable.

**Against the creation rate that gap matters.** The hot-row experiment above measured reservation
creation topping out at ~480/s (the `W=8` admission ceiling). Under heavy silent abandonment:

| Pods | Reclaim | vs. ~480/s creation |
|---|---|---|
| 1 | 200/s | falls behind by 280/s |
| 2 | 400/s | falls behind by 80/s |
| 3 | 600/s | keeps up |

At 2 pods — the configured `minReplicas` — a fully-abandoning rush accumulates roughly 80 stale
rows per second. Each one is a seat that reads as sold while nobody holds it, and the backlog only
drains once creation slows.

**Raising the cap is close to free**, which is the part the arithmetic hid. `runOnce` breaks out of
its loop as soon as a batch returns fewer rows than `batchSize`, so in steady state — no backlog —
a higher cap changes nothing at all; it costs extra work only in exactly the situation that needs
it. At the measured 38 ms/batch, 50 batches would take ~1.9 s (48% of the run timeout, leaving
real margin on slower hardware) and reclaim **1,000 rows/sec per pod** — comfortably above the
creation ceiling even on a single pod.

### Honest caveats

1. **Single-tier backlog.** All seeded rows share one tier, so each batch performs one stock
   decrement. A backlog spread over many tiers does one `UPDATE ticket_stock` per tier per batch,
   which would raise per-batch cost. The measured figure is therefore a best case for that
   dimension.
2. **No concurrent live traffic.** The batch takes the tier's stock row lock, contending with live
   `CreateReservation`. Measured in isolation, so a real rush would be somewhat slower — though
   `SKIP LOCKED` means the *scan* never blocks.
3. **Local hardware, not the deployment target.** The absolute milliseconds are machine-specific.
   The ratio that carries the conclusion — 9.5% of the run-timeout budget — is not, since both
   numbers move together.
4. **`maxBatchesPerTick` is left unchanged by this experiment.** Measuring it is not the same as
   deciding what it should be; changing a default that governs database load under pressure is the
   owner's call, and this section exists so that call can be made against numbers.
