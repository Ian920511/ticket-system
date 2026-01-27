# Ticket System

A high-concurrency ticket ordering system demo.

## Goals
- Explore correctness under concurrency
- Compare pessimistic vs optimistic locking

## Tech Stack
- Go
- PostgreSQL
- Docker Compose

## Current State
- Oversell reproduced
- Correctness fixed at DB level
- Optimistic concurrency control implemented
- Implemented minimal in-memory queue to regulate order traffic

See docs/ for detailed engineering decisions.
