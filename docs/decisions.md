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

---

## Decision 3: Introduce Queue as a System Boundary

### Problem

Even with optimistic locking, the database remains the final choke point
under high concurrency. Sudden traffic spikes can cause unpredictable
latency and degraded user experience.

### Decision

Introduce a queue in front of order creation to regulate request flow.
Only a limited number of requests are allowed to proceed to inventory
deduction at any given time.

### Rationale

- Protect the database from sudden traffic spikes
- Provide predictable user experience (explicit waiting)
- Enable backpressure and traffic shaping at the system level

### Trade-off

- Increased system complexity
- Additional latency for queued users
- Requires state management for queue positions

---

## Decision 4: Introduce In-Memory Queue Gate

### Problem

Even with optimistic locking, high concurrency causes unpredictable
latency and excessive pressure on the database.

### Decision

Introduce a minimal in-memory queue gate that limits the number of
concurrent requests allowed to enter the order creation flow.

### Rationale

- Protect the database from sudden traffic spikes
- Reduce tail latency by limiting contention
- Keep implementation minimal to validate architectural value

### Trade-off

- Queue state is lost on process restart
- No fairness guarantees beyond basic FIFO
- Single-node only

---

## Decision 5: Abstract Queue Behind Interface

### Problem

The initial in-memory queue implementation is tightly coupled to the
application, making it difficult to evolve toward Redis or message queues.

### Decision

Introduce a minimal queue interface (`Gate`) that abstracts the queue
behavior. The application depends only on the interface, not the concrete
implementation.

### Rationale

- Enables future replacement with Redis / Kafka without touching business logic
- Keeps current implementation simple
- Establishes clear system boundary

### Trade-off

- Slight increase in abstraction complexity
- Interface may need evolution as queue semantics grow

---

## Decision 6: Database Constraint as Final Safety Net

### Problem

Application-level safeguards (locking, queue, optimistic concurrency)
can be bypassed or broken due to bugs, refactors, or unexpected execution paths.

### Decision

Add a database-level CHECK constraint to ensure that
`remaining_tickets` never becomes negative.

### Rationale

- Enforce business invariant at the lowest possible layer
- Fail fast and loudly if application logic is violated
- Provide a final line of defense against overselling

### Trade-off

- Constraint violations surface as database errors
- Requires proper error handling and observability

---

## Decision 7: Map Expected Failures to Business Responses

Constraint violations and optimistic update failures are expected outcomes
under high concurrency and should be treated as business results rather than
system errors.

The application explicitly maps these cases to appropriate HTTP status codes
(e.g. 409, 429), reserving 500-level responses for true system failures.

---

## Decision 8: Bounded Retry for Contention Failures

### Problem

Under optimistic concurrency and queue gating, some valid purchase
opportunities are lost due to transient contention.

### Decision

Introduce a bounded server-side retry mechanism for retryable failures
(e.g. optimistic update conflicts), with limited attempts and delay.

### Rationale

- Improve ticket utilization without sacrificing system stability
- Avoid infinite retry loops and thundering herd problems
- Keep retry logic close to business rules

### Trade-off

- Slightly increased latency for retried requests
- Requires careful classification of retryable errors

---

## Decision 9: Retry Inside Queue Gate Reduces Completion Rate

### Context

After introducing a queue gate to limit concurrent access to the database,
a bounded retry mechanism was added to improve ticket utilization under
optimistic concurrency control.

### Observation

Under high concurrency, enabling retries inside the queue gate resulted in
unstable and often lower ticket completion rates. In some cases, fewer tickets
were sold compared to a configuration without retries.

### Root Cause

Retries were executed while holding a queue gate slot. Requests that failed
due to optimistic contention remained inside the gate during retry delays,
effectively blocking new requests from entering.

As a result:
- Failed requests occupied limited gate capacity for extended periods
- New requests were rejected before having a chance to compete
- Remaining inventory could not be fully utilized despite availability

### Decision

Retries are not used to compete for scarce shared resources while holding
queue capacity. Retrying contention failures inside the gate is explicitly
avoided.

Retry mechanisms are reserved for transient system failures and are executed
outside of critical sections.

### Implication

Improving ticket completion rate under high contention requires explicit
reservation semantics rather than retries. Queue gating and retry serve
different purposes and must not be conflated.

---

## Decision 10: Introduce FIFO Queue for Fair Admission

### Problem

The existing concurrency gate limits simultaneous access to the database but
does not provide ordering or fairness guarantees. Under high contention, earlier
requests may repeatedly lose to later ones, resulting in unpredictable outcomes
and poor user experience.

Retry-based approaches were evaluated but found insufficient to provide fairness
or deterministic progress.

### Decision

Introduce a FIFO (First-In-First-Out) in-memory queue to explicitly order
requests before attempting inventory allocation.

Only the request at the head of the queue is allowed to proceed to the purchase
attempt, ensuring fair admission based on arrival order.

### Rationale

- Fairness requires explicit ordering, which cannot be achieved through retries
  or concurrency limits alone.
- A FIFO queue provides deterministic progress guarantees: every enqueued request
  will eventually be served or explicitly rejected.
- An in-memory implementation allows focusing on allocation semantics without
  introducing distributed system complexity.

### Trade-offs

- Queue state is lost on process restart.
- The queue is currently unbounded and relies on external admission control
  to prevent resource exhaustion.
- Fairness guarantees are limited to a single process and do not extend across
  multiple nodes.

### Future Considerations

In production scenarios, the FIFO queue must be combined with explicit admission
control (bounded queue or rate limiting) and potentially externalized to a shared
store (e.g., Redis) to support multi-node deployments.

---

## Decision 11: Bound FIFO Queue with Explicit Admission Control

### Context

After introducing an in-memory FIFO queue to provide fair admission under
high contention, the queue is initially implemented as unbounded to validate
ordering and allocation semantics.

However, an unbounded queue is not suitable for production environments due
to resource exhaustion risks and unbounded waiting times.

### Problem

An unbounded FIFO queue allows all incoming requests to enqueue, which can
lead to excessive memory usage, long wait times, and client timeouts under
traffic spikes or abusive patterns.

Fairness alone is insufficient if the system cannot protect itself from
overload.

### Decision

Introduce an explicit upper bound on the FIFO queue size and reject new
requests once the queue reaches capacity.

Requests rejected due to a full queue are immediately failed rather than
displacing or reordering existing queued requests.

### Rationale

- Bounding the queue protects system resources and prevents memory exhaustion.
- Rejecting new requests preserves fairness guarantees for already queued
  requests.
- Explicit admission control separates system protection concerns from
  allocation semantics.
- This aligns the queue behavior with production-grade traffic management
  practices.

### Trade-offs

- Some requests will be rejected even though inventory may still be available.
- Clients may need to retry or surface back-pressure to users.
- Queue capacity selection requires tuning based on traffic patterns and
  latency targets.

### Outcome

The system achieves a balance between fairness and stability by combining
FIFO ordering with bounded admission control, clearly separating resource
protection from allocation guarantees.

---

## Decision 12: Make FIFO Queue Context-Aware to Prevent Dead Tokens

### Context

After introducing a FIFO queue to provide fair admission and bounding it with
explicit admission control, the queue relies on blocking waits to preserve
ordering.

However, the queue operates within an HTTP request lifecycle, where clients
may disconnect, timeout, or abandon requests at any time.

### Problem

A blocking FIFO queue assumes that every enqueued request will eventually
complete its critical section and explicitly leave the queue.

In practice, HTTP clients may disconnect before their turn is reached. If such
a request remains at the head of the queue, it permanently blocks all subsequent
requests, resulting in a head-of-line deadlock.

The queue has no intrinsic way to detect abandoned requests without external
signals.

### Decision

Make the FIFO queue context-aware by associating each queue entry with the
request context.

If the request context is canceled (e.g., client disconnects or times out),
the corresponding queue token is automatically removed, allowing the next
request to proceed.

### Rationale

- HTTP request lifecycles are inherently unreliable and cannot be assumed to
  complete normally.
- Context cancellation provides a standard, explicit signal for request
  abandonment in Go.
- Integrating context awareness into the queue prevents head-of-line blocking
  without introducing time-based heuristics or retry logic.
- This preserves fairness guarantees while ensuring liveness of the queue.

### Trade-offs

- Queue logic becomes more complex due to the need to handle asynchronous
  cancellation.
- Removal of a token from the middle of the queue slightly weakens strict FIFO
  guarantees, but only in cases where the request has already been abandoned.
- Context cancellation does not address long-running or stalled handlers that
  remain active but unresponsive.

### Outcome

The queue guarantees progress even under client disconnects or timeouts,
preventing dead tokens from permanently blocking the system while maintaining
fair admission semantics for active requests.

---

## Decision 13: Introduce Queue-Level Abandon Timeout

### Context

The FIFO queue is context-aware and removes entries when a client disconnects
or explicitly cancels the request.

However, requests may remain active while waiting in the queue for an
unacceptably long duration due to high contention or slow processing ahead
in the queue.

### Problem

A request that remains connected but waits excessively long in the queue
provides no meaningful value to the user and consumes system resources.

Relying solely on client-side timeouts or retries couples queue liveness to
external behavior and leads to unpredictable load patterns.

### Decision

Introduce a queue-level abandon timeout that limits the maximum time a request
is allowed to wait in the queue.

If a request does not reach the head of the queue within the configured timeout,
it is automatically removed and failed.

### Rationale

- Waiting indefinitely in a queue does not improve user experience.
- Queue-level timeout provides an explicit upper bound on waiting time,
  independent of client behavior.
- Abandoning stale requests preserves queue liveness and protects system
  capacity under sustained contention.
- This keeps retry behavior outside of the queue, avoiding retry-based
  fairness issues.

### Trade-offs

- Some requests may be abandoned even though inventory is still available.
- Timeout values require tuning based on expected load and SLA targets.
- Removing queued requests weakens strict FIFO ordering, but only for requests
  that exceed acceptable waiting time.

### Outcome

The queue maintains forward progress and bounded waiting time, ensuring that
active requests are either served promptly or explicitly abandoned rather than
waiting indefinitely.

---

## Decision 14: Finalize Transactional Confirm Flow

### Context

The system initially implemented ticket purchasing as a single-step flow where
queue admission, inventory deduction, and order creation were tightly coupled.

As the system evolved to include queue-based admission control and reservation
leases, the confirm stage became the critical point where inventory correctness
must be strictly guaranteed under high concurrency.

The confirm flow is the only place where tickets are actually consumed and
therefore must be robust against race conditions, retries, and partial failures.

### Problem

The original purchase flow mixed multiple responsibilities into a single
request:

- Admission control (queue)
- Inventory mutation
- Order creation

This coupling made it difficult to:

- Reason about inventory correctness under concurrent access
- Guarantee idempotency when clients retried requests
- Ensure that failed confirmations left no partial or inconsistent state
- Clearly separate “intent to purchase” from “purchase confirmed”

Without a well-defined confirm boundary, correctness relied on implicit behavior
and was hard to validate independently.

### Original Flow

Client
→ POST /orders
→ Queue admission
→ Deduct inventory
→ Create order

Characteristics of the original flow:

- Inventory was deducted during the initial request.
- Admission, mutation, and persistence occurred in a single step.
- Failures during the request could partially affect inventory.
- Correctness under concurrency was difficult to validate explicitly.

### Decision

Split the purchase process into two explicit phases:

1. A **reservation phase** that grants a temporary lease without mutating
   inventory.
2. A **confirm phase** that atomically consumes inventory and creates an order.

All inventory deduction and order creation are moved into the confirm phase and
executed within a single database transaction.

The confirm flow becomes the only point where inventory is mutated.

### New Flow

Client
→ POST /orders
→ Queue admission
→ Create reservation (lease, no inventory change)

Client
→ POST /reservations/{id}/confirm
→ Begin transaction
→ Validate reservation (active, not expired)
→ Deduct inventory (remaining_tickets > 0)
→ Create order (idempotent)
→ Commit

Characteristics of the new flow:

- Inventory is mutated exactly once and only during confirmation.
- Reservation confirmation is transactional and idempotent.
- Concurrent confirmations are serialized at the inventory row level.
- Failed confirmations leave no residual state.

### Rationale

Separating reservation and confirmation clarifies system semantics and isolates
inventory mutation into a single, well-defined boundary.

This design allows:

- Explicit validation of correctness under concurrent confirmation.
- Safe retries without risk of double deduction.
- Clear reasoning about system behavior during failures or timeouts.
- Independent evolution of admission control and inventory logic.

The confirm flow now mirrors established reservation-based ticketing systems.

### Trade-offs

- Requires an additional client interaction to confirm a reservation.
- Reservations may expire unused, temporarily reducing apparent availability.
- Slightly increased implementation complexity due to a multi-phase flow.

### Outcome

The confirm flow is now the single authoritative point where tickets are
consumed.

Correctness under concurrency has been explicitly validated:

- Inventory never drops below zero.
- Orders are created at most once per reservation.
- Expired or invalid reservations are rejected consistently.
- Failed confirmations do not leave partial or inconsistent data.

This establishes a stable foundation for future extensions such as reservation
cleanup, lease renewal, or heartbeat-based reservation management.

---

## Decision 15: Introduce Reservation Lifecycle Cleanup (No Inventory Mutation)

### Context

Reservations represent temporary purchase intent and expire after a defined
lease period.

In the current architecture, inventory is consumed only during confirmation.
Expired reservations do not affect inventory and therefore require no
compensation logic.

However, expired reservations remain in an "active" state unless explicitly
updated, leading to semantic inconsistency and potential long-term table growth.

### Problem

Without cleanup:

- Expired reservations remain marked as "active"
- Lifecycle state becomes misleading
- The reservations table grows indefinitely
- Future lifecycle extensions (seat-hold, hybrid models) become unsafe

Although inventory correctness is not impacted, lifecycle correctness is.

### Decision

Introduce a background cleanup process that:

- Periodically scans for reservations where:
  - status = 'active'
  - expires_at < now()
- Updates their status to 'expired'
- Does not modify inventory

Cleanup is lifecycle-only and does not interact with activities.

### Rationale

Inventory is deducted only during confirmation.
Expired reservations never consumed inventory and therefore require no
inventory compensation.

Separating lifecycle cleanup from inventory mutation preserves a clean
invariant:

remaining_tickets = total - confirmed_orders

This keeps cleanup simple, idempotent, and safe.

### Trade-offs

- Requires background worker management
- Expired reservations remain stored (soft delete model)
- Cleanup interval tuning may affect table churn rate

### Outcome

Reservation lifecycle is now explicit and complete.

Expired reservations transition from "active" to "expired" without impacting
inventory.

This prepares the system for future hybrid models while preserving current
correctness guarantees.

---

## Decision 16: Replace COUNT-Based Availability with Activity Counter (active_reservations)

### Context

CreateReservation needs to validate remaining inventory under concurrency.

The current design computes remaining tickets by counting active reservations
per activity inside the request transaction.

This requires running an aggregate COUNT over `reservations` for every request.

### Problem

The COUNT-based availability check has undesirable properties in a ticketing system:

- It scales with the number of active reservations for a hot activity:
  - Availability computation is O(N_active) per request.
- It repeatedly touches the `reservations` index/heap during peak traffic,
  turning `reservations` into a hotspot.
- Under write-heavy workloads, index-only scans may degrade and require heap
  visibility checks, increasing tail latency unpredictably.
- While composite indexes reduce cost, they do not change the core scaling
  behavior (COUNT must still process all matching rows).

### Options Considered

1) Keep COUNT + composite index (activity_id, status)
- Pros:
  - No derived state
  - Simple correctness story (compute from source of truth)
- Cons:
  - O(N_active) per request remains
  - Reservations table/index hotspot under peak traffic
  - Tail latency can become unstable as active volume grows

2) Maintain an activity-level counter: activities.active_reservations
- Pros:
  - Availability becomes O(1) (single-row read/update)
  - Removes reservations scan from hot path
  - Predictable performance under high concurrency
- Cons:
  - Introduces derived state that must remain consistent
  - Requires strict transactional updates to prevent counter drift

### Decision

Adopt option (2): introduce `activities.active_reservations` as a counter and
replace COUNT-based availability with counter-based availability.

Implementation requirements:

- Schema:
  - Add `activities.active_reservations INT NOT NULL DEFAULT 0`
  - Add CHECK constraints to protect invariants:
    - active_reservations >= 0
    - confirmed_tickets <= total_tickets
    - active_reservations + confirmed_tickets <= total_tickets

