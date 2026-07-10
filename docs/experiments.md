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
