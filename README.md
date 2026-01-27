# Ticket Ordering System

This project explores the design and trade-offs of a high-concurrency
ticket ordering system, focusing on correctness, performance, and
system stability under extreme load.

---

## Problem

Naive order processing under concurrent requests can lead to ticket
overselling and unpredictable latency.

---

## Approach

The system was built iteratively using a failure-driven approach:

1. **Reproduce Oversell**
   - Demonstrated overselling under concurrent requests

2. **Correctness at Database Level**
   - Pessimistic locking to serialize access
   - Optimistic concurrency control using conditional updates

3. **Performance Measurement**
   - Benchmarked pessimistic vs optimistic locking
   - Compared throughput and tail latency

4. **System Boundary: Queue**
   - Introduced a minimal queue gate to regulate traffic
   - Demonstrated significant tail latency reduction under high load

5. **Final Safety Net**
   - Enforced database-level constraint to guarantee inventory invariants

---

## Key Learnings

- Correctness must be established before performance optimization
- Optimistic concurrency scales better under contention
- Queueing improves system stability by shaping traffic, not increasing capacity
- Database constraints are essential as a final line of defense

---

## Tech Stack

- Go
- PostgreSQL
- Docker
- hey (load testing)

---

## Documentation

- `docs/decisions.md` — engineering decisions and trade-offs
- `docs/experiments.md` — reproducible performance experiments