- Transactional invariants:
  - CreateReservation:
    - atomically increment active_reservations only if remaining > 0
    - insert reservation as `active` within the same transaction
  - ConfirmReservation:
    - transition reservation `active -> confirmed` only if not expired
    - decrement active_reservations and increment confirmed_tickets in the same transaction
  - ExpireReservation (cleanup worker):
    - transition reservation `active -> expired` when expired
    - decrement active_reservations in the same transaction
  - All transitions must be idempotent:
    - only mutate counters when status transitions succeed

### Rationale

Ticketing traffic is bursty and often concentrates on a small number of hot activities.
An O(N_active) aggregate in the request hot path is a poor fit for this workload.

Counter-based availability provides bounded, predictable per-request work and
removes `reservations` table scanning from peak traffic paths.

### Trade-offs

- Counter drift risk if any lifecycle transition bypasses the transactional rules.
  Mitigations:
  - enforce state transitions via conditional UPDATEs
  - enforce invariants via CHECK constraints
  - optionally add periodic reconciliation/audit tooling for observability

### Outcome

Availability computation is shifted from runtime aggregation to a maintained counter.

The hot path no longer depends on scanning `reservations` for every request,
improving scalability headroom and reducing tail-latency risk during peak demand.

(Performance impact will be validated via experiments in the experiments folder.)

---

## Decision 17: Batch Expiration Cleanup with SKIP LOCKED and Counter Maintenance

### Context

The reservation lifecycle includes an expiration path:
active reservations become expired once `expires_at <= now()`.

With `activities.active_reservations` introduced as a counter, expiration is no longer
lifecycle-only; it must also decrement the counter when an `active -> expired`
transition occurs.

The cleanup process runs periodically and may eventually run with multiple workers
or multiple service instances.

### Problem

The original cleanup approach is typically:

1) SELECT a batch of expired reservation IDs
2) For each ID:
   - start a transaction
   - update reservation to expired
   - decrement `activities.active_reservations`
   - commit

This causes:

- High transaction overhead: O(N) transactions for N expired rows
- High round-trip overhead: many small queries instead of few larger ones
- Poor scalability under backlog: cleanup falls behind when expired volume spikes
- Multi-worker duplication risk:
  - multiple instances can select the same IDs and perform redundant work
- Increased DB contention (locks, WAL/commit cost, buffer churn)

### Options Considered

1) Per-row expiration (single-row transactions)
- Pros:
  - Simple code
  - Easy to reason about per reservation
- Cons:
  - Too many transactions and round trips
  - Low throughput during backlog
  - Multi-worker duplication without additional coordination

2) Batch expiration in a single transaction using row locking
- Use one batch transaction per tick (or per loop)
- Select expired rows with `FOR UPDATE SKIP LOCKED`
- Update their status in bulk
- Decrement `active_reservations` per activity in the same transaction
- Pros:
  - Orders of magnitude fewer commits/round trips
  - Multi-worker safe without extra coordination
  - Counter updates remain atomic with state transitions
- Cons:
  - Requires careful SQL/transaction design
  - Larger transactions can increase lock hold time if batch is oversized
  - Introduces “batch tuning” requirement (batch size / loop cap)

### Decision

Adopt batch cleanup:

- Replace per-row expiration with a batch method:
  - pick expired active rows ordered by `expires_at`
  - `FOR UPDATE SKIP LOCKED` to partition work across workers/instances
  - bulk update `status='expired'`
  - decrement `activities.active_reservations` grouped by activity_id
- Enforce idempotency by updating only rows where:
  - `status='active' AND expires_at <= now()`
- Treat counter mismatches (drift) as an error to surface bugs early.

Batch tuning:

- Start with `batchSize = 1000` and cap batches per tick to avoid long-running ticks.
- Adjust using throughput vs tail-latency experiments.

### Rationale

Bulk processing amortizes fixed DB costs:

- Begin/Commit overhead
- network round trips
- statement execution overhead

`SKIP LOCKED` provides a proven multi-worker pattern for background queues:
workers do not block each other and do not duplicate work.

Bundling reservation status updates and counter decrements in the same transaction
preserves invariants and prevents counter drift from partial completion.

### Trade-offs

- Larger transactions can increase WAL bursts and lock holding time.
  Mitigation:
  - keep batch size moderate
  - limit batches per tick
  - add partial index on `(expires_at) WHERE status='active'` to reduce scan cost

- Drift can be triggered by manual inserts/updates bypassing counter logic.
  Mitigation:
  - provide a reconciliation tool/job for development/ops usage
  - avoid manual inserts in tests unless followed by counter backfill

### Outcome

Cleanup throughput increases dramatically under backlog,
multi-worker execution becomes safe by default,
and counter correctness remains coupled to lifecycle transitions atomically.

## Decision 18: Counter Drift Recovery in CleanupService

### Context

`activities.active_reservations` is a derived counter maintained through strict transactional
discipline across three lifecycle paths: CreateReservation, ConfirmReservation, and
ExpireReservationsBatch.

`ExpireReservationsBatch` detects drift by using a conditional decrement:

```sql
UPDATE activities
SET active_reservations = active_reservations - $2
WHERE id = $1
  AND active_reservations >= $2
```

When the counter is lower than the number of reservations being expired (0 rows affected),
it returns `ErrActiveReservationsDrift` to surface bugs early.

### Problem

With the original fail-fast strategy, a single drift event permanently halts the cleanup service
for that tick — and every subsequent tick — until the process is restarted and/or the counter is
manually corrected.

Drift from a one-time operational cause (manual DB update, a migration side-effect, or a future
code path that bypasses counter logic) leaves all expired reservations in `active` status
indefinitely, blocking real bookings and causing inventory to appear artificially scarce.

The fail-fast strategy is appropriate for *surfacing* bugs during development but is too disruptive
as the only response in production.

### Options Considered

1) Keep fail-fast: log the error, break the cleanup loop
- Pros: forces investigation; drift cannot be silently ignored
- Cons: cleanup stops permanently until manual intervention; expired reservations remain active;
  inventory shrinks incorrectly over time

2) Auto-reconcile within the same `ExpireReservationsBatch` transaction
- Pros: atomic (expiration + counter fix in one commit)
- Cons: hides drift from the service layer; no clean separation between healing and normal work

3) Reconcile in a separate transaction via a dedicated `ReconcileCounters` method, called by
   `CleanupService` when drift is detected; retry the expired batch once; second drift in the same
   tick is still treated as a fatal error
- Pros: observability (metric + warn log); service remains running after one-time drift;
  second failure signals a real loop or bug
- Cons: two transactions (non-atomic) — acceptable since we are healing an already-inconsistent
  state, not preventing new inconsistency

### Decision

Adopt option 3:

- Add `ReconcileCounters(ctx) (int64, error)` to `ReservationRepo`.
  Uses a single UPDATE to set `active_reservations` to `COUNT(*) WHERE status='active'`
  for all activities where the counter is wrong:
  ```sql
  UPDATE activities a
  SET active_reservations = (
      SELECT COUNT(*) FROM reservations r
      WHERE r.activity_id = a.id AND r.status = 'active'
  )
  WHERE a.active_reservations != (
      SELECT COUNT(*) FROM reservations r
      WHERE r.activity_id = a.id AND r.status = 'active'
  )
  ```
- Extend `cleanupRepository` interface to include `ReconcileCounters`.
- In `CleanupService.runOnce()`, catch `ErrActiveReservationsDrift`:
  - Call `ReconcileCounters`, record `counter_drift_reconcile_total` metric, emit a warn log.
  - Retry the expiration batch once (`driftReconciled` flag prevents a second reconcile).
  - A second drift in the same tick falls through to the regular fatal-error path.
- Add `CounterDriftReconcileTotal` Prometheus counter in the Cleanup metrics group.

`ErrActiveReservationsDrift` is preserved as the detection signal from the repo layer.

### Rationale

Drift caused by a one-time operational event should not halt the cleanup service indefinitely.
The metric and warn log ensure drift is still observable and alertable; it does not become silent.
Limiting reconciliation to once per tick prevents infinite retry loops in the presence of a
persistent bug.

### Trade-offs

- Auto-healing could mask a real application bug if no alert is configured on
  `counter_drift_reconcile_total`.
  Mitigation: treat any non-zero value of this metric as a signal requiring investigation.

- The reconciliation query does a full-table scan of `reservations` per drifted activity.
  This is acceptable because drift is rare; it is not on the normal hot path.

### Outcome

The cleanup service remains operational after counter drift caused by one-time operational events.
Drift is surfaced via metric and structured log rather than causing a silent service stall.

---

## Decision 19: Externalize FIFO Queue to Redis for Durability and Horizontal Scalability

### Context

Decision 10 introduced an in-memory FIFO queue to provide fair admission under
high concurrency, and noted two known limitations:

- Queue state is lost on process restart.
- Fairness and deduplication guarantees are limited to a single process instance.

Decision 11 added bounded admission control.
Decision 12 made the queue context-aware.
Decision 13 introduced queue-level abandon timeout.

These decisions validated the queue semantics. The remaining gap was durability
and the inability to scale beyond a single instance.

### Problem

The in-memory queue has two structural limitations in a production environment:

1. **No durability**: Any queue state — tokens waiting, the user deduplication map —
   is lost on process restart or crash. Users must retry from scratch, and
   in-flight requests at the head of the queue are silently dropped.

2. **Single-instance only**: The queue gate cannot be shared across multiple
   service replicas. Horizontal scaling would require sticky routing or external
   coordination, both of which increase operational complexity.

### Decision

Replace the in-memory `FIFOQueue` with a Redis-backed `RedisQueue`.

**Queue ordering** uses Redis list operations:
- `LPUSH ticket:queue:list {token}` — enqueue (add to head)
- `BLMOVE ticket:queue:list ticket:queue:processing RIGHT LEFT` — dispatcher
  atomically moves the oldest token (tail = FIFO) to a processing slot

**Deduplication** uses Redis atomic conditional set:
- `SET ticket:queue:user:{userID} {token} NX PX {ttl}` — SETNX with TTL
  ensures at most one queued entry per user; the slot is freed when `Leave` is
  called or the TTL expires

**Crash recovery** uses the processing slot:
- `BLMOVE` atomically places the dispatched token into `ticket:queue:processing`
- On restart, `recoverOrphans()` reads this list, cleans up orphaned keys, and
  resets the slot before the dispatcher starts

**WaitTurn signaling** uses in-process Go channels:
- The dispatcher goroutine writes to a per-token `ready` channel when it is that
  token's turn; `WaitTurn` blocks on this channel
- `Leave` closes a `done` channel to signal the dispatcher to advance
- A `closeCh` broadcast channel is used by `Close()` to unblock all waiting
  callers without individual channel sends (which would deadlock if the
  dispatcher had already filled the buffered ready channel)

This is a **hybrid design**: Redis provides durability and ordering; in-process
channels provide low-latency signaling. The trade-off is that WaitTurn
signaling remains in-process, so the queue still serializes access within a
single instance. Multi-instance support would require distributed signaling
(e.g. Redis Pub/Sub per token) and is deferred.

### Rationale

- Durability: tokens survive process restarts; users do not lose their queue
  position due to deployments or crashes
- Crash recovery: the processing slot acts as a write-ahead log for the single
  in-flight token; `recoverOrphans()` restores consistency on startup
- SETNX dedup with TTL provides a self-healing safety net: even if `Leave` is
  never called (e.g. mid-crash), the dedup key expires automatically
- The existing `Queue` interface is unchanged; all decorator layers
  (MetricsQueue, TracedQueue) and the service layer require no modification

### Trade-offs

- Redis is now a required infrastructure dependency; the service cannot start
  without a reachable Redis instance
- WaitTurn signaling is still in-process, so a single replica serializes all
  queue advancement; true multi-instance FIFO would require per-token Pub/Sub
  or a distributed lock protocol
- `LREM` (used on context cancellation to remove a waiting token) is O(N) in
  queue depth; acceptable at current scale but worth monitoring under very high
  concurrency

### Outcome

The queue is now durable and operationally safe for single-instance production
deployments with rolling restarts. Queue state survives process crashes.
The deduplication invariant is self-healing via TTL. The path to multi-instance
support is clear: replace in-process channel signaling with Redis Pub/Sub.
Persistent or recurring drift is still caught by the second-drift fatal-error path.

---

## Decision 20: Extract Inventory Counters to Dedicated ticket_stock Table

### Context

Decision 16 introduced `active_reservations` as a counter column on the `activities`
table to replace COUNT-based availability checks. Decision 17 added
`confirmed_quantity` and `total_quantity` to complete the inventory picture.

All three counters were co-located on `activities` alongside event metadata
(name, description, date, etc.).

### Problem

Mixing inventory counters with activity metadata on a single table creates
two undesirable coupling effects:

1. **Lock contention across unrelated operations**: Every high-frequency counter
   update (CreateReservation, ConfirmReservation, ExpireReservationsBatch) locks
   the same row that metadata reads also touch. Even read-only queries against
   activity metadata (e.g. listing events) compete for buffer/visibility with
   concurrent counter writes.

2. **Semantic mismatch**: `activities` represents stable event metadata; inventory
   counters are volatile, write-heavy operational state. Putting them on the same
   row couples two very different access patterns and makes each harder to evolve
   independently.

### Decision

Extract all inventory counters into a dedicated `ticket_stock` table:

- Columns: `activity_id` (FK → activities, UNIQUE), `total_quantity`,
  `confirmed_quantity`, `active_reservations`
- 1:1 relationship enforced by UNIQUE on `activity_id`
- All stock reads and writes target `ticket_stock` exclusively
- `activities` becomes pure event metadata with no inventory columns
- DB-level CHECK constraints on `ticket_stock` enforce the invariants:
  - `confirmed_quantity >= 0`
  - `confirmed_quantity <= total_quantity`
  - `active_reservations >= 0`
  - `active_reservations + confirmed_quantity <= total_quantity`

### Rationale

- **Separation of concerns**: stable metadata and volatile counters evolve
  independently; their access patterns are isolated
- **Reduced lock contention**: metadata queries no longer share row locks with
  hot counter updates
- **Invariant locality**: all stock constraints live in one place and are
  enforced by the DB without touching `activities`
- **Cleaner model**: the domain boundary between "what is this event" and
  "how much inventory remains" is explicit at the schema level

### Trade-offs

- Every `INSERT INTO activities` must be followed by a corresponding
  `INSERT INTO ticket_stock`; missing this step leaves the activity with no
  inventory row and causes stock queries to fail
- Any join or lookup now requires either a JOIN or a second query; the
  previous single-row read becomes two rows across two tables

### Outcome

`activities` is now pure metadata. All inventory operations — availability
checks, counter increments/decrements, drift reconciliation — target
`ticket_stock` exclusively.

The invariant surface is narrowed: correctness of the stock model can be
audited and tested without involving the activities schema.

---

## Decision 21: Expand→Migrate→Contract for Activity Pricing and Order Amount Snapshot

### Context

R-09 adds pricing: `activities` gets `price_cents`/`currency`, `orders` gets a
snapshotted `amount_cents`/`currency`. This is the first schema change in this
repo that is genuinely backward-incompatible if done in one step — unlike the
`orders.reservation_id` nullable-then-tighten precedent (Decision-adjacent,
`20260205171026_add_reservation_id_to_orders.sql` →
`20260604101708_fix_orders_table.sql`), which never needed a real backfill
because the column was always populated by the application going forward.
The one existing multi-step migration this repo has,
`20260320000001_create_ticket_stock.sql`, combined create + backfill + drop
in a single file — exactly the anti-pattern this decision avoids repeating.
There is no checkout/payment API yet (that's R-10); the only place `orders`
rows are created today is `ReservationRepo.ConfirmReservation`.

### Problem

`activities` has no price; `orders` has no amount. A single-step `NOT NULL`
addition on `orders.amount_cents` would break immediately: pre-existing rows
have no value to satisfy it, and application code mid-rolling-deploy doesn't
populate the column yet either.

### Decision

Three independently-deployable migrations:

1. **Expand** — `activities` gets `price_cents BIGINT NOT NULL DEFAULT 0` +
   `currency CHAR(3) NOT NULL DEFAULT 'TWD'` + `CHECK (price_cents >= 0)` in
   one step (safe because both columns have a stable constant default —
   metadata-only on PG11+, no table rewrite). `orders` gets `amount_cents`/
   `currency` as **nullable**, no default, no CHECK yet — old and new
   application code can both run against this shape during a rolling deploy.
2. **Migrate** — a pure-DML backfill (`UPDATE orders o SET amount_cents =
   a.price_cents, currency = a.currency FROM activities a WHERE o.activity_id
   = a.id AND o.amount_cents IS NULL`), paired with an application deploy
   where `ConfirmReservation`'s order-insert changes from
   `INSERT ... VALUES` to `INSERT ... SELECT ... FROM activities`, snapshotting
   the real price at confirm time into every new order from that point on.
3. **Contract** — a safety-net re-backfill (catches stragglers from the
   rolling-deploy window), then `SET DEFAULT` + `SET NOT NULL` +
   `ADD CONSTRAINT chk_orders_amount_nonneg CHECK (amount_cents >= 0)`.

Money is always `BIGINT` cents, never float. The snapshot happens at confirm
time because that is the only order-creation path that exists today — R-10
will need to revisit this once a separate checkout step exists.

### Rationale

`activities`'s two columns are safe in one step because PG11+ treats
`ADD COLUMN ... DEFAULT <constant>` as metadata-only. `orders` cannot follow
the same one-step path because of pre-existing historical data with no true
price to backfill from, plus a rolling-deploy window where old and new code
coexist — nullable-first is the only way both versions operate against the
same schema without one of them crashing. Snapshotting at confirm rather than
joining live at read time matches this system's established pattern of
capturing state transitions explicitly (cf. Decision 16's counter-vs-COUNT
reasoning) instead of deriving it live from a source that can change later.

### Trade-offs

- The backfill for pre-existing rows is an approximation (each order's
  current activity price, not its true historical price) — accepted because
  no payment has ever been processed against any pre-R-09 order (R-10 doesn't
  exist yet), so nothing financial is actually being reconciled.
- Migration 2's Down is a blanket, unscoped reversal (`SET amount_cents =
  NULL` for every row) because there is no bookkeeping column to distinguish
  "backfilled" from "written by the real application after this migration
  ran" — adding one would be scope creep beyond what R-09 asks for. Safe only
  if rolled back immediately after Up, before any new orders are confirmed
  under the paired application deploy.
- No `NOT VALID` + `VALIDATE CONSTRAINT` split for `orders.amount_cents SET
  NOT NULL` / the new CHECK, unlike the guarded pattern in
  `20260604095419_add_fk_reservations_activity.sql`. Accepted because this
  repo's own existing precedent (`20260604101708_fix_orders_table.sql`)
  already does a direct `SET NOT NULL` on `orders`, actual table scale here is
  pre-revenue/dev, and — per that same migration's own completion note — the
  split buys nothing extra within a single goose file anyway, since goose
  wraps one file in one transaction. Revisit before `orders` reaches real
  production scale.
- The backfill `UPDATE` in migration 2 is unbatched; acceptable at current
  scale, would need batching (e.g. a `LIMIT`-bounded loop or an external Go
  backfill) against a materially larger `orders` table.
- `orders` keeps a `DEFAULT` alongside `NOT NULL` purely so pre-existing
  raw-SQL test helpers that don't know about pricing keep compiling
  unmodified — the only production insert path always supplies an explicit
  value and never relies on it.
- `UserOrder` (`user_repo.go`) and `OrderEntry` (`GET /users/me`) — two
  separate, pre-existing partial views of `orders` — are deliberately **not**
  extended with amount/currency. Out of scope for R-09; a follow-up if a
  consumer needs it.

### Outcome

First genuinely-practiced three-step expand→migrate→contract sequence in
this repo, establishing the pattern R-10–R-13 (payments table, order state
machine, refunds) are expected to reuse for their own schema changes. Every
order from this point forward carries an immutable price snapshot, laying
schema groundwork for R-10 — which remains explicitly out of scope here: no
`PaymentProvider` port, no checkout endpoint, no webhook handling.

---

## Decision 22: PaymentProvider Port, Mock Adapter, and Checkout API

### Context

R-09 landed pricing (`activities.price_cents`/`currency`, `orders.amount_cents`/`currency`), but the
system still has no payment abstraction or entry point — orders can only reach `'created'`/`'confirmed'`
via the synchronous `ConfirmReservation` path, with no hand-off to any payment step. R-11 (webhook +
idempotency key), R-12 (order state machine), and R-13 (refunds) all build on the port introduced here.

### Problem

There is no abstraction over external payment gateways, and no API that creates a payment intent for a
reservation. Without a port, plugging in a real provider later (Stripe test mode, 綠界/藍新 sandbox) would
mean rewriting business logic instead of adding an adapter.

### Decision

Introduce `internal/payment.Provider` — a 3-method, Stripe-shaped port (`CreatePayment`, `VerifyWebhook`,
`Refund`) — with `MockProvider` as the first (and, for now, only) implementation, plus
`POST /v1/reservations/{id}/checkout`. Checkout does **not** transition `reservations.status`; it extends
`expires_at` into a payment window (reusing the existing expiry/cleanup machinery unmodified) and
atomically upserts a `pending_payment` order (`INSERT ... ON CONFLICT (reservation_id) DO UPDATE SET
status = orders.status RETURNING ...` — a no-op update purely so `RETURNING` fires on the conflict path,
so a repeat call is a single round-trip fetch-or-create with no read-modify-write). The payment provider is
called strictly after that transaction commits (CLAUDE.md: no external calls inside a DB transaction).
`orders_status_check` gains `'pending_payment'` via a single, purely-additive migration —
`reservations_status_check` needs no change at all, since checkout never leaves `'active'`.

Every reservation-side failure reuses an existing sentinel error (`ErrReservationNotFound`, `ErrForbidden`,
`ErrUserBanned`, `ErrReservationExpired`, `ErrReservationAlreadyConfirmed`, `ErrReservationCancelled`) via
the same `diagnoseReservationForCaller` helper `ConfirmReservation`/`CancelReservation` already use — no
new sentinels needed there. Exactly one new sentinel, `ErrPaymentProviderUnavailable`, covers the one
genuinely new failure category this system has never had: an external service call failing.

### Rationale

The port/adapter split mirrors `internal/queue` (`Queue` interface + `RedisQueue` adapter +
decorator-wrapped instrumentation) — a pattern already proven in this codebase, not a new one invented for
payments. `VerifyWebhook`/`Refund` are defined now but uncalled — R-11 and R-13 are already scoped to
consume them, so this is forward-compatible port shape (the alternative, adding methods to the interface
later, would be a breaking change to every implementer including the mock), not speculative
over-engineering. The `expires_at > now()` guard on checkout's own reservation UPDATE is required, not
cosmetic: without it, a client could hammer checkout to resurrect a reservation whose TTL already lapsed
but hasn't yet been swept by the cleanup worker, defeating expiry entirely.

### Trade-offs

- **Known, accepted gap with the legacy confirm endpoint**: if a client calls checkout (creating a
  `pending_payment` order) and then calls the pre-existing `POST /reservations/{id}/confirm` on the same
  still-`'active'` reservation, confirm succeeds — it transitions the reservation to `'confirmed'` and
  decrements stock — while its own order-insert hits `ON CONFLICT (reservation_id) DO NOTHING` against the
  existing `pending_payment` row, leaving `reservations.status='confirmed'` next to
  `orders.status='pending_payment'` forever. R-12 explicitly owns moving `ConfirmReservation`'s stock logic
  to be webhook-driven, which closes this gap; R-10 deliberately does not guard against it.
- If a checkout is simply abandoned, `ExpireReservationsBatch` (unmodified, status/expiry-only) correctly
  reclaims the **stock** when the reservation lapses — but the **order** stays frozen at `pending_payment`
  indefinitely, since no order-side reclaim exists yet. This is exactly the acceptance criterion's own
  wording ("訂單留在 pending_payment 等逾時回收") and precisely what R-12 is scoped to close.
- Because checkout never transitions `status` away from `'active'`, a client can call it repeatedly to
  indefinitely renew the payment window. This is inherent to satisfying the idempotency acceptance
  criterion (a legitimate repeat call must succeed) rather than a bug; bounding it (elapsed-time cap,
  endpoint-level rate limiting — R-28 already tracks the latter generally) is future work, not R-10's job.
- `PaymentIntent.Status` is a deliberately free-form, non-normalized string, since real providers
  (Stripe/綠界/藍新) use incompatible status vocabularies; only the webhook `Event.Type` (R-11) needs a
  normalized value the application's own state machine reacts to.

### Outcome

First `internal/payment` package and first checkout entry point in the repo. Establishes the exact reuse
pattern (`diagnoseReservationForCaller`, the `ON CONFLICT`-based idempotent upsert, tx-then-external-call
sequencing) that R-11/R-12/R-13 are expected to build on for their own payment-adjacent schema and service
changes.

### Addendum (2026-07-26): the unbounded renewal was an inventory-denial hole, not future work

This decision noted that a client "can indefinitely renew the payment window" and filed bounding it as
future work — reasoning that a legitimate repeat call must succeed, so the renewal itself is inherent to
idempotency. The first half is right; the conclusion was wrong, because it weighed the note as product
completeness rather than as an attack.

What it actually enables: an ordinary account, no exploit and no privilege, calling a documented endpoint on
a four-minute timer. `expires_at` is pushed forward faster than it elapses, so `RESERVATION_TTL` never fires,
`ExpireReservationsBatch` never sees the row, and the tickets are never released. N accounts hold
N × `max_tickets_per_user` seats permanently while paying nothing, and real buyers see sold out. In a domain
whose default adversary is a bot, that is the whole inventory-denial attack, available for free. Rate
limiting does not close it either — the `default` bucket is 10 requests/minute per user, and this needs one
every four.

The fix keeps the idempotency property intact. Repeat checkouts still succeed and still return the same
order; they simply stop buying time:

```sql
SET expires_at = GREATEST(
    expires_at,
    LEAST(now() + paymentTTL, created_at + maxHold)
)
```

`LEAST` imposes the ceiling on total lifetime measured from `created_at`, so it cannot be reset by calling
again. `GREATEST` makes the statement correct on its own terms rather than depending on `RESERVATION_MAX_HOLD`
being configured above `RESERVATION_TTL`: once the ceiling is reached or passed, the window stops growing
instead of being pulled backwards, so no caller ever has time taken away and the reservation still expires on
its own schedule. No new error and no new state — the caller cannot distinguish a capped call from an
uncapped one, which is deliberate: someone re-fetching their payment intent is doing nothing wrong.

An absolute deadline was chosen over a renewal counter because `reservations.created_at` already exists, so
it needs no migration, and because a counter measures the wrong thing — three renewals that each buy the full
window are worse than ten that do not.

`RESERVATION_MAX_HOLD` defaults to 15 minutes: roughly three renewals, enough for a redirect to a payment
page, 3-D Secure, and one retry, while being far short of what makes holding inventory a viable tactic.
Verified by `TestCheckout_RepeatedCalls_CappedByMaxHold`, which asserts the ceiling rather than a specific
expiry — any correct implementation must stop somewhere at or before it — and was canary-checked by raising
the ceiling out of reach and confirming the assertion fires.

---

## Decision 23: Payment Webhook Idempotency via DB Constraint, Order-Only State Transitions

### Context

R-10 introduced checkout, which creates a `pending_payment` order and requests a payment intent from the
provider — but nothing ever reports the outcome back. Payment gateway callbacks are notoriously
redelivery-prone (network retries, at-least-once delivery guarantees), and CLAUDE.md's own rule is explicit:
idempotency must be enforced by database constraints, not application memory.

Two later roadmap items constrain this decision's shape. R-12's own text: "付款成功的 tx2 同時做：order →
paid、reservation → confirmed、confirmed_quantity+1 / active_reservations-1——即把現有 ConfirmReservation
的庫存邏輯移到 webhook 驅動" — moving `ConfirmReservation`'s stock-confirming logic to be webhook-driven is
explicitly R-12's job, not this one's. R-13's own text: "`UPDATE orders SET status='refunded' WHERE id=$1
AND status='paid'`" — confirming `'paid'` is the refund precondition R-13 already assumes exists.

### Problem

There was no `payments` table, no webhook endpoint, and no way for an order to leave `pending_payment`.
Any webhook handler built without DB-level idempotency would risk double-processing a redelivered event —
and, per the R-12/R-13 boundary above, this handler must transition `orders.status` only, never touch
`reservations` or `ticket_stock`.

### Decision

A `payments` table (`order_id` FK, `provider`, `provider_payment_id TEXT UNIQUE`, `amount_cents`, `status`,
`created_at`) plus `PaymentRepo.RecordWebhookEvent`, which in one transaction: `INSERT INTO payments (...)
... ON CONFLICT (provider_payment_id) DO NOTHING`, then — only if that insert actually happened (checked
via `RowsAffected`) — a conditional `UPDATE orders SET status = ? WHERE id = ? AND status = ?` keyed off a
`newStatus`/`guardStatus` pair per payment outcome (`succeeded`→`paid` guarded by `pending_payment`,
`failed`→`payment_failed` guarded by `pending_payment`, `refunded`→`refunded` guarded by `paid`). A replay
(0 rows on the INSERT) skips the UPDATE entirely and returns success. `orders_status_check` widens to admit
`paid`/`payment_failed`/`refunded`; `reservations_status_check` is untouched.

`MockProvider.VerifyWebhook` now does real HMAC-SHA256 verification (mirroring Stripe's own SDK shape) over
the raw request body, keyed by a new required `PAYMENT_WEBHOOK_SECRET` (same length rule as `JWT_SECRET`).
The webhook handler (`PaymentHandler`, no service layer — mirrors `OrderHandler`'s existing direct-repo
precedent) reads the header `X-Webhook-Signature` — not Stripe's own `Stripe-Signature` name, since this
port is designed for non-Stripe adapters later and a generic endpoint shouldn't hardcode one provider's
header convention.

Separately, `orders.idempotency_key UUID UNIQUE` (nullable) lets a client attach an `Idempotency-Key` header
to checkout; it's stored on first insert and — because the existing `ON CONFLICT (reservation_id) DO UPDATE
SET status = orders.status` never touches it, and Postgres's speculative insertion aborts on the
`reservation_id` arbiter conflict before checking any other unique constraint — survives every repeat
checkout call untouched, the same "first snapshot wins" principle already used for `amount_cents`/`currency`.

### Rationale

Gating the UPDATE behind "did I win the INSERT" is a structural copy of the `orders.reservation_id UNIQUE`
pattern already proven in `ConfirmReservation` — not a new idiom. It makes the acceptance criterion's
concurrency property (100 redeliveries of the same event → exactly one transition) true by construction:
every other concurrent caller sees 0 rows on their own INSERT and never reaches the UPDATE at all. Ordering
safety works the same way — a `refunded` event arriving before `paid` simply fails its `WHERE status =
'paid'` guard (0 rows, no error), rather than requiring any explicit sequencing or replay-later logic.

### Trade-offs

- **The R-11→R-12 gap, precisely stated**: a webhook can mark an order `paid` while the underlying
  reservation is still `'active'` with its `expires_at` sitting wherever checkout last extended it (up to
  `PAYMENT_TTL` in the future). `ExpireReservationsBatch` is completely order-agnostic — it only reads
  `reservations.status`/`expires_at` — so for the entire remainder of that payment window, the cleanup
  worker can sweep the reservation to `expired` and decrement `active_reservations`, leaving a `paid` order
  sitting on top of stock that's already been released. This is not a narrow race; it's reachable for the
  full remaining TTL after every successful webhook until R-12 moves `ConfirmReservation`'s stock-confirming
  logic to be webhook-driven, as its own roadmap text already commits to doing.
- **Out-of-order events are dropped, not queued.** A refund arriving before its payment succeeded event is
  processed (recorded in `payments`, guard evaluated, no-op) and then never retried — there is no queue or
  redelivery-on-precondition-met mechanism. Acceptable because the acceptance criterion only requires "no
  illegal state," not "eventually consistent regardless of arrival order."
- **No amount-mismatch validation** between the webhook payload's self-reported `amount_cents` and the
  order's own snapshotted amount. HMAC verification already restricts who can construct a valid payload, so
  this gap is a provider-bug detector, not a security control — deferred as low-value for a mock provider
  that cannot lie about its own amounts.
- **`idempotency_key`'s `ADD COLUMN ... UNIQUE`** is a direct, non-`CONCURRENTLY` blocking migration, same
  scale judgment as Decision 21 (dev/pre-revenue scale; revisit before real production traffic).
- A client that reuses an `Idempotency-Key` across two different reservations gets a 409
  (`ErrIdempotencyKeyConflict`), not a silent success or a generic 500 — this is deliberately narrow: it
  only guards against exact key reuse across different orders, not broader request-replay semantics R-13's
  own refund endpoint may eventually want.

### Outcome

`internal/repository/payment_repo.go` and `internal/http/payment_handler.go` are the repo's first webhook
consumer of the `internal/payment` port introduced in Decision 22. `MockProvider.VerifyWebhook` moves from a
stub to a real, tested HMAC implementation. Every order-status transition in the system now flows through
one of two idempotent, DB-constraint-backed paths (the R-10 checkout upsert, or this webhook's
insert-then-conditional-update) — R-12 and R-13 build directly on both.

### Addendum (2026-07-26): the signature was doing work it cannot do

This decision made the webhook idempotent and gave it real HMAC verification, and then treated the verified
payload as true. `event.AmountCents` went into the `payments` row verbatim and was never compared with
anything, so an event that verified would confirm the reservation and move the stock **whatever figure it
carried**. A signature attests to origin; it says nothing about whether the payload agrees with what was
ordered. Underpaying by one cent was accepted, and `TestRecordWebhookEvent_AmountMismatch_Rejected` now says
so out loud.

The realistic exposure is not an outside attacker — they would need the secret, and holding it already lets
them mark any order paid. It is the ordinary failures a money integration is supposed to survive: a provider
bug, a sandbox key reaching production, an order re-priced between checkout and callback. Fail-open on all
of them was the wrong default.

`RecordWebhookEvent` now reads `orders.amount_cents` and rejects any event that disagrees, before it writes
anything. Three properties made that cheap:

- **The comparison is safe as check-then-act.** `amount_cents` is immutable once the order exists — checkout
  snapshots it on insert and its `ON CONFLICT` branch preserves it verbatim on every repeat — so there is no
  writer to race. That is the distinction worth carrying forward from Decision 27's addendum: the pattern is
  not banned, it is unsafe only when the value read is concurrently mutable.
- **Rejecting before the INSERT keeps the retry path open.** Idempotency is keyed on `provider_payment_id`,
  and that row is claimed before the transition runs; had a rejected event kept its row, the provider's
  corrected redelivery of the same payment would read as a replay and be skipped forever, converting a
  validation failure into a permanently stuck order.
  `TestRecordWebhookEvent_AmountMismatch_DoesNotConsumeIdempotencySlot` guards exactly that.
- **It applies to refunds too.** This system only performs full refunds — `recordRefundedPayment` releases
  the whole quantity — so a partial-refund amount is a state it cannot represent, and accepting one silently
  would be worse than refusing it. Relaxing this check is a prerequisite for partial-refund support, not an
  oversight.

The HTTP layer answers **400**, not 200. Acking would tell the provider the event was accepted and leave the
discrepancy visible only in our own logs; a 4xx makes it a failed delivery on their side too. The cost is
explicit and accepted: an order the provider considers settled sits unpaid here until a human looks at it.
For a money discrepancy that is the intended outcome. `webhook_events_total{result="amount_mismatch"}` is
the signal — non-zero means reconciliation has diverged and someone must reconcile it by hand.

**Surfaced by the change, and worth recording**: thirteen existing tests had been sending
`AmountCents: 150000` against orders whose actual amount was `0`, because `insertTier` priced fixture
tickets at zero and nothing ever compared the two. They passed for the same reason the defect survived. The
fixtures now carry a real price and the helpers return the order's actual amount, so a webhook amount in a
test is derived from the order rather than from a literal that happened to match nothing.

---

## Decision 24: Order State Machine — Webhook-Driven Stock Confirmation and Timeout Expiry, Serialized by Reservation-Row Ownership

### Context

Decision 23 named its own gap explicitly: a webhook could mark an order `paid` while the reservation
underneath it was still `active`, exposed to `ExpireReservationsBatch` for the entire remainder of the
payment window. R-12's own roadmap text commits to closing this by moving `ConfirmReservation`'s
stock-confirming logic to be webhook-driven, and by teaching the existing SKIP LOCKED batch worker about
`orders` — explicitly without a new worker. The required state machine is `pending_payment → paid |
payment_failed | expired`, and `paid → refunded` (already implemented by Decision 23's `orderTransitions`
map, untouched here — R-13's job).

### Problem

Two transactions can legitimately race on the same reservation/order/stock triple: the batch worker's
timeout sweep (`ExpireReservationsBatch`) and the webhook's payment-succeeded confirmation
(`RecordWebhookEvent`). Sequencing them naively risks either a deadlock or the specific corruption this
decision's acceptance criterion names: a reservation that ends up `expired` (stock released) while its order
ends up `paid`, or the reverse (stock consumed for an order that never reaches `paid`).

A second, more common race surfaced during design, not testing: a payment can legitimately fail and be
retried. `reservation_service.go`'s `Checkout` calls `paymentProvider.CreatePayment` unconditionally on every
call — including idempotent repeats — with a comment stating outright that "the client can safely retry
checkout." Since `payment_failed` (correctly, per R-12's scope) never touches `reservations`, a declined
card followed by a successful retry on the same still-`active` reservation produces two webhook events for
one order: `failed` then `succeeded`. A reservation-confirm guard keyed only on `reservations.status='active'`
would happily confirm the reservation and consume stock on the second event, then discover — too late — that
the order is `payment_failed`, not `pending_payment`. That strands consumed stock on an order that can never
reach `paid`, which is worse than the accepted cancel-mid-checkout gap (Decision 22): that gap at least
releases the stock eventually; this one wouldn't.

### Decision

**`ExpireReservationsBatch`** gains a third CTE arm. `updated` (the existing reservations→`expired` update)
now also returns the reservation id; a new `orders_expired` arm updates any `orders` row still
`pending_payment` whose `reservation_id` matches one just expired:

```sql
WITH picked AS (
    SELECT id, activity_id FROM reservations
    WHERE status = 'active' AND expires_at <= now()
    ORDER BY expires_at FOR UPDATE SKIP LOCKED LIMIT $1
),
updated AS (
    UPDATE reservations r SET status = 'expired'
    FROM picked p WHERE r.id = p.id
    RETURNING p.activity_id, r.id AS reservation_id
),
orders_expired AS (
    UPDATE orders o SET status = 'expired'
    FROM updated u
    WHERE o.reservation_id = u.reservation_id AND o.status = 'pending_payment'
    RETURNING o.id
)
SELECT activity_id, COUNT(*) AS cnt FROM updated GROUP BY activity_id
```

`orders_expired` is never read by the final `SELECT` — Postgres still executes a data-modifying CTE to
completion for its side effect regardless. The pre-existing per-activity `ticket_stock` decrement (a
separate statement, same transaction) is unconditional on every expired reservation, not just ones with an
order — most expired reservations never reached checkout at all.

**`RecordWebhookEvent`**'s `succeeded` branch, extracted into `recordSucceededPayment`, replaces the old
order-only UPDATE with:

```sql
UPDATE reservations
SET status = 'confirmed'
WHERE id = (SELECT reservation_id FROM orders WHERE id = $1 AND status = 'pending_payment')
  AND status = 'active'
RETURNING activity_id
```

— a non-locking scalar subquery, since `reservation_id` is immutable once an order is created and safe to
read without a lock. Only if this returns a row does the transaction proceed to `confirmTicketStock`
(extracted from `ConfirmReservation`'s identical existing block: `confirmed_quantity+1`/`active_reservations-1`,
guarded, `ErrActiveReservationsDrift` on 0 rows) and then `UPDATE orders SET status = 'paid' WHERE id = $1 AND
status = 'pending_payment'`. `sql.ErrNoRows` on the reservation UPDATE is a deliberate no-op — commit with
`transitioned=false`, touching neither stock nor `orders` — covering three causes alike: the batch worker
already expired it, the user cancelled mid-checkout (Decision 22), or an earlier payment attempt on this
same order already resolved it. `failed`/`refunded` events are untouched: a single guarded `UPDATE orders`,
exactly as Decision 23 left them.

**Why this can't produce the corrupted state.** Every transaction that transitions a reservation together
with its `ticket_stock`/`orders` rows — `ConfirmReservation`, `Checkout`, `CancelReservation`,
`ExpireReservationsBatch`, and now `recordSucceededPayment` — acquires the lock on that reservation's row
*before* touching its `ticket_stock` or `orders` row, with no exception anywhere in the codebase.
`ExpireReservationsBatch` acquires it via `FOR UPDATE SKIP LOCKED` — it never blocks: it either gets the row,
or excludes it from this call's batch entirely, to be picked up next tick. `recordSucceededPayment` acquires
it via a normal guarded `UPDATE` — it blocks if contended, but only on this one row, holding nothing else at
that point. Because of this, the two transactions can never simultaneously be "past the reservation gate"
for the same row: whichever wins commits its own reservation+stock+order transition as one atomic unit
before the other can observe or act on that row at all, and the loser's own reservation UPDATE deterministically
matches 0 rows (immediately, if it lost outright, or after unblocking post-commit and re-evaluating its WHERE
clause). Both sides treat 0 rows as "stop, touch nothing else" — so `ticket_stock`/`orders` are only ever
mutated by the winner. This was verified by hand-tracing both interleavings (batch-first, webhook-first) for
both a single contended reservation and the cross-reservation case on a shared `ticket_stock` row, not
assumed.

One easy-to-misstate detail: the two transactions do **not** use an identical relative order of `orders` vs.
`ticket_stock`. `ExpireReservationsBatch`'s order is reservations→orders (via the CTE dependency: `orders_expired`
reads from `updated`, so it necessarily executes after) →ticket_stock (the separate Go-level statement,
still the same transaction). `recordSucceededPayment`'s order is reservations→ticket_stock→orders. This
difference does not matter: the invariant that prevents deadlock is "reservation locked first, no
exceptions," not "identical order of the other two tables everywhere." A cross-transaction cycle would
require both transactions to simultaneously hold one contended resource while blocking on another — since
`ExpireReservationsBatch` never blocks on a reservation (SKIP LOCKED), and two different (reservation, order)
pairs never contend on the same `orders` row, no such cycle can form.

**Deliberately no `expires_at > now()` check** in `recordSucceededPayment`'s reservation guard. `expires_at`
is a proxy for "has the batch worker swept this yet" — the authoritative signal is `status` itself.
Re-checking wall-clock time at webhook-processing time would let webhook delivery latency reject a
genuinely successful payment purely because delivery lagged past the payment window — exactly the
"charged, no ticket" outcome this feature exists to prevent.

**The payment-retry flaw's fix.** If `recordSucceededPayment`'s reservation-confirm and stock steps both
succeed, but the final `UPDATE orders SET status='paid' WHERE status='pending_payment'` matches 0 rows (the
order left `pending_payment` in the narrow window between the subquery's read and this statement — e.g. a
concurrent `failed` event for a different payment attempt on the same order won first), that is treated as a
hard error (new sentinel `ErrOrderAlreadyResolved`), not a silent no-op: the deferred `tx.Rollback()` then
undoes the reservation-confirm and stock adjustment made earlier in the same transaction. This is a
deliberate deviation from the `failed`/`refunded` branches' "0 rows = safe to commit anyway" pattern — that
pattern is only safe there because those branches never mutate anything else first. A rolled-back attempt
(including its `payments` insert) is indistinguishable from a fresh delivery on retry, and the retry's own
subquery precondition then correctly excludes it.

### Rationale

This is a structural guarantee, verified by exhaustively enumerating both interleavings, not a statistical
one — consistent with the project's "correctness beats premature optimization" invariant. It reuses the
exact idioms already established in this codebase (SKIP LOCKED for the batch worker, conditional UPDATE with
0-rows-is-success for idempotency) rather than inventing new concurrency machinery. The order-aware
reservation guard is a one-subquery addition, not a new table or lock type.

Extracting `confirmTicketStock` (shared by `ConfirmReservation` and `recordSucceededPayment`) removes the
one piece of SQL that was genuinely byte-for-byte duplicated; the surrounding reservation-transition
statements, error classification, and order-mutation logic were left separate in each caller, since unifying
them would need enough parameters/branches to make the result harder to read than the duplication it
removes.

### Trade-offs

- **Cancel-mid-checkout (Decision 22) is unchanged, and the new guard makes it strictly safer, not worse.** A
  cancelled reservation's order still sits at `pending_payment` forever — nothing transitions it away. But
  where before a late webhook's order-only guard could have wrongly marked such an order `paid`, the new
  order-aware reservation guard now actively prevents that: the reservation is `cancelled`, not `active`, so
  the subquery-guarded UPDATE matches 0 rows and the order is left untouched.
- **`payment_failed` does not proactively release stock.** The reservation stays `active` until its normal
  TTL lapses and the batch worker reclaims it — deliberate, per R-12's "no new worker" constraint. A
  known-failed payment still occupies stock for up to the remaining payment window.
- **Legacy `'created'` orders are entirely outside this state machine.** `ConfirmReservation`'s direct-confirm
  path (still reachable, untouched by R-12 — no API contract change was requested) still mints fresh
  `status='created'` orders on every call, and R-12 defines no transition into or out of `'created'`.
  Decision 21's completion note proposed backfilling these to `'paid'` during R-09's migrate step; that
  backfill was never implemented. Noted here as a stale, unexecuted suggestion — not a decision made or
  reopened by R-12.
- **The narrow concurrent `failed`-vs-`succeeded` race on one order is closed by rollback-and-redeliver, not
  by preventing the race from occurring.** Acceptable under the same standard Decision 23 already applied:
  "no illegal state," not "no retry ever needed."
- Decision 23's own trade-offs (no amount-mismatch validation, out-of-order events dropped rather than
  queued) are unchanged and still apply.

### Outcome

`ConfirmReservation`'s stock-confirming logic now has two callers, sharing `confirmTicketStock`.
`ExpireReservationsBatch`'s signature (`(int64, error)`) is unchanged; its side effects gained one guarded
CTE arm, so `CleanupService` and its `cleanupRepository` interface needed no changes. `PaymentHandler.Webhook`
needed no changes either — its existing `err != nil → 500` handling already covers the new rollback path,
and a payment provider's standard webhook retry behavior is exactly what makes that rollback safe. R-13
(refund) can now rely on `orders.status='paid'` actually meaning the reservation is `confirmed` and stock is
consumed — that pairing is a real, enforced invariant, not just a hopeful convention.

---

## Decision 25: Refund — Owner-Initiated Reversal, Webhook-Driven Stock Release

### Context

Decision 24 turned `orders.status='paid'` into a real invariant: paid means the reservation is `confirmed`
and one unit of stock sits in `confirmed_quantity`. R-13's roadmap text specifies the reverse path on top of
it: "`POST /v1/orders/{id}/refund` → provider.Refund（tx 外）→ refund webhook → tx：`UPDATE orders SET
status='refunded' WHERE id=$1 AND status='paid'` + `UPDATE reservations SET status='cancelled'` +
`UPDATE ticket_stock SET confirmed_quantity = confirmed_quantity - 1 ... AND confirmed_quantity > 0`，全部同
tx". The schema was already ready: Decision 23 widened `orders_status_check` to include `'refunded'` and
defined the `refunded` transition (guarded by `'paid'`) in `orderTransitions`; `'cancelled'` has been a legal
reservation status since the original schema. The entire feature therefore lands with zero migrations.

### Problem

`confirmed_quantity` only ever increased — once paid, a ticket occupied stock forever. No endpoint existed to
initiate a refund, and the webhook's `refunded` branch only flipped `orders.status`: it stranded the
reservation in `confirmed` and the unit in `confirmed_quantity`. That was harmless while nothing could emit a
refund event, but becomes a stock leak the moment something can.

### Decision

Two halves, mirroring checkout's shape (Decision 22: validate → external call strictly outside any
transaction → settle later via webhook).

**Initiation** — `POST /v1/orders/{id}/refund` (behind `RequireAuth` + `RequireActive`). The new
`OrderService.Refund` calls `OrderRepo.GetRefundableOrder`, which resolves in one query whether the order
exists (`ErrOrderNotFound` → 404), belongs to the caller (`ErrForbidden` → 403), and is `'paid'` with a
succeeded payment to reverse (`ErrOrderNotRefundable` → 409), returning that payment's
`provider_payment_id`. Then `provider.Refund` runs with no transaction open anywhere (CLAUDE.md rule), and
the endpoint returns **202 Accepted** — deliberately not 200, because nothing has been refunded yet. No DB
write happens on this path; there is no `pending_refund` status. Outcomes are counted in the new
`refund_total{result}` metric.

**Settlement** — the provider's `charge.refunded` webhook drives the actual transition in
`PaymentRepo.recordRefundedPayment`, the mirror image of Decision 24's `recordSucceededPayment`, inside the
same single transaction that records the `payments` row:

1. `UPDATE reservations SET status = 'cancelled' WHERE id = (SELECT reservation_id FROM orders WHERE id = $1
   AND status = 'paid') AND status = 'confirmed' RETURNING activity_id` — the order-status-aware guard, same
   reasoning as Decision 24. 0 rows commits as a no-op: this is the double-refund idempotency path.
2. `releaseConfirmedTicketStock` (in `reservation_repo.go`, next to its mirror `confirmTicketStock`):
   `UPDATE ticket_stock SET confirmed_quantity = confirmed_quantity - 1 WHERE activity_id = $1 AND
   confirmed_quantity > 0`. 0 rows → new sentinel `ErrConfirmedQuantityDrift`, the `confirmed_quantity`
   analogue of `ErrActiveReservationsDrift`.
3. `UPDATE orders SET status = 'refunded' WHERE id = $1 AND status = 'paid'`. 0 rows →
   `ErrOrderAlreadyResolved`, rolling back the whole transaction (payments insert included) so the
   provider's redelivery re-runs cleanly — same strategy as the succeeded branch.

The reservation goes to `'cancelled'`, not a new status: cancellation frees
`idx_reservations_user_activity_confirmed`, so the refunding user may buy this activity again. Only
`confirmed_quantity` moves — a refund cancels the reservation rather than resurrecting
`active_reservations`, so the freed unit immediately re-enters the `available_stock` arithmetic as sellable.

### Rationale

- **Same serialization point as Decision 24.** Every path that moves stock for a reservation must first win
  that reservation's row. Two concurrent refund deliveries with *distinct* `provider_payment_id`s both pass
  the payments INSERT, but only one wins `confirmed → cancelled`; the loser blocks on the row lock,
  re-evaluates its guard, sees `'cancelled'`, and no-ops. Stock is released exactly once
  (`TestConcurrentRefund_DistinctEvents_SameOrder_NoCorruption`, plus the same-event race
  `TestConcurrentRecordWebhookEvent_SameRefundEvent` where idempotency is the payments INSERT itself).
- **The refund branch's `ErrOrderAlreadyResolved` arm is defensive symmetry, not a live race.** In the
  succeeded branch the arm is reachable because the `failed` branch writes `orders` *without* touching the
  reservation row. From `'paid'` there is no such order-only writer: the sole transition out
  (`paid → refunded`) must itself first win the reservation row, which the current holder owns until commit.
  Keeping the arm anyway means a future order-only `'paid'` writer cannot silently strand a cancelled
  reservation on a paid order.
- **Zero new mechanisms.** Reuses Decision 23's idempotent event recording, Decision 24's
  rollback-and-redeliver and guard shape, the existing drift-sentinel convention, and checkout's
  provider-outside-tx layering. The only new SQL is the two mirrored UPDATEs.

### Trade-offs

- **No `pending_refund` intermediate state.** Initiation leaves no DB trace; 202 means "the provider was
  asked", not "the money moved". If the provider accepts the refund but the webhook is lost, the order stays
  `'paid'` and the owner can simply initiate again. A real PSP adapter that must distinguish
  refund-requested from refund-settled (or enforce provider-side single-refund) would introduce that status
  in its own change.
- **All-or-nothing refunds.** The event's `amount_cents` is recorded on the `payments` row but not validated
  against the order — the same no-amount-validation stance Decision 23 already took.
- ~~**`GetRefundableOrder` is nondeterministic under double-succeeded payments.**~~ **Resolved 2026-07-27 —
  see the addendum below.** The original note accepted both the double charge and the arbitrary refund. The
  first was wrong to accept: it was reachable through the documented API, by an ordinary caller, with no
  exploit.
- **Unbounded refund window.** Any paid order is refundable forever; refund deadlines/fees are product
  policy, out of scope.

### Outcome

The last dead end in the order state machine is gone: `paid → refunded` exists and releases stock, proven
end-to-end grabbable by another user with `total_tickets=1` (`TestE2E_RefundHappyPath`, which also replays
the refund webhook after the second user reserves and asserts their reservation is untouched).
`confirmed_quantity` decreases for the first time in the system's history; the `chk_ts_*` CHECK constraints
remain the final net and this path cannot violate them (`confirmed_quantity > 0` guard). `OrderService` is
the first service-layer consumer of `OrderRepo`; `MockProvider.Refund` graduated from stub to controllable
implementation (`RefundErr`). Phase 1's user journey is closed end to end: register → reserve → checkout →
pay → refund → someone else buys the seat.

### Addendum (2026-07-27): the double charge was the defect, not the arbitrary refund

The known-gaps note above treated one order acquiring two succeeded payments as a given and worried about
which of them a refund would reverse. That accepted the wrong half. The duplicate charge was reachable
through the documented API by an ordinary caller — and the reason it was reachable is worth stating plainly,
because the design looked idempotent and was not.

Checkout is idempotent **on the order**: `orders.reservation_id` is UNIQUE and the upsert returns the
existing row, so a repeat call cannot create a second order. `TestCheckout_Idempotent_SingleOrder` already
proved that. What no one checked is that the provider call *after* the transaction ran unconditionally, and
`CreatePayment` minted a fresh `pi_mock_<uuid>` every time. One order, N payable intents. A client retrying
after a timeout — which this API explicitly invites, since checkout is documented as safe to retry — has no
way to know an intent already exists.

The second charge does not corrupt anything: Decision 24's order-status guard means the second succeeded
event no-ops its transition, so the reservation is confirmed once and the stock moves once. The damage is
confined to the customer's card, which is precisely the kind of damage the system cannot repair afterwards.

**Fix: an idempotency key derived from the order.** `payment.Order` carries an `IdempotencyKey`, set by the
service to `order-<id>` — keyed on the order because that is the unit checkout is already idempotent over,
so the provider call becomes idempotent over exactly the same thing. Real gateways deduplicate on this
(Stripe's `Idempotency-Key` header is the model); `MockProvider` reproduces the observable contract by
deriving the intent ID from a hash of the key, since it has no server to deduplicate for it.

Deliberately *not* the client-supplied `Idempotency-Key` header: that one is optional, so leaning on it
would make the guarantee depend on the caller remembering. For the same reason the mock does **not**
deduplicate when the key is absent — silently doing so would let a caller that forgot to set it look correct
in tests and be charged twice against a real provider.

This also makes the existing machinery behave as designed: one intent means one `provider_payment_id`, so a
webhook arriving twice for it is now a genuine replay and `ON CONFLICT (provider_payment_id) DO NOTHING`
handles it, rather than two distinct payments that each look legitimate.

**The refund tie-break is kept anyway, as defence in depth.** `GetRefundableOrder`'s LEFT JOIN can still
match more than one row — rows written before this fix existed, or a provider that ignores the key — so it
now pins `ORDER BY p.id LIMIT 1`. Refunding the oldest charge is still arbitrary; being *deterministically*
arbitrary is what makes it testable and turns the leftover row into an identifiable unrefunded charge during
reconciliation instead of a coin flip between runs.

**Follow-up the same day: the invariant moved into the schema.** Everything above left "one succeeded
payment per order" as an emergent property — it held because the provider adapter deduplicated, and the
schema said nothing. That is the same arrangement this project keeps finding on the wrong end of: an
invariant maintained by whoever happens to be upstream, with nothing underneath it. A partial unique index,
`idx_payments_order_succeeded ON payments (order_id) WHERE status = 'succeeded'`, now refuses the second
charge outright. It is partial because declines are expected to repeat, and it survives every legitimate
sequence this system produces: decline-then-retry leaves one failed row and one succeeded one; a refund
INSERTs a `refunded` row and leaves the `succeeded` one intact; refund-then-rebuy is a new reservation and
therefore a new order.

`RecordWebhookEvent` names the resulting `23505` as `ErrDuplicateSucceededPayment` — the `ON CONFLICT`
arbiter covers `provider_payment_id` only, so a conflict on this index is genuinely a second charge rather
than a redelivery, and it must not be absorbed. The webhook answers **409**, not 400: the payload is
well-formed and correctly signed, it conflicts with state already held. `webhook_events_total{result=
"duplicate_payment"}` is the signal, and a non-zero value means money moved twice and only the provider can
put it back.

Two existing concurrency tests fire ten *distinct* succeeded charges at one order, so nine now come back
rejected. That was left as-is rather than rewritten: before the index those nine were silent no-ops (the
order had already left `pending_payment`), so the race each test exercises is unchanged — only the rejection
became explicit. Both gained an assertion that at most one succeeded row survives, which is what the index
actually promises.

`GetRefundableOrder` keeps its `ORDER BY p.id LIMIT 1` even though the index makes multiple matches
impossible, and the reason is specific rather than reflexive: a `CONCURRENTLY`-built index that fails
part-way is left INVALID and enforces nothing while goose still records the migration as applied — observed
on this project, documented in `docs/runbook.md` section 6. The ordering is what stands between that silent
state and a refund that picks differently on two runs.

**Deliberately not changed: a failed payment does not release stock immediately.** The reservation stays
`active` until its window lapses and the cleanup worker reclaims it, so the ticket returns within at most
`PAYMENT_TTL` rather than at once. Two costs are accepted: the stock sits idle during that window, and the
user cannot re-purchase in the meantime because their own `active` reservation blocks a new one. Immediate
release would mirror `recordRefundedPayment` and is safe to add — the `pending_payment` guard means an
out-of-order event cannot cancel a paid ticket — but the owner's judgement is that selling out is not the
binding constraint here, so the delay is not worth the extra path. Recorded so that a later reader finds a
decision rather than an oversight.

`GetRefundableOrder` also had no repository-level test at all, which is how the nondeterminism stayed a prose
note for so long. It has five now, including the two-payment case — and that one needed a second attempt to
be worth anything. The first version seeded both payments naturally and asserted the result was stable
across calls; it passed with the `ORDER BY` removed, because on a two-row table id order and heap order
coincide. The plan is a Bitmap Heap Scan, which yields heap order, so the test only has teeth once the
seeded row is given an id *below* the existing one, making the two orderings disagree. A test that passes
with the fix reverted is not a test.

---

## Decision 26: ZSET Position-Polling Queue for Cross-Instance Admission

### Context

Decision 19 externalized the FIFO queue's ordering, dedup, and crash-recovery state to Redis, but left
`WaitTurn` signaling as in-process Go channels, explicitly deferring multi-instance support to "replace
in-process channel signaling with Redis Pub/Sub." R-14 is that deferred item, and the roadmap's own
dependency graph (§4) makes it a hard prerequisite for Phase 3 (R-20, multi-replica deployment): shipping a
second API replica before this lands would starve users, not scale the system.

### Problem

`RedisQueue`'s dispatcher goroutine (`dispatchOnce`) pops the next token via `BLMOVE` and looks it up in
`q.waiters`, an in-process `map[Token]*waitEntry` populated by that same process's `Enqueue`/`WaitTurn`
calls. Running two API instances against one Redis list means each instance's dispatcher will eventually
`BLMOVE` a token the *other* instance's caller is blocking on — the local map lookup misses, and
`dispatchOnce`'s `entry == nil` branch silently discards it as "abandoned." The real caller, on the other
instance, hangs until its own request context times out. A structural side effect of the same design:
because the dispatcher only advances to the next token after the current one's `entry.done` closes (via
`Leave`, a 3×timeout safety net, or shutdown), the whole system processes exactly one admission at a time
regardless of instance count — "durable and horizontally scalable" from Decision 19's title was only half
true.

### Decision

Replace `RedisQueue`'s dispatcher + in-process waiter map with `RedisZSetQueue`
(`internal/queue/redis_zset_queue.go`), coexisting behind `QUEUE_ZSET_ENABLED` (default `false`) until a
later k6 A/B validation retires the legacy path — mirroring the existing `TracingEnabled`/`RateLimitEnabled`
toggle shape.

**Ordering**: `ZADD ticket:queue:v2:z <seq> <token>`, `seq` from `INCR ticket:queue:v2:seq` — a global
monotonic sequence, not per-process state.

**Admission**: `WaitTurn` polls its own `ZRANK` via a single atomic Lua script (`zsetAdmitScript`), at an
interval that adapts to how far from the front the token currently is (100ms near the front, up to 2s deep
in the queue). Admission requires **both** `rank < W` (fairness — you're within the admission window) **and**
live processing count `< W` (a hard concurrency cap via `ZCARD` on a second ZSET,
`ticket:queue:v2:processing`, scored by admission time). The second condition is not in the roadmap's
original one-line sketch (`rank < W` triggers admission via `ZREM`+`SET`) — rank alone does not bound
concurrency, because an admitted token leaves the waiting set immediately, letting the next batch satisfy
`rank < W` before the prior batch has even called `Leave`. Combining both conditions in one atomic script
gives an actual bound on how many callers can be concurrently attempting a reservation, not just a fairness
ordering.

**Self-healing, no reaper**: every admission attempt opportunistically garbage-collects both failure
directions before checking its own rank — `ZREMRANGEBYSCORE` lazily expires processing entries whose slot
TTL elapsed (crash *after* admission, replacing `recoverOrphans` entirely: no synchronous startup sweep), and
a bounded front-of-queue scan (`ZRANGE 0 gcBatch-1` + `EXISTS` on each candidate's liveness key) drops
waiting entries whose owner crashed *before* admission (a case `recoverOrphans` never handled either, since
it only ever inspected the processing list). Cleanup piggybacks on whoever polls next; nothing runs on a
timer.

**Zero background goroutines**: no dispatcher, no per-Enqueue auto-expiry goroutine. `WaitTurn`'s own poll
loop handles giving up on context cancellation inline, and `Close()` is just a `context.CancelFunc` call —
every in-flight poll independently selects on the same cancelled context, so there is no shared channel to
broadcast through and no dispatcher to join.

**Dual-instance validation**: `TestRedisZSetQueue_DualProcess_NoStarvation` re-execs the test binary as two
independent OS processes (`GO_WANT_QUEUE_WORKER=1` sentinel, the same idiom the Go stdlib uses for its own
`os/exec` tests) sharing one real Redis, and asserts no starvation, intra-worker FIFO order, and the hard
concurrency cap — all across genuinely separate processes, not two `Queue` objects in one Go runtime. This
deliberately does not build the docker-compose load-balancer + k6 dual-replica setup from R-14's original
acceptance criteria: this project's committed deployment target is R-20's k3s + kustomize, not
docker-compose + nginx, and standing up a throwaway load balancer now would likely be discarded when R-20
lands. That validation is deferred to the later k6 A/B task that also retires the legacy implementation.

### Rationale

- **Why polling, not Pub/Sub** (the path Decision 19 deferred to): Redis Pub/Sub is fire-and-forget — a
  message published while a subscriber is disconnected is lost permanently, so a polling fallback is required
  *regardless* of whether Pub/Sub is used. Adding Pub/Sub on top would mean maintaining three mechanisms
  (signal layer, polling fallback, cross-instance done-reporting) for a latency win measured in one polling
  interval. Pure polling with an adaptive interval is the simpler system for the same practical latency.
- **Why not sticky routing** (the other stopgap `runbook.md` documented): pinning a user's requests to the
  instance that admitted their token turns a code defect into an infrastructure constraint. A rolling update
  or HPA scale-down that kills that instance strands the waiter exactly the same way the original bug did —
  it doesn't fix starvation, it just narrows the window.
- **Why the admission window is looser than strict one-at-a-time, and why that's fine**: CLAUDE.md's
  architectural premise is that PostgreSQL's conditional `UPDATE` is the correctness gate against oversell;
  the queue is traffic shaping. `W` (`QUEUE_ADMISSION_WINDOW`, default 8) intentionally allows several
  concurrent reservation attempts instead of exactly one — a real throughput gain, not just a bug fix —
  because widening the gate cannot cause an oversell regardless of how wide it is.
- **Why two new TTLs instead of reusing `QUEUE_TIMEOUT`**: the old value was calibrated for a different
  design (dedup TTL + a 3×timeout dispatcher safety net). Legitimate waits in the new design can be much
  longer than 500ms (a deep queue polls at up to 2s intervals), so reusing it would evict still-waiting
  callers. `QUEUE_WAIT_LEASE_TTL` (6s, 3× the slowest poll tier) and `QUEUE_PROCESSING_SLOT_TTL` (10s,
  generous because a stuck holder only occupies one of `W` slots, not the system's only slot) are sized for
  their own failure modes.

### Trade-offs

- Polling increases Redis read volume versus a pushed signal; the adaptive interval keeps it bounded
  (far-back waiters poll every 2s, not continuously).
- Admission latency can add up to one polling interval versus the old dispatcher's immediate signal.
- `W > 1` means admission order is approximately FIFO, not strict — accepted per the rationale above.
- Both Lua scripts construct some key names dynamically inside the script rather than declaring every key via
  `KEYS[]`; this is only safe on a single-node Redis (`redis.NewClient`, confirmed in `cmd/api/main.go`), not
  `redis.ClusterClient`. A future Cluster migration would need to redesign these scripts.
- Dual-instance validation here is two real OS processes sharing Redis, not a full k6 run across two API
  containers behind a load balancer — R-14's original acceptance criteria's k6 item remains open, tracked
  against the later legacy-retirement task.
- The legacy `RedisQueue` and its 27 existing tests are untouched and still the default
  (`QUEUE_ZSET_ENABLED=false`); this decision does not yet retire anything, it adds a second, coexisting
  implementation.

### Outcome

`internal/queue/redis_zset_queue.go` (332 lines) implements `Queue` with zero background goroutines, down
from one dispatcher plus up to `maxSize` concurrent auto-expiry goroutines. 29 new test functions across
three files: `redis_zset_queue_test.go` (23, miniredis — general behavior ported from the legacy suite,
`FIFO_Order`/`Leave_UnlocksNext` re-run at `admissionWindow=1` to exercise the strict degenerate case,
crash-recovery tests replaced with self-expiry equivalents, plus new coverage for the hard concurrency cap,
dead-entry GC, never-waited lease expiry, the adaptive poll schedule, and a `goleak`-verified zero-goroutine
claim), `redis_zset_queue_integration_test.go` (4, real Redis), `redis_zset_queue_dualprocess_test.go` (2,
including the dual-OS-process starvation test). Two tests from the legacy suite have no analogue and were
not ported: `CrashRecovery_PartialKeys` (no multi-key recovery routine exists to test) and
`DispatcherRecoversFromPanic` (no dispatcher goroutine exists to panic) — the latter is a direct, concrete
instance of the "~200 lines of channel orchestration deleted" the roadmap anticipated. The decorator chain
(`MetricsQueue`, `TracedQueue`), `internal/service/reservation_service.go`, and
`internal/http/reservation_handler.go` needed zero changes, confirming the `Queue` interface was the correct
integration seam. Cross-instance starvation — R-14's actual target defect — is proven gone by two independent
OS processes exchanging admission fairly over one shared Redis with zero wait errors.

### Addendum (2026-07-10): legacy implementation retired

The k6 A/B this decision planned ("validate via k6 A/B, then retire the legacy path") ran on
2026-07-10 — see experiments.md "Legacy vs ZSET Queue A/B + Dual-Replica k6". At the same
1,333-VU load the ZSET queue produced +9% total RPS, **+98.6% successful reservations, 12× fewer
queue timeouts**, and passed the dual-replica acceptance (starvation = 0, oversell = 0, both
replicas served ~54/46). The legacy `RedisQueue` (dispatcher/BLMOVE) was removed the same day:
`redis_queue.go` and its two test files deleted; the package `TestMain` + real-Redis helpers +
goleak setup moved to `main_test.go`; `QUEUE_TIMEOUT` and `QUEUE_ZSET_ENABLED` config removed
(the ZSET parameters are now validated unconditionally); e2e's server harness switched to
`NewRedisZSetQueue`. `RedisZSetQueue` is now the only queue implementation, still behind the
unchanged `queue.Queue` seam. `ErrQueueFull` semantics survive retirement — both implementations
capped `waiting+processing` at `QUEUE_SIZE`.

### Addendum (2026-07-26): W is a global cap, so replicas do not add sell throughput

This decision established that the ZSET queue is safe across instances. It did not state what the
admission window costs, and the omission matters: **`QUEUE_ADMISSION_WINDOW` (W, default 8) bounds
concurrent reservation transactions for the entire system, not per replica.** All instances share
one Redis and one pair of ZSETs, and admission requires both `rank < W` (FIFO fairness) and
`ZCARD(processing) < W` (the hard concurrency cap). Two pods and forty pods both run at most 8
reservation transactions at any instant. `deploy/k8s/base/config.env` says as much — "GLOBAL cap
shared across all replicas … deliberately left unscaled" — but nothing in the architecture
documentation did, which left the project implicitly claiming a scalability it does not have.

**Why the cap is right.** Every reservation for a tier contends for one `ticket_stock` row. Past
the point where the row lock saturates, additional concurrency stops converting into throughput
and starts converting into lock waits, exhausted pool connections, and request timeouts. W is a
bulkhead: it turns "ten thousand callers pile onto a row lock and all time out" into "eight are
working, the rest hold a fair position in a queue with a known rank." That is the correct trade
for a single hot sale, and it is why the sellout runs show clean 409s instead of 5xx.

**What the cap costs.** Throughput ≈ W ÷ time-per-admitted-transaction. At the measured ~11ms per
create (experiments.md, "Single-Activity Hot Row"), that is `8 / 0.011 ≈ 727/s` in theory and
~480/s observed. Adding replicas moves neither number. Horizontal scaling buys availability and
read capacity here, not sell rate — raising W (and the database's ability to absorb it) is the
only lever, and the HPA in `overlays/prod` cannot help because the bottleneck is a lock, not CPU,
so utilisation never reaches its target.

**The real gap is not the cap, it is its granularity.** `Queue.Enqueue(ctx, userID)` has no
activity or tier dimension, and neither does the per-user `SETNX` dedup key. Ten activities own
ten independent `ticket_stock` rows that never contend with each other and could sell fully in
parallel — but they share one W and one FIFO. A single ten-thousand-person concert therefore
stalls sales for every unrelated event on the platform (cross-activity head-of-line blocking),
and a user queued for activity A is refused with 409 when trying to buy for activity B.

**Deliberately not fixed here**, because the shape of the fix depends on scale that this project
has not needed: key the queue per tier (`ticket:queue:v2:{tier}:z`) so W becomes a per-tier
budget, which removes the cross-activity coupling but does not raise the ceiling for one hot tier.
Raising *that* ceiling means removing the single hot row — sharding a tier's stock across N rows
with requests hashed to a bucket and cross-bucket borrowing on exhaustion — at the cost of
"tickets remaining" no longer being one query and needing periodic rebalancing. Both are recorded
as the honest answer to "how would this serve ten times the load", which is a better answer than
implying the current design already does.

One further ceiling, stated so it is not discovered by surprise: every queue operation targets a
single Redis key, so Redis Cluster cannot shard this workload, and Redis is a hard dependency —
when it is unavailable `Enqueue` fails outright and reservations stop, while the rate limiter
simultaneously degrades to a per-instance in-memory fallback whose effective limit becomes N times
the configured one.

---

## Decision 27: Switch Availability Check from Correlated COUNT(*) to Row-Local Counter (EvalPlanQual Stale-Snapshot Race)

### Context

`reservation_repo.go`'s conditional UPDATE for creating a reservation validated availability with a
correlated subquery — `total_quantity - confirmed_quantity - (SELECT COUNT(*) FROM reservations WHERE
activity_id=$1 AND status='active') > 0` — a deliberate choice over the row-local `active_reservations`
counter, on the stated premise that the counter might drift (the code comment at the time: "使用實際
reservation 行數而非計數器，避免計數器漂移造成超賣"). R-16 already scoped the counter switch as its own
roadmap item, explicitly gated behind first auditing all four counter mutation paths for drift — "先讓
counter 不再漂移，再切換" — specifically to avoid trading one oversell risk for another.

This surfaced sooner than R-16's own sequencing intended. While manually smoke-testing Decision 26 (R-14),
15 concurrent authenticated users racing for 3 tickets on `QUEUE_ADMISSION_WINDOW=2` produced 3×201, 11×409,
and **1×500** — the first time genuine concurrent HTTP writes to the same activity's `ticket_stock` row had
ever happened via the normal request path, because the legacy queue's dispatcher serialized all admission to
exactly one at a time, system-wide, as a side effect of its design (not an intentional safeguard). That
serialization had been accidentally shielding this exact SQL from concurrent execution.

### Problem

The 500 was `pq: new row for relation "ticket_stock" violates check constraint
"chk_ts_active_plus_confirmed_le_total"`. Reproduced **deterministically** (not timing-luck) with two `psql`
sessions and `pg_sleep`: T1 acquires the row lock via its UPDATE, holds it open, inserts its reservation, and
commits. T2, blocked on the same lock, unblocks post-commit and has its WHERE clause re-checked by
PostgreSQL's EvalPlanQual — but the *correlated subquery* against `reservations` reuses the pre-block
snapshot, not a fresh one. T2 passes a stale availability check, attempts to write a value that violates the
CHECK constraint, and Postgres correctly rejects that one transaction — no oversell ever occurred, but the
rejection fell through to a generic wrapped error → 500 instead of `ErrSoldOut` → 409. This was always
reachable via raw concurrent repo calls (exactly what `TestConcurrentCreateReservation_NoOverselling`'s 100
goroutines already do), but that test only asserts `active+confirmed <= total` and `successCount <=
totalTickets`, never the *error type* losing callers get — so it always passed regardless.

### Decision

Audited all four `active_reservations` mutation paths in `reservation_repo.go` before switching anything:

1. **Create** (+1): same transaction as the `reservations` INSERT; a failed INSERT rolls back the increment.
2. **Confirm** (`confirmTicketStock`, -1 active / +1 confirmed): same transaction as `reservations.status →
   'confirmed'`; guarded by `active_reservations > 0`, returning `ErrActiveReservationsDrift` on 0 rows.
3. **Cancel** (-1): same transaction as `reservations.status → 'cancelled'`; same drift guard.
4. **Expire, batch** (`ExpireReservationsBatch`, -N): `FOR UPDATE SKIP LOCKED` picks expired rows (the one
   CLAUDE.md-sanctioned use of SKIP LOCKED), transitions them to `'expired'`, groups by `activity_id`, and
   decrements by the exact per-activity count — all in the same transaction, same drift guard.

All four are correctly atomic with their corresponding `reservations.status` transition — none can move the
counter without the underlying row actually changing state. Confirmed `ReconcileCounters`
(`reservation_repo.go`) already exists and is already wired into `CleanupService`'s periodic tick (R-24, not
new), recomputing `active_reservations` from a ground-truth `COUNT(*)` and emitting
`counter_drift_reconcile_total` whenever it corrects anything.

With that audited, switched the WHERE clause to `(total_quantity - confirmed_quantity - active_reservations)
> 0` — referencing only columns on the row being updated. Verified the fix against the exact same
deterministic T1/T2 repro: the blocked transaction's re-check now correctly sees the fresh, post-commit value
of `active_reservations` (EvalPlanQual does re-fetch the row being updated itself — that was never in
question; only the cross-table subquery was stale), and returns 0 rows affected — a clean sold-out, not a
constraint violation.

### Rationale

- **Why this specific fix closes the race, not just hides it**: the staleness was specific to the *subquery*
  reading a different table. Removing the subquery removes the mechanism, not just the symptom — confirmed
  by re-running the identical repro against the new SQL and observing `UPDATE 0` instead of a constraint
  violation.
- **Why not `SELECT FOR UPDATE`/`FOR SHARE` on the `reservations` rows instead**: would force a fresh
  correlated read, but CLAUDE.md explicitly disallows `SELECT FOR UPDATE` in this hot path, and `FOR SHARE`
  carries the same blocking-read contention risk the conditional-UPDATE pattern exists to avoid. The
  counter-based fix needs no row locking beyond what the conditional UPDATE already does.
- **Why this doesn't need `SERIALIZABLE` isolation**: that would add serialization-failure retry handling
  project-wide for one query — a much larger change than the audited counter switch, unneeded here.
- **The safe-direction argument still holds**: if `active_reservations` ever reads too *high* (the only
  drift direction not already excluded by the audit above), the check becomes more conservative, not less —
  undersell, never oversell. `TestCreateReservation_DriftedCounterTooHigh_UndersellsNotOversells` (replacing
  the old `_NoOversellWithDriftedCounter`, which asserted the *opposite* direction using the now-removed
  `COUNT(*)` ground truth) covers exactly this.

### Trade-offs

- **Protection against negative counter drift moved out of `CreateReservation` itself.** The old
  `COUNT(*)`-based check was immune to `active_reservations` reading too *low* by construction — it never
  trusted the counter at all. That specific guarantee is now `ReconcileCounters`'s job (already running every
  `CleanupInterval` tick, not a new mechanism). If a *future* bug in one of the four audited paths ever
  introduces negative drift, `CreateReservation` would not catch it between reconcile ticks — a deliberate,
  documented bet that the four paths audited above are correct, not a claim that drift is now structurally
  impossible.
- **k6 before/after throughput comparison deferred.** `experiments.md:797` already measured this same
  COUNT(*)-vs-counter swap in isolation at 575× (51.21ms → 0.089ms); re-measuring it in this exact end-to-end
  path is left to the same follow-up validation task as R-14's deferred k6 dual-replica run, for the same
  reason — it's a performance validation activity distinct from the correctness fix itself.
- **Surfaced, unrelated test-infrastructure fix bundled in**: the new 500-goroutine single-activity stress
  test (R-16's own acceptance criterion) exhausted the test Postgres container's `max_connections=100`,
  because `testDB` had no pool bound and a temporary per-test bound left idle connections that ate into the
  next high-concurrency test's headroom. Fixed with one permanent `db.SetMaxOpenConns(50)` in this package's
  shared `TestMain`, mirroring production's `DB_MAX_OPEN_CONNS`.

### Outcome

`reservation_repo.go`'s `CreateReservation` no longer runs a correlated subquery per attempt, closing a
genuine (if previously unreachable via HTTP) concurrency bug: `TestCreateReservation_
ConcurrentBlockedUpdate_NoStaleAvailabilityCheck` is a permanent, deterministic (not timing-dependent)
regression test for the exact race, using the same blocked-transaction technique as the original `psql`
reproduction. `TestCreateReservation_HighConcurrency_SingleActivity_NoOversell` (500 goroutines, one
activity) is R-16's own stress-test acceptance criterion, passing with zero unexpected errors. All 30+
existing repository concurrency tests remain green; `TestCreateReservation_NoOversellWithDriftedCounter` was
replaced by `_DriftedCounterTooHigh_UndersellsNotOversells` to assert the direction the new design actually
still guarantees. R-16, originally scoped as Phase 2 work after R-14, landed in the same session once R-14's
own manual verification surfaced the concrete race it was meant to prevent.

### Addendum (2026-07-26): the same defect survived in `ReconcileCounters`, and oversold

This decision was written up as a fix to `CreateReservation`. It should have been written up as a **rule**.
`ReservationRepo.ReconcileCounters` — same table, same invariant, same cross-table-subquery-plus-target-row
shape — was never audited against it and carried the identical defect for four months.

**The statement.** The repair leg of the self-healing path read:

```sql
UPDATE ticket_stock ts
SET active_reservations = sub.actual_count
FROM (SELECT COALESCE(SUM(quantity),0) AS actual_count
        FROM reservations WHERE tier_id = $1 AND status = 'active') sub
WHERE ts.tier_id = $1 AND ts.active_reservations != sub.actual_count
```

Blocked on a concurrent `CreateReservation`'s row lock, EvalPlanQual re-reads the `ticket_stock` row but not
`reservations`, so the committed reservation stays invisible and a pre-create SUM is written back. The
counter lands *below* reality, which inflates `total - confirmed - active` and oversells. This is the
mirror of the case this decision originally fixed: there the stale read let the counter grow too large and
the CHECK constraint caught it; here it shrinks, and nothing catches it.

**Proven, not argued.** `TestReconcileCounters_ConcurrentBlockedUpdate_NoStaleRowCount` reproduces it
deterministically with the same blocked-transaction/`pg_sleep` technique this decision introduced. Seeded
with fixable drift (counter=1, real=0) on a 2-ticket tier: the blocker commits (counter=2, real=1), the
blocked repair writes back 0, two further callers are then both admitted, and the tier ends at **3 real
active reservations against `total_quantity = 2`**. `ReconcileCounters` returns `err=nil, failed=[]`
throughout. Reverting only the UPDATE reproduces the failure on demand; the test was canary-checked against
the old statement before being accepted as green.

**Why nothing caught it for four months.** Three separate guards were all structurally blind:

- **`chk_ts_active_plus_confirmed_le_total` bounds the counter from above only.** A counter written *too
  small* satisfies it trivially. The "the database physically cannot oversell" property this project claims
  holds against an inflated counter, not a deflated one.
- **The `!=` guard was an accomplice, not a safeguard.** Its stated purpose was "a tier that converged in
  between is a harmless no-op" — but the concurrent create is precisely what makes `2 != 0` true, so the
  guard fired exactly when it was most dangerous and stayed quiet when nothing was at stake.
- **Every `OVERSELL` assertion in `reservation_repo_test.go` was counter-based** (`active + confirmed >
  total`, read from `ticket_stock`). A defect that corrupts the counter reads clean through all of them:
  post-incident the counter says `2 + 0 <= 2` while three tickets are sold. The new test is the first in the
  suite to assert against **counted reservation rows** instead.

**The fix: compare-and-swap, not recomputation.** The detection query now reads the counter and the real sum
in one statement (one snapshot, so the pair is consistent) and the repair writes that value back only while
the counter still holds what it was paired with:

```sql
UPDATE ticket_stock SET active_reservations = $3
 WHERE activity_id = $1 AND tier_id = $2 AND active_reservations = $4
```

Every column in the `WHERE` belongs to the target row, so EvalPlanQual's re-check is evaluated against
current reality and a stale observation loses the CAS (0 rows) instead of being forced. A losing CAS is
dropped, not retried in-loop; the next cleanup tick re-observes. This trades one wasted tick under
contention for the guarantee that the counter is never pushed below reality — and a temporarily high
counter undersells, which is the safe direction.

`SELECT ... FOR UPDATE` on the stock row before computing the sum would also be correct and would converge
in a single tick, but it takes a lock on the hottest row in the system from a background job, and this
codebase's whole idiom for stock mutation is the lock-free conditional UPDATE where zero rows means "the
precondition no longer holds." CAS keeps the repair path consistent with that idiom.

Two things were fixed alongside. The `WHERE` now addresses `ticket_stock` by its full composite primary key
`(activity_id, tier_id)` rather than the non-leading `tier_id` alone, and the removal of the per-tier
subquery eliminates one sequential scan of `reservations` per drifted tier outright. The detection query's
own aggregate is now backed by `idx_reservations_active_by_tier`, a partial index on
`reservations (activity_id, tier_id) WHERE status = 'active'` — without it the self-healing path would
exceed its own `CLEANUP_RUN_TIMEOUT` once the table grows, and drift would stop ever being repaired.

**The generalized rule, stated so it can be applied rather than rediscovered:** any UPDATE that can be
blocked by a concurrent writer must derive both its `SET` value and its `WHERE` predicate from the target
row's own columns. When a value genuinely has to come from another table, read it and the target row's
current value in the same statement, then write it back under a compare-and-swap on that value.

Every writer of `ticket_stock` was audited against that rule at the time of this addendum:

| Writer | Shape | Verdict |
|---|---|---|
| `CreateReservation` | `active_reservations + $n`, guard `total - confirmed - active >= $n` | relative, row-local — safe (this decision's original fix) |
| `confirmTicketStock` | `confirmed + $n / active - $n`, row-local guards | relative, row-local — safe |
| `releaseConfirmedTicketStock` | `confirmed - $n`, guard `confirmed >= $n` | relative, row-local — safe |
| `CancelReservation`, `ExpireReservationsBatch` | `active - $n`, guard `active >= $n` | relative, row-local — safe |
| `ActivityRepo.UpdateTier` | `total_quantity = $n` (absolute) | absolute, but `$n` is an admin request parameter, not a read of another table; the CHECK rejects capacity shrinks that would break the invariant (`23514` → `ErrTierCapacityViolation`). No stale-read surface. |
| `ReconcileCounters` | `active_reservations = $n` (absolute) | **the one true cross-table overwrite** — now CAS-guarded |

The two data-modifying-CTE updates in `ExpireReservationsBatch` were checked too and are unaffected: the
reservations leg only touches rows the same statement already locked via `FOR UPDATE SKIP LOCKED`, and the
orders leg writes a literal (`'expired'`) under a row-local `status = 'pending_payment'` guard, so neither
derives a written value from a stale read of another table.

---

## Decision 28: In-Process TTL Cache for RequireActive's User-Status Check

### Context

`RequireActive` middleware queried `users.status` from Postgres on every authenticated request
(`middleware/auth.go:101`, `UserRepo.GetUserStatus`). Under sustained concurrent traffic this is a fixed
per-request DB round trip purely for ban enforcement — the request's actual work (reservation, order, etc.)
needs no other read from `users` at all. R-15 was scoped to reduce this load without weakening ban
enforcement below an explicit, stated bound.

### Problem

Cutting the check outright isn't an option: it's the mechanism that makes a ban take effect on a user's
*next* request rather than only at their next login (JWT tokens carry no live status and are not
re-validated against the DB elsewhere in the request path). Any fix has to keep the "banned users get
rejected promptly" property, just make "promptly" bounded and explicit rather than "on literally every
request."

### Decision

Added `UserStatusCache` (`internal/http/middleware/status_cache.go`), a decorator satisfying the same
`UserStatusChecker` interface `RequireActive` already depends on — `RequireActive`'s own code and tests are
untouched; only the concrete implementation passed to it at construction time changes (`cmd/api/main.go`).
Shape mirrors the existing `RateLimiter` (map + mutex + injectable clock + background cleanup goroutine),
with one deliberate divergence: `RateLimiter.Allow` holds its lock for its whole body because it's pure
arithmetic, but `GetUserStatus` on a cache miss has to perform a real DB round trip — the lock is released
before that call and re-acquired only to read/write the map, so concurrent misses for different users never
serialize behind each other.

TTL defaults to 30s (`AUTH_STATUS_CACHE_TTL`, `config.go`), the shorter end of the roadmap's stated 30–60s
range. Cache hits/misses are counted via `auth_status_cache_total{result}`. Errors from the wrapped checker
— including `ErrUserNotFound` — are never cached, so a transient DB blip or a not-found lookup is always
retried on the next request rather than being pinned for a full TTL.

The three in-transaction ban re-checks in `reservation_repo.go` (`CreateReservation`, `ConfirmReservation`,
`Checkout`) are unchanged. They are what actually bounds the blast radius of a stale cache read: a banned
user can still pass `RequireActive` for up to `AUTH_STATUS_CACHE_TTL`, but every write path re-verifies
status inside its own transaction before mutating `ticket_stock`/`reservations`/`orders`, so no state change
is ever caused by a stale cache entry.

### Rationale

- **Passive TTL expiry, not active invalidation.** `BanUser`/`UnbanUser` (`user_handler.go`) do not notify
  other instances. The roadmap explicitly frames Redis pub/sub invalidation as an optional bonus, and the
  SLO this decision commits to — "ban takes effect within ≤ `AUTH_STATUS_CACHE_TTL`" — is already satisfied
  by TTL expiry alone. Pub/sub would only improve the common-case latency, not the worst-case bound (a
  missed/late pub/sub message still falls back to the same TTL), so it would add a new failure surface
  (subscribe/reconnect handling, message-loss recovery) without changing the actual guarantee being made.
- **In-process map, not Redis.** Each instance caching independently is acceptable specifically because the
  SLO is stated per-instance-tolerant from the start; a shared Redis-backed cache would trade a Postgres
  round trip for a Redis one without changing the fundamental shape of the problem, for a check this cheap.
- **No `singleflight`/stampede protection for concurrent misses on the same just-expired key.**
  `golang.org/x/sync` is only an indirect dependency today; pulling in `singleflight` would make it direct
  for a problem the roadmap's 30–60s/per-instance framing already treats as acceptable — a handful of
  redundant, self-healing reads in a narrow race window.
- **Errors uncached, not error-TTL'd separately.** Byte-for-byte identical behavior to pre-R-15 on every
  error path was preferable to inventing a second TTL policy for a case (DB blip, deleted user) the roadmap
  never asked to optimize.

### Trade-offs

- **The SLO is a ceiling, not a guarantee of freshness.** A ban can take up to `AUTH_STATUS_CACHE_TTL` to be
  observed by `RequireActive` on a given instance — this is the explicit, accepted cost of the DB-load
  reduction, not an oversight. `runbook.md` states it as an operational fact for whoever bans a user next.
- **Read-path leniency, write-path strictness are asymmetric by design.** A stale-active banned user can
  still, e.g., list activities or view their own profile through the cache window; they cannot
  create/confirm/checkout a reservation, because those paths never consult the cache at all. This asymmetry
  is the whole point — see Context above — not a gap.
- **Same problem, deliberately separate solution, as R-26.** JWT role/claims freshness (`RequireAdmin`
  trusts the JWT's `role` claim until token expiry, with no cache or re-check at all today) is the same
  "authentication state can be stale" shape, but R-26 is scoped independently — this decision does not
  attempt to solve JWT revocation.

### Outcome

`internal/http/middleware/status_cache.go` + `status_cache_test.go` (8 cases): miss→hit transition, TTL
expiry, the core SLO proof (`TestUserStatusCache_StaleWithinTTL_ThenFreshAfterBanAndExpiry`), errors never
cached, per-user isolation, concurrent-safety under `-race`, metric increments, and
`TestUserStatusCache_RequireActive_StaleActivePassesThenForbiddenAfterTTL` — the middleware-composed test
that most directly matches the roadmap's acceptance-criteria wording. The existing
`TestCreateReservation_BannedUser` / `TestConfirmReservation_BannedUser` / `TestCheckout_BannedUser`
repository tests needed zero changes, since the in-tx checks they exercise are entirely independent of this
cache — together these two test groups prove the full acceptance criterion without a single end-to-end
test, which was ruled out on inspection: `RequireActive`'s middleware-level rejection and all three in-tx
`ErrUserBanned` rejections map to the identical HTTP 403, so no HTTP-level test could distinguish which
layer actually blocked a given request. k6 before/after results: see `experiments.md`, "RequireActive TTL
Status Cache — Auth Throughput and DB Load (R-15)".

---

## Decision 29: Kustomize + Single-Node k3s Deployment, Postgres/Redis Outside the Cluster

### Context

The only deploy artifact through Phase 2 is docker-compose (`docker-compose.yml`) — no resource
requests/limits, and its healthcheck targets the shallow `/healthz` (liveness-only, zero dependency checks)
rather than `/readyz` (pings Postgres then Redis, `internal/http/health_handler.go:44-54`). R-14's ZSET
position-polling queue redesign already removed the structural blocker to running more than one API
instance — the dual-replica compose validation (`docker-compose.dual.yml`, Decision 26's Addendum) proved
starvation=0/oversell=0 with 2 replicas sharing one Redis + one Postgres. Phase 3 needs an actual
multi-replica deployment target to build on top of that proof, plus the operational primitives
(resource-bounded pods, dependency-aware readiness, self-healing) compose was never designed to provide.

### Problem

Choosing among Helm/ArgoCD/EKS/managed or in-cluster Postgres vs. plain manifests + kustomize + single-node
k3s + Postgres/Redis kept outside the cluster, for a single-operator, single-cluster, portfolio-scale
system with no external chart consumers and no team to coordinate a GitOps workflow with.

### Decision

`deploy/k8s/base` (Namespace, Deployment ×2, two Services — `ticket-api` for the Ingress and a separate
`ticket-api-metrics` mirroring `main.go`'s own ":9090, not exposed on public API" comment — Ingress, PDB,
ConfigMap) + `overlays/{dev,prod}` (dev = local kind validation target; prod = aspirational real-VPS
target, not exercised by this task since this repo has no git remote configured and no image has ever
been pushed to ghcr.io). Postgres and Redis stay outside the cluster in both cases.

Database migrations run via a **one-shot Kubernetes Job** (`base/migrate/migrate-job.yaml`) that completes
before the Deployment rolls out, not via the image's own `docker-entrypoint.sh` (which unconditionally runs
`goose up` before `exec /app/server` on every container start). The Deployment's pods instead override
`command: ["/app/server"]`, bypassing that entrypoint entirely — otherwise 2 replicas starting
simultaneously (initial rollout, or any coordinated restart) would race to apply the same brand-new
migration concurrently, and goose CLI's locking behavior under that race is unverified in this codebase.
The Job reuses the same image and mirrors `docker-compose.yml`'s `migrate-test` service's existing
command-override pattern (`entrypoint: ["/app/goose", "-dir", "/app/migrations", "up"]`) rather than
inventing a new one. Because `batch/v1 Job.spec.template` is immutable after creation, the deploy procedure
unconditionally runs `kubectl delete job ticket-migrate --ignore-not-found` before every `kubectl apply`.

Secrets are populated via kustomize's `secretGenerator`, reading a gitignored per-overlay `secrets.env`
(mirroring the repo root's existing `.env`/`.env.example` split). Implementation surfaced a real kustomize
constraint that reshaped the file layout: the default load restrictor only allows a kustomization to load
loose files (including generator `envs:` sources) from in or below its own directory — a *directory*
reference to another kustomization root (e.g. `overlays/dev/kustomization.yaml`'s `resources: [../../base]`)
is exempt and can point anywhere, but a bare file reference like `../../secrets.env` is not, no matter how
the directories are nested. Since the migrate Job needs to run as its own separate, standalone kustomization
apply (see below) but must read the same `secrets.env` as the main overlay, Secret generation was pulled
out into its own small sub-kustomization (`overlays/{dev,prod}/secret/`) that both the main overlay and the
`migrate/` sub-kustomization reference as a directory resource — giving both builds the byte-identical
`ticket-secrets` Secret from one physical file, with no duplication and no drift risk.

Because `kubectl apply -k` applies everything in a single kustomization in one shot — there is no built-in
"apply this, wait, then apply that" ordering primitive without a controller (Helm hooks, ArgoCD sync waves,
Flux `dependsOn`), all of which this decision already rejects — the migrate Job is applied via its own
separate, standalone `overlays/{dev,prod}/migrate/` kustomization (Namespace + Job + the shared `secret/`),
built and applied first, waited on via `kubectl wait --for=condition=complete`, and only then is the main
overlay applied. This is a documented manual procedure (new `make k8s-*` targets), not automation — full CI
wiring is R-21's scope — but it is precise enough that lifting it into a CI step later is mechanical.

### Rationale

- **No external chart consumers.** Templating cost (Helm) exceeds its value when nobody outside this
  project consumes the chart.
- **A GitOps controller is pure overhead for one operator, one cluster.** ArgoCD/Flux exist to coordinate
  multi-environment, multi-operator drift reconciliation; neither applies here.
- **Self-managed stateful Postgres on Kubernetes is an operational trap.** Operator learning curve,
  backup/failover complexity, with no upside for either a demo or practical use at this scale — Postgres
  and Redis stay on the VPS's docker-compose (or a managed service), same as Prometheus/Grafana will when
  R-24 adds them.
- **The migrate Job removes a real, unverified assumption** (goose CLI's concurrent-run locking behavior)
  rather than accepting it silently. Two replicas starting together is not a hypothetical — it's the exact
  shape of an initial rollout.
- **Deliberate right-sizing, stated plainly, is more senior-engineer than stacking buzzwords** — fewer
  résumé keywords is an accepted, explicit cost, not an oversight.

### Trade-offs

- **Manual deploy procedure until R-21.** `make k8s-migrate` then `make k8s-deploy`, in that order, by hand
  (or via CI once R-21 lifts this) — no automatic ordering enforcement beyond the Makefile.
- **`disableNameSuffixHash: true`** (used throughout, to keep `ticket-config`/`ticket-secrets` names stable
  across the split builds) gives up kustomize's usual "config changed → new hash → new pod-template hash →
  automatic rolling restart" idiom. A config or secret change requires an explicit
  `kubectl rollout restart deployment/ticket-api` afterward.
- **Not every number in `base/config.env` carries the same evidence.** `DB_MAX_OPEN_CONNS=45` is a real,
  k6-validated per-replica DB pool budget (N=2 replicas, `(max_connections-headroom)/N = 45`, R-18) and the
  container's `resources.requests/limits` (100m/128Mi requests, 500m/256Mi limits) are a reasonable starting
  point that has not been swept the same way — worth a future resource-sizing pass mirroring R-18's method.
- **The `secret/` sub-kustomization split (and the `migrate/` two-phase apply generally) is real, working
  complexity that exists specifically because no GitOps controller is in play.** It is small and contained
  to a handful of files, but it is a genuine cost of this decision, not a free lunch.
- **Fewer résumé keywords** (no Helm/ArgoCD). If a real future need appears, migrating a kustomize base to
  either is comparatively cheap.
- **`overlays/prod` is aspirational.** This repo has no git remote configured and no image has ever been
  pushed to `ghcr.io` — the prod overlay is structurally complete and kustomize-builds cleanly, but has
  never been applied to a real cluster.

### Outcome

Validated end-to-end on a local `kind` cluster (not a real k3s VPS — this repo has no git remote and no
image has ever reached `ghcr.io`, so `overlays/dev` was built with a locally-built `ticket-system:local`
image loaded directly into `kind`, standing in for the real deployment target): `host.docker.internal`
resolved correctly from inside cluster pods with zero extra kind configuration (Docker Desktop's default
DNS behavior extends to kind's node containers unmodified); the migrate Job reached the host's
docker-compose Postgres and reported `no migrations to run: current version 20260710084116`; both
`ticket-api` replicas reached `2/2 Ready` with `/readyz` passing (confirming live Postgres+Redis
reachability from inside the pods, not just at image-build time).

Both of this decision's acceptance criteria were exercised for real, not just asserted: (1) an in-cluster
probe hit `ticket-api`'s Service DNS every 0.2s across a `kubectl delete pod` on one of the two replicas —
`TOTAL_FAIL=0` across 150 requests, with the Deployment self-healing back to 2/2; (2) a 60-second in-cluster
k6 run of `loadtest/smoke.js` spanned a full `kubectl rollout restart` — `checks: 100.00% (336/336)`,
`http_req_failed: 0.00% (0/338)`, exit code 0. Side discovery during verification: `loadtest/smoke.js`'s
`register` check asserted status `200`, but `POST /v1/register` returns `201` (the same class of stale
check R-18 already fixed in `loadtest/load.js` — this sibling file had never received the same fix) — left
uncorrected it would have permanently capped the checks summary below 100% regardless of deployment
correctness, so it was fixed alongside this work.

See `docs/runbook.md` "Kubernetes Operations" for the operational procedure and failure-mode table, and
`deploy/k8s/` for the manifests themselves.

---

## Decision 30: DB-Backed Rotating Refresh Tokens + Unified Auth-State Cache for Role Freshness (R-26)

### Context

`RequireAdmin` (`middleware/auth.go`) trusted the JWT's `role` claim for the token's entire life; with
`JWT_EXPIRY` previously defaulting to 24h, a demoted admin kept admin access for up to a day after being
demoted, with no revocation path at all. Decision 28 (R-15) explicitly reserved this problem for R-26:
"JWT role/claims freshness ... is the same 'authentication state can be stale' shape, but R-26 is scoped
independently — this decision does not attempt to solve JWT revocation." This decision is that follow-up;
Decision 28 itself is unmodified.

### Problem

Two coupled gaps: (1) no session-termination mechanism existed at all — a leaked, or now-invalid
(banned/demoted), JWT stayed fully valid for its whole TTL; (2) `RequireAdmin` never re-checked role
against the DB, so shortening the access-token TTL alone would not close "demoted admin keeps admin"
within an already-live token's window.

### Options Considered

- **Stateless second JWT for the refresh token vs. a DB-backed opaque token.** Rejected the stateless
  route — making a JWT revocable requires a DB-side blacklist anyway, which is strictly more machinery
  than letting the token itself be a DB row.
- **bcrypt-hash vs. SHA-256-hash the refresh token at rest.** Rejected bcrypt: it salts per call, so the
  same input hashes differently each time, which breaks the indexed equality lookup
  (`WHERE token_hash = $1`) rotation needs. The raw token is already a 256-bit random secret, not a
  low-entropy human password, so a fast deterministic digest is both sufficient and necessary.
  `internal/repository/refresh_token_repo.go`'s `hashToken`/`generateToken`.
- **A single cross-table conditional `UPDATE ... FROM users u WHERE ...`** (one round trip: rotate +
  ban-check + fetch role) **vs. a self-contained conditional UPDATE plus a separate plain SELECT.**
  Rejected the cross-table form. Decision 27 already found, in this exact codebase, that a WHERE clause
  referencing another table's data inside a conditional UPDATE is not safely re-evaluated by EvalPlanQual
  under lock contention. A `... FROM`-join WHERE clause is the same class of risk (cross-table data read
  inside the re-checked WHERE), even though the SQL construct differs from Decision 27's correlated
  subquery. `RotateToken` (`refresh_token_repo.go`) instead keeps its conditional UPDATE
  self-contained — WHERE only on `token_hash`/`used_at`/`revoked_at`/`expires_at`, all columns of the row
  being updated — and does the users-table ban/role read as a separate, ordinary `SELECT` afterward.
- **Full theft-response (revoke every active token for the user) vs. simple rotation (reject only the
  reused token) on reuse detection.** Chose full revocation: the marginal cost is one more `UPDATE`
  reusing the exact same `revokeRefreshTokensTx` free function ban/demotion already need, and the schema
  (`family_id`) supports either policy, so this was a pure behavior choice, not a schema one.
- **Extend `UserStatusCache` into a combined auth-state cache vs. a wholly separate `RoleCache`.** Chose
  extension (below) — both fields come from the same `users` row and the same query, so a second cache
  would either double the DB round trips on a cold miss or need to coordinate with the first cache
  anyway.
- **A separate `refresh_token_events` audit table vs. a `revoked_reason` column on the row itself.**
  Rejected the separate table — no current requirement for full event-replay history; the column is
  sufficient and matches "write only the minimum code needed."

### Decision

- New table `refresh_tokens` (`migrations/20260712084221_create_refresh_tokens_table.sql`): opaque
  256-bit token, SHA-256-hashed at rest (`token_hash UNIQUE`); `family_id` groups a whole rotation chain;
  `rotated_from` is an audit-only self-FK to the token it replaced; `used_at`/`revoked_at` are separate
  nullable timestamps (normal lifecycle vs. administrative/security event); `revoked_reason` is a
  CHECK-constrained enum (`ban`, `demotion`, `logout`, `reuse_detected`) following this codebase's
  established "widen the CHECK later" pattern for extending enums cheaply.
- `internal/repository/refresh_token_repo.go` (new file): `Create` (login), `RotateToken` (the atomic
  three-statement rotation described above), `RevokeOne` (logout), `RevokeAllForUser` (standalone
  ban/demotion revocation), the cross-file free function `revokeRefreshTokensTx(ctx, tx, userID, reason)`
  (called from `user_repo.go`'s transaction, mirroring `confirmTicketStock`/`releaseConfirmedTicketStock`
  being called from `payment_repo.go`), and `DeleteExpiredBefore` for the retention sweep.
- `internal/repository/user_repo.go` gained `BanUserAndRevokeTokens` (ban + revoke-all in one
  transaction; `UserHandler.BanUser` now calls this instead of bare `UpdateUserStatus`) and
  `UpdateUserRole` (promote/demote; an admin→user transition revokes all of the user's active refresh
  tokens in the same transaction, user→admin revokes nothing). A new admin endpoint,
  `POST /v1/users/{id}/role`, exposes the latter — mirroring the existing `/users/{id}/ban` shape exactly
  (self-action guard, 204, the same `errors.Is` mapping) — since without it, "revoke on demotion" would
  have no real trigger to hang off.
- `middleware/status_cache.go` → `middleware/auth_state_cache.go`: `UserStatusCache` →
  `AuthStateCache`, caching `(status, role)` together from one query; `UserStatusChecker` →
  `AuthStateChecker` (`GetUserAuthState(ctx, id) (status, role string, err error)`); `UserRepo.GetUserStatus`
  → `UserRepo.GetUserAuthState` (single `SELECT status, role FROM users WHERE id = $1`).
  `RequireAdmin` changed from a bare middleware function to `RequireAdmin(checker AuthStateChecker) func(...)`,
  checking the checker's role instead of `AuthenticatedUser.Role` (the JWT claim, now display-only — see
  `GetMe`, which still reads the claim and is deliberately left alone since nothing authorization-relevant
  depends on it anymore). `main.go` wires the *same* `AuthStateCache` instance into both `RequireActive`
  and `RequireAdmin`, so a request that passes through both on the admin route group costs one underlying
  DB call, not two.
- `internal/http/auth_handler.go`: `Login` now also calls `RefreshTokenRepo.Create` and returns
  `access_token`/`refresh_token` alongside the existing `token` field (kept as a deprecated alias, not
  removed — additive, not a breaking contract change). New `Refresh` (rotates, uniform 401 on every
  rejection reason) and `Logout` (revokes the presented token, 204 whether or not a row existed) handlers,
  both public routes (`/v1/refresh`, `/v1/logout`) — a refresh token, not a Bearer access token, is a
  request's proof of identity here.
- `internal/service/refresh_token_cleanup.go` (new file): a `DBStatsCollector`-shaped periodic sweep
  (`DELETE FROM refresh_tokens WHERE expires_at < now() - retention`), deliberately not folded into
  `CleanupService` (a different domain: reservation expiry, with its own batching/drift-reconciliation
  concerns unrelated to auth-token hygiene).
- `JWT_EXPIRY` default changed from `24h` to `15m` (`config.go`) — the one behavioral change in this
  decision that is not purely additive for an existing deployment with no explicit override.

### Rationale

SHA-256 not bcrypt (indexed lookup, not slow-hash, is what a high-entropy secret needs); DB-backed not
stateless (revocability was the literal requirement); one combined cache not two (same row, same query,
avoids duplicated machinery and duplicated DB round trips on a miss); rotation kept as a self-contained
UPDATE plus a plain SELECT, not a cross-table `UPDATE ... FROM`, specifically because this codebase has
already paid once for the opposite assumption (Decision 27); the three in-transaction ban re-checks in
`reservation_repo.go` (`CreateReservation`, `ConfirmReservation`, `Checkout`) are untouched and remain the
real backstop against stale auth state, exactly as Decision 28 established.

### Trade-offs

- **A 15-minute access TTL means a continuously-active session now needs ~96 `/refresh` calls/day
  to stay logged in (24h ÷ 15m), where the old 24h TTL needed zero** — there was no refresh concept
  before, so this isn't "4x more traffic" (an arithmetic error in this decision's first draft) but a
  new, if individually cheap, request pattern. **Now measured, not left as an estimate**: k6 against
  a host-binary build (see `docs/experiments.md`, "POST /v1/refresh Throughput, Latency, and DB Load"):
  100 VUs/5m paced — 896.5 req/s, p99 36.76 ms, 0 failures across 278,539 calls; 200 VUs/30s burst —
  2,138.5 req/s, p99 205.1 ms, still 0 failures, with the DB connection pool (default 50) visibly
  saturated (93,470 wait events) but degrading into latency, not errors — the same bottleneck class
  R-18 already identified for the reservation path, not something new this feature introduced.
- **Revoking refresh tokens does not revoke an already-issued, not-yet-expired access token.** Residual
  exposure after a ban or demotion is bounded at ≤15m (down from ≤24h) — the explicit, accepted goal, not
  an oversight, mirroring Decision 28's "ceiling, not guarantee" framing. `runbook.md` states this
  plainly for whoever bans or demotes a user next.
- **A narrow, bounded (not zero) race exists between a token rotating and a ban's revoke-all sweep.**
  `RotateToken`'s post-rotation status check commits the `used_at` mark even on a `banned` rejection
  specifically so a token that survives this race is dead on its very next use — the worst case is one
  inert token, not indefinite exposure. Closing it to exactly zero would need `SELECT ... FOR UPDATE` on
  the `users` row during rotation, serializing rotation against ban/demote; not done, since it is the same
  class of tool CLAUDE.md already steers away from for reservation creation, and the bounded outcome was
  judged sufficient. `TestConcurrentRotateAndBan_SurvivingTokenIsDeadOnNextUse`-equivalent coverage is
  `TestRotateToken_BannedUser_NoRotation` in `refresh_token_repo_test.go`, which asserts the token stays
  dead even after the user is later unbanned.
- **Touching Decision-28-shipped code** (`status_cache.go`'s rename and `RequireAdmin`'s signature) **for
  a differently-numbered roadmap item** is a deliberate, explicitly-flagged exception — justified by the
  roadmap's own instruction that R-26 and R-15 "pair" and share one design.
- **No "don't demote/ban the last admin" guard** on either `UpdateUserRole` or the pre-existing `BanUser`
  — an admin can still ban or demote every other admin down to zero. Not a new class of risk introduced
  by this decision (it mirrors `BanUser`'s own pre-existing, unaddressed gap), but worth naming rather
  than leaving implicit.
- **The `refresh_tokens` table grows without bound absent the cleanup sweep** — mitigated to an
  hourly-bounded window by `RefreshTokenCleanup`, not eliminated; `REFRESH_TOKEN_RETENTION` (default 30
  days past expiry) is an untuned starting value, not empirically sized the way `DB_MAX_OPEN_CONNS` was
  (R-18).

### Outcome

New: `migrations/20260712084221_create_refresh_tokens_table.sql`; `internal/repository/refresh_token_repo.go`
+ `refresh_token_repo_test.go` (13 cases, including the concurrency-critical
`TestConcurrentRotateToken_SameToken_OnlyOneWins` — N goroutines racing to rotate the same still-valid
token, exactly one wins); `internal/service/refresh_token_cleanup.go` + its test (3 cases). Modified:
`middleware/auth.go` and `auth_state_cache.go` (renamed from `status_cache.go`) plus their tests, including
`TestRequireAdmin_StaleAdminClaim_ButDemotedInDB_Forbidden` (the most direct proof of this decision's
acceptance criterion: JWT claims admin, checker says user, request is forbidden) and a test proving
`RequireActive`+`RequireAdmin` on one request share a single underlying checker call; `user_repo.go` (+2
methods, +5 test cases) and `user_handler.go` (+1 endpoint, +7 test cases); `auth_handler.go` (+`Refresh`
+`Logout`, +14 test cases across both plus `Login`'s new fields); `cmd/api/main.go`, `config.go` (+3 new
vars, +5 test cases, +2 for the changed `JWT_EXPIRY` default), `.env`/`.env.example`. End-to-end proof
through the real HTTP stack (not just unit/integration): `TestE2E_RefreshToken_RotatesAndOldTokenRejected`
(login → refresh → new access token works → reused old refresh token gets 401) and
`TestE2E_DemotedAdmin_LosesAdminAccess` (a second admin demotes a target admin via the new endpoint; the
target's still-unexpired access token is then rejected by an admin-only route) in `e2e/e2e_test.go`. All
of `go build ./...`, `go vet ./...`, and the full test suite (unit, integration against the real
`ticketdb_test` database, and e2e) pass. `golangci-lint` (v1.64.8, the CI-pinned version, cannot run
locally — see Rationale addendum below; v2.12.2 run instead) reports zero findings introduced by this
decision (all 27 pre-existing issues it flags elsewhere in the repo predate this change). A k6 load
characterization of `/v1/refresh` (100% success at both 100-VU paced and 200-VU burst profiles; see
`docs/experiments.md`) was added after initial shipment, closing the gap noted in Trade-offs and
correcting that section's original "~4x" arithmetic error.

**Addendum (2026-07-12): tooling discovery, unrelated to this decision's own code.** Verifying this
decision surfaced two pre-existing environment issues, neither introduced here: (1) `golangci-lint`
v1.64.8 — the exact version `.github/workflows/ci.yml` pins — refuses to run against this module at
all ("the Go language version (go1.23) used to build golangci-lint is lower than the targeted Go
version (1.24.0)"), since that release was itself compiled with go1.23.4; whether CI's own runners
hit the same failure wasn't verified here (out of scope for this decision), but the mismatch is real
and worth checking independently. (2) The checked-in `.golangci.yml` declares `version: "2"` (the
schema marker for golangci-lint v2's config format) but still lists `gofmt` under `linters.enable`,
which is v1-style — v2 requires formatters like `gofmt` under a separate `formatters:` block, so the
file is presently valid for neither v1 nor v2. `golangci-lint migrate` (run against a scratch copy,
repo file untouched) confirms the correct v2 shape moves `gofmt` to `formatters.enable` and drops the
now-default-on `errcheck`/`govet`/`staticcheck`/`gosimple`/`unused` from the explicit list. Not fixed
here — `.golangci.yml`/the CI pin are shared, unrelated infrastructure, out of scope for a JWT
feature — but flagged so it isn't mistaken for something this decision broke.
