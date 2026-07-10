# Ticket System — Runbook

Operational guide for deploying, monitoring, troubleshooting, and maintaining the ticket-system.

---

## Table of Contents

1. [System Overview](#1-system-overview)
2. [Prerequisites](#2-prerequisites)
3. [Environment Variables](#3-environment-variables)
4. [Running the System](#4-running-the-system)
5. [API Reference](#5-api-reference)
6. [Database Operations](#6-database-operations)
7. [Queue Operations](#7-queue-operations)
8. [Monitoring & Observability](#8-monitoring--observability)
9. [Health Checks](#9-health-checks)
10. [Graceful Shutdown](#10-graceful-shutdown)
11. [Testing](#11-testing)
12. [Incident Response](#12-incident-response)
13. [Routine Maintenance](#13-routine-maintenance)

---

## 1. System Overview

### Architecture

```
                        ┌─────────────────────────────────┐
                        │         Chi HTTP Router          │
  Client ──────────────►│  OTel → CORS → RequestID →      │
                        │  MaxBody → Metrics → Logger →    │
                        │  Auth (per-route)                │
                        └──────────────┬──────────────────┘
                                       │
                        ┌──────────────▼──────────────────┐
                        │         HTTP Handlers            │
                        └──────────────┬──────────────────┘
                                       │
                        ┌──────────────▼──────────────────┐
                        │     Service Layer                │
                        │  ReservationService              │
                        │  CleanupService (background)     │
                        └──────┬───────────────┬──────────┘
                               │               │
              ┌────────────────▼──┐     ┌──────▼─────────┐
              │   Redis Queue     │     │  PostgreSQL 16  │
              │  (FIFO + dedup)   │     │  (ticketdb)     │
              └───────────────────┘     └────────────────┘
```

### Components

| Component | Image / Binary | Port | Purpose |
|-----------|---------------|------|---------|
| `api` | local build | 8080 | HTTP API server |
| `postgres` | postgres:16-alpine | 5432 | Production database (`ticketdb`) |
| `postgres-test` | postgres:16-alpine | 5433 | Test database (`ticketdb_test`, tmpfs) |
| `redis` | redis:7-alpine | 6379 | FIFO reservation queue + dedup |
| `jaeger` | jaegertracing/all-in-one | 16686 / 4317 | Tracing UI / OTLP endpoint |

### Request Flow (POST /v1/reservations)

```
1. Client sends POST /v1/reservations
2. OTel middleware starts span
3. Auth middleware validates JWT, checks user status in DB
4. Handler calls ReservationService.CreateReservation
5. Queue.Enqueue: LPUSH token to Redis list (head), SETNX dedup key
6. Queue.WaitTurn: blocks until dispatcher signals ready or timeout
7. Repository.CreateReservation: INSERT reservation row, UPDATE activity counter
8. Response 201 {"reservation_id": "..."}
9. Client has RESERVATION_TTL (default 30s) to POST .../confirm
```

---

## 2. Prerequisites

| Tool | Version | Install |
|------|---------|---------|
| Go | 1.24+ | https://go.dev/dl/ |
| Docker + Compose | v2+ | https://docs.docker.com/get-docker/ |
| goose | latest | `go install github.com/pressly/goose/v3/cmd/goose@latest` |
| k6 | latest | https://k6.io/docs/get-started/installation/ (load testing only) |

---

## 3. Environment Variables

### Required (startup exits if missing)

| Variable | Example | Description |
|----------|---------|-------------|
| `DATABASE_URL` | `postgres://ticket:ticket@localhost:5432/ticketdb?sslmode=disable` | PostgreSQL DSN |
| `REDIS_URL` | `localhost:6379` | Redis host:port |
| `JWT_SECRET` | _(32+ char random string)_ | HS256 signing key — minimum 32 bytes |

Generate a secure JWT secret:
```bash
openssl rand -hex 32
```

### Server

| Variable | Default | Description |
|----------|---------|-------------|
| `SERVER_ADDR` | `:8080` | Listen address |
| `SERVER_READ_TIMEOUT` | `30s` | HTTP read timeout |
| `SERVER_WRITE_TIMEOUT` | `60s` | HTTP write timeout |
| `SERVER_IDLE_TIMEOUT` | `120s` | HTTP idle timeout |
| `MAX_BODY_BYTES` | `1048576` (1 MB) | Max request body size |
| `SHUTDOWN_TIMEOUT` | `10s` | Graceful shutdown window |

### Database Pool

| Variable | Default | Description |
|----------|---------|-------------|
| `DB_MAX_OPEN_CONNS` | `50` | Max open connections |
| `DB_MAX_IDLE_CONNS` | `10` | Max idle connections |
| `DB_CONN_MAX_LIFETIME` | `30m` | Connection max lifetime |
| `DB_CONN_MAX_IDLE_TIME` | `5m` | Idle connection reclaim window |

### Queue (traffic shaping)

| Variable | Default | Description |
|----------|---------|-------------|
| `QUEUE_SIZE` | `1000` | Max waiting tokens; 429 when full |
| `QUEUE_TIMEOUT` | `500ms` | Max wait before 408 timeout |

### Reservation Lifecycle

| Variable | Default | Description |
|----------|---------|-------------|
| `RESERVATION_TTL` | `30s` | Window to confirm after creating reservation |
| `CLEANUP_INTERVAL` | `5s` | How often cleanup service runs |
| `CLEANUP_BATCH_SIZE` | `100` | Rows per cleanup tick |
| `CLEANUP_RUN_TIMEOUT` | `4s` | Per-tick context deadline |

### Authentication

| Variable | Default | Description |
|----------|---------|-------------|
| `JWT_EXPIRY` | `24h` | JWT token lifetime |
| `AUTH_STATUS_CACHE_TTL` | `30s` | TTL for RequireActive's in-process user-status cache (ban delay SLO) |

### Logging

| Variable | Default | Options |
|----------|---------|---------|
| `LOG_LEVEL` | `info` | `debug`, `info`, `warn`, `error` |
| `LOG_FORMAT` | `json` | `json`, `text` |

### Metrics

| Variable | Default | Description |
|----------|---------|-------------|
| `METRICS_ADDR` | `:9090` | Internal Prometheus scrape endpoint |

### Observability (OpenTelemetry)

| Variable | Default | Description |
|----------|---------|-------------|
| `TRACING_ENABLED` | `false` | Enable OTLP tracing export |
| `OTEL_EXPORTER_OTLP_ENDPOINT` | `localhost:4317` | Jaeger OTLP/gRPC endpoint |
| `OTEL_SERVICE_NAME` | `ticket-system` | Service name in traces |
| `OTEL_SAMPLING_RATIO` | `1.0` | Sampling rate (0.0–1.0) |

### CORS

| Variable | Default |
|----------|---------|
| `CORS_ALLOWED_ORIGINS` | `*` |
| `CORS_ALLOWED_METHODS` | `GET,POST,PUT,DELETE,OPTIONS,HEAD,PATCH` |
| `CORS_ALLOWED_HEADERS` | `Authorization,Content-Type,X-Request-ID` |
| `CORS_MAX_AGE` | `300` |
| `CORS_ALLOW_CREDENTIALS` | `false` |

### Rate Limiting

| Variable | Default | Description |
|----------|---------|-------------|
| `RATE_LIMIT_ENABLED` | `false` | Enable per-IP rate limiting |
| `RATE_LIMIT_REQUESTS` | `10` | Requests per window |
| `RATE_LIMIT_WINDOW` | `1m` | Window duration |
| `RATE_LIMIT_TRUST_PROXY` | `false` | Use X-Forwarded-For for IP |

---

## 4. Running the System

### Start all services

```bash
docker compose up -d
```

Services start in dependency order: postgres → redis → api. Jaeger starts in parallel.

### Apply migrations (first run or after restart)

Production DB:
```bash
goose -dir migrations postgres \
  "postgres://ticket:ticket@localhost:5432/ticketdb?sslmode=disable" up
```

Test DB (required before any integration/e2e tests):
```bash
goose -dir migrations postgres \
  "postgres://ticket:ticket@localhost:5433/ticketdb_test?sslmode=disable" up
```

Or use the docker-compose migration helper:
```bash
docker compose run --rm migrate-test
```

### Seed demo data

```bash
DATABASE_URL=postgres://ticket:ticket@localhost:5432/ticketdb?sslmode=disable \
  go run ./cmd/seed/
```

Creates:
- `admin@ticket.test` / `Admin123!` (admin role)
- `user1@ticket.test`, `user2@ticket.test`, `user3@ticket.test` / `User123!` (user role)
- `banned@ticket.test` / `User123!` (banned status)
- 4 sample activities with 100 tickets each

### Run the API locally (without Docker)

```bash
export DATABASE_URL=postgres://ticket:ticket@localhost:5432/ticketdb?sslmode=disable
export REDIS_URL=localhost:6379
export JWT_SECRET=$(openssl rand -hex 32)
go run ./cmd/api/
```

### Stop everything

```bash
docker compose down
# To also remove volumes (full reset):
docker compose down -v
```

### Enable tracing

```bash
docker compose up -d jaeger
TRACING_ENABLED=true \
OTEL_EXPORTER_OTLP_ENDPOINT=localhost:4317 \
go run ./cmd/api/
# Jaeger UI: http://localhost:16686
```

---

## 5. API Reference

All routes are prefixed with `/v1`. Authentication uses `Authorization: Bearer <token>`.

### Health (no auth)

| Method | Path | Response | Description |
|--------|------|----------|-------------|
| GET | `/healthz` | 200 | Liveness — always OK |
| GET | `/readyz` | 200 / 503 | Readiness — checks DB + Redis |

### Auth (no auth)

| Method | Path | Body | Response | Description |
|--------|------|------|----------|-------------|
| POST | `/v1/register` | `{"email":"..","password":".."}` | 201 `{}` | Register (no auto-login) |
| POST | `/v1/login` | `{"email":"..","password":".."}` | 200 `{"token":"..."}` | Login, returns JWT |

### Activities (public read, admin write)

| Method | Path | Auth | Response | Description |
|--------|------|------|----------|-------------|
| GET | `/v1/activities` | — | 200 `[{...}]` | List activities |
| GET | `/v1/activities/{id}` | — | 200 `{...}` | Get activity |
| POST | `/v1/activities` | Admin | 201 `{...}` | Create activity |
| PUT | `/v1/activities/{id}` | Admin | 200 `{...}` | Update activity |

### Reservations (user auth)

| Method | Path | Body | Response | Description |
|--------|------|------|----------|-------------|
| POST | `/v1/reservations` | `{"activity_id":N}` | 201 `{"reservation_id":"..."}` | Create reservation |
| POST | `/v1/reservations/{id}/confirm` | — | 200 `{}` | Confirm reservation |
| GET | `/v1/reservations/{id}` | — | 200 `{...}` | Get reservation |
| DELETE | `/v1/reservations/{id}` | — | 204 | Cancel reservation |

### Orders (user auth)

| Method | Path | Response | Description |
|--------|------|----------|-------------|
| GET | `/v1/orders` | 200 `[{...}]` | My confirmed orders |

### User Profile (user auth)

| Method | Path | Response | Description |
|--------|------|----------|-------------|
| GET | `/v1/users/me` | 200 `{id,email,role,active_reservations:[...],orders:[...]}` | My profile |

### Admin (admin auth)

| Method | Path | Response | Description |
|--------|------|----------|-------------|
| GET | `/v1/admin/users` | 200 `[{...}]` | List all users |
| POST | `/v1/users/{id}/ban` | 200 | Ban user |
| DELETE | `/v1/users/{id}/ban` | 200 | Unban user |

### Notable Status Codes

| Code | Meaning | Trigger |
|------|---------|---------|
| 201 | Created | Reservation or activity created |
| 204 | No Content | Reservation cancelled |
| 408 | Request Timeout | Token waited > `QUEUE_TIMEOUT` |
| 409 | Conflict | Sold out, duplicate reservation, or already ordered |
| 410 | Gone | Reservation expired or already cancelled |
| 429 | Too Many Requests | Queue at `QUEUE_SIZE` capacity or rate limited |
| 503 | Service Unavailable | DB or Redis unreachable (readyz only) |

---

## 6. Database Operations

### Schema Overview

| Table | Key Columns | Purpose |
|-------|-------------|---------|
| `activities`   | `id`, `name` | Event metadata |
| `ticket_stock` | `activity_id` (FK), `total_quantity`, `confirmed_quantity`, `active_reservations` | Inventory (1:1 with activities) |
| `users` | `id UUID`, `email`, `password` (bcrypt), `role`, `status` | Accounts |
| `reservations` | `id UUID`, `activity_id`, `user_id`, `status`, `expires_at` | Booking lease |
| `orders` | `id`, `activity_id`, `user_id`, `reservation_id` | Confirmed tickets |

**Reservation lifecycle states:** `active` → `confirmed` | `expired` | `cancelled`

**ticket_stock invariants (enforced by CHECK constraints):**
- `active_reservations >= 0`
- `confirmed_quantity >= 0`
- `confirmed_quantity <= total_quantity`
- `active_reservations + confirmed_quantity <= total_quantity`

### Run Migrations

```bash
# Up (apply all pending)
goose -dir migrations postgres "$DATABASE_URL" up

# Status
goose -dir migrations postgres "$DATABASE_URL" status

# Rollback one step
goose -dir migrations postgres "$DATABASE_URL" down

# Rollback to specific version
goose -dir migrations postgres "$DATABASE_URL" down-to 20260205170922
```

### Useful Queries

Check inventory state:
```sql
SELECT a.id, a.name,
       ts.total_quantity, ts.confirmed_quantity, ts.active_reservations,
       ts.total_quantity - ts.confirmed_quantity - ts.active_reservations AS remaining
FROM activities a
JOIN ticket_stock ts ON ts.activity_id = a.id
ORDER BY a.id;
```

Check active reservations with expiry:
```sql
SELECT r.id, r.activity_id, u.email, r.status, r.expires_at,
       r.expires_at - now() AS ttl_remaining
FROM reservations r
JOIN users u ON u.id = r.user_id
WHERE r.status = 'active'
ORDER BY r.expires_at;
```

Manually reconcile counter drift:
```sql
UPDATE ticket_stock
SET active_reservations = (
    SELECT COUNT(*) FROM reservations r
    WHERE r.activity_id = ticket_stock.activity_id AND r.status = 'active'
)
WHERE activity_id = <activity_id>;
```

Count expired-but-unprocessed reservations (cleanup backlog):
```sql
SELECT activity_id, COUNT(*) AS backlog
FROM reservations
WHERE status = 'active' AND expires_at <= now()
GROUP BY activity_id;
```

---

## 7. Queue Operations

Two implementations coexist behind `QUEUE_ZSET_ENABLED` (default `false`): the legacy dispatcher-based
`RedisQueue`, and the ZSET position-polling `RedisZSetQueue` (R-14, Decision 26). The config flag picks one
at startup — they do not run simultaneously, and their key namespaces are disjoint by design so flipping the
flag across deploys cannot cross-contaminate state.

### Redis Key Schema

**Legacy (`QUEUE_ZSET_ENABLED=false`, default):**

| Key | Type | Purpose |
|-----|------|---------|
| `ticket:queue:list` | List | FIFO queue (LPUSH head, BLMOVE tail) |
| `ticket:queue:processing` | List | Single in-flight token (crash recovery) |
| `ticket:queue:user:{userID}` | String | Dedup: one token per user (SETNX, auto-expiry) |
| `ticket:queue:token:{token}` | String | Reverse lookup token → userID |

**ZSET (`QUEUE_ZSET_ENABLED=true`):**

| Key | Type | Purpose |
|-----|------|---------|
| `ticket:queue:v2:z` | ZSET | Waiting set, scored by a global monotonic `seq` (FIFO order) |
| `ticket:queue:v2:processing` | ZSET | Admitted/in-flight set, scored by admission timestamp |
| `ticket:queue:v2:seq` | String (counter) | `INCR`-based source of the `seq` score above |
| `ticket:queue:v2:user:{userID}` | String | Dedup: one token per user (SETNX, refreshed each poll) |
| `ticket:queue:v2:token:{token}` | String | Reverse lookup + liveness/heartbeat lease (refreshed each poll) |

### Token Lifecycle

**Legacy:**

```
Enqueue → LPUSH list + SETNX dedup key
    │
    ▼
WaitTurn (blocks in Go channel until dispatcher signals)
    │
    ├─ timeout → LREM from list, DEL dedup keys → 408
    │
    └─ ready → CreateReservation
                │
                └─ Leave → DEL dedup keys, signal dispatcher
```

**ZSET:**

```
Enqueue → ZADD z <seq> <token> + SETNX dedup key
    │
    ▼
WaitTurn (polls own ZRANK at an adaptive interval; each poll also
          opportunistically GCs dead entries ahead of it)
    │
    ├─ rank < W AND processing count < W → ZREM z, ZADD processing → CreateReservation
    │                                                                       │
    │                                                                       └─ Leave → ZREM both sets, DEL dedup keys
    │
    └─ ctx cancelled → ZREM z, DEL dedup keys → 408
```

### Queue Health Checks

**Legacy:**

```bash
# Current queue depth
redis-cli LLEN ticket:queue:list

# Current in-flight token (should be empty most of the time)
redis-cli GET ticket:queue:processing

# All dedup keys
redis-cli KEYS "ticket:queue:user:*"
```

**ZSET:**

```bash
# Current queue depth / in-flight (admitted) count
redis-cli ZCARD ticket:queue:v2:z
redis-cli ZCARD ticket:queue:v2:processing

# Front of the waiting set (lowest score = next to be admitted)
redis-cli ZRANGE ticket:queue:v2:z 0 9 WITHSCORES

# A specific token's current position
redis-cli ZRANK ticket:queue:v2:z <token>

# All dedup keys / current sequence counter
redis-cli KEYS "ticket:queue:v2:user:*"
redis-cli GET ticket:queue:v2:seq
```

### Crash Recovery

**Legacy:** on startup, `recoverOrphans()` runs synchronously:
1. Reads `ticket:queue:processing`
2. If a token exists, it was in-flight when the server crashed
3. Moves it back to the head of the queue or discards (token TTL check)
4. This is automatic — no operator action required

**ZSET:** no synchronous startup routine — recovery is continuous and lazy, piggybacked on every admission
attempt by any caller:
1. **Crashed after admission** — a processing entry whose slot TTL (`QUEUE_PROCESSING_SLOT_TTL`) has elapsed
   is evicted by score (`ZREMRANGEBYSCORE`) before the next admission is granted.
2. **Crashed before admission** — a waiting entry whose liveness key
   (`ticket:queue:v2:token:{token}`, TTL `QUEUE_WAIT_LEASE_TTL`) has expired is dropped the next time any
   caller's admission attempt scans the front of the queue. This is a case the legacy `recoverOrphans` never
   handled either (it only ever inspected the processing list).
3. Both mechanisms self-heal continuously; there is nothing to run manually and no startup ordering to reason
   about.

### Multi-Instance Support

**Legacy (`QUEUE_ZSET_ENABLED=false`) remains single-instance-only.** `WaitTurn` signaling is in-process Go
channels — running multiple API replicas on this path without sticky routing will result in tokens being
dispatched to the wrong instance (the signal will never arrive, and the waiting caller hangs until its own
request times out). Do not scale replicas while this flag is off. Options if you must:
- Use sticky routing (e.g., IP hash, session affinity) in front of multiple replicas — but this only narrows
  the failure window (a rolling update or scale-down that kills the pinned instance strands the waiter the
  same way).
- Or accept single-instance deployment until switching to the ZSET path below.

**ZSET (`QUEUE_ZSET_ENABLED=true`) is multi-instance safe by construction** — there is no in-process signal
to lose in the first place, since every instance polls shared Redis state directly for its own tokens (see
Decision 26). Honest remaining costs: Redis read volume scales with replica count × poll rate (mitigated by
the adaptive interval); both Lua scripts assume a single-node Redis (`redis.NewClient`), not
`redis.ClusterClient` — a future Cluster migration would need to redesign them.

---

## 8. Monitoring & Observability

### Metrics Endpoint

```bash
# From host (if metrics port is exposed):
curl http://localhost:9090/metrics

# From inside the container:
docker exec ticket-api wget -qO- http://localhost:9090/metrics
```

### Key Metrics Reference

**HTTP**
```
http_requests_total{method, path, status_code}
http_request_duration_seconds{path, quantile}
http_requests_in_flight
http_rate_limited_requests_total{path}
```

**Auth**
```
auth_status_cache_total{result}                    # result: hit | miss
```

**Queue**
```
queue_depth                                        # tokens currently waiting
queue_enqueue_total{result}                        # result: success | queue_full | queue_closed | already_in_queue | error
queue_wait_duration_seconds                        # enqueue → WaitTurn latency histogram
```

**Reservations**
```
reservation_create_total{result}                   # success | sold_out | queue_full | queue_timeout | queue_closed | already_in_queue | already_purchased | error
reservation_confirm_total{result}                  # success | expired | drift | error
reservation_cancel_total{result}                   # success | already_confirmed | expired | already_cancelled | error
reservation_expired_total                          # cumulative expirations from cleanup
counter_drift_reconcile_total                      # auto-reconciliation events (alert if > 0)
```

**Cleanup Service**
```
cleanup_tick_duration_seconds                      # per-tick latency histogram
cleanup_tick_total{result}                         # ok | timeout
cleanup_expired_per_run                            # rows expired per tick histogram
```

**Database Pool**
```
db_connections_open
db_connections_in_use
db_connections_idle
db_connections_waited_total
db_connection_wait_duration_seconds_total
```

### Distributed Tracing

Enable Jaeger tracing:
```bash
docker compose up -d jaeger
export TRACING_ENABLED=true
export OTEL_EXPORTER_OTLP_ENDPOINT=localhost:4317
```

Jaeger UI: http://localhost:16686

Traces cover the full request path: HTTP handler → queue enqueue/wait → repository SQL queries.

**Trace–log correlation:** Every structured log line includes `trace_id` and `span_id` fields when a valid span context is active.

### Structured Log Fields

Every HTTP request log includes:

| Field | Example | Description |
|-------|---------|-------------|
| `method` | `POST` | HTTP method |
| `path` | `/v1/reservations` | Request path |
| `status` | `201` | Response status code |
| `latency_ms` | `42` | Total request duration |
| `user_id` | `uuid...` | Authenticated user (if any) |
| `request_id` | `abc123` | X-Request-ID header |
| `trace_id` | `...` | OTel trace ID (when tracing enabled) |
| `span_id` | `...` | OTel span ID (when tracing enabled) |

---

## 9. Health Checks

### Liveness (`/healthz`)

Returns `200 OK` immediately. Used to confirm the process is alive. Never fails while the server is running.

```bash
curl -f http://localhost:8080/healthz
```

### Readiness (`/readyz`)

Returns `200 OK` if both PostgreSQL and Redis are reachable. Returns `503 Service Unavailable` if either is down.

```bash
curl -f http://localhost:8080/readyz
```

Use this as a load balancer health check to drain traffic before shutting down.

### Docker Health Checks

The `api` container health check runs:
```
wget -qO- http://localhost:8080/healthz
```
Interval: 30s, timeout: 10s, retries: 3.

---

## 10. Graceful Shutdown

Send `SIGINT` or `SIGTERM` to trigger graceful shutdown. The server will:

1. Stop accepting new HTTP connections
2. Wait up to `SHUTDOWN_TIMEOUT` (default 10s) for in-flight requests to complete
3. Close the queue — signals all `WaitTurn` waiters to abort (returns 503)
4. Cancel background goroutines (cleanup service, DB stats collector)
5. Close the database connection pool
6. Flush OTel trace spans

```bash
# Docker Compose
docker compose stop api

# Process signal
kill -TERM <pid>
```

**Tuning `SHUTDOWN_TIMEOUT`:** Should be set to at least `QUEUE_TIMEOUT` so all in-flight queue waits can drain before connections are closed.

---

## 11. Testing

### Unit Tests (no external dependencies)

```bash
go test -race ./internal/queue/...
go test -race ./internal/http/...
```

### Integration Tests (requires test DB + Redis)

Apply migrations first (see [§4](#4-running-the-system)):

```bash
# Repository integration tests
TEST_DATABASE_URL=postgres://ticket:ticket@localhost:5433/ticketdb_test?sslmode=disable \
  go test -race ./internal/repository/...

# Queue integration tests (real Redis, uses DB 1)
TEST_REDIS_URL=localhost:6379 \
  go test -race ./internal/queue/...

# Both together
TEST_DATABASE_URL=postgres://ticket:ticket@localhost:5433/ticketdb_test?sslmode=disable \
TEST_REDIS_URL=localhost:6379 \
  go test -race ./internal/repository/... ./internal/queue/...
```

### E2E Tests (requires test DB)

```bash
TEST_DATABASE_URL=postgres://ticket:ticket@localhost:5433/ticketdb_test?sslmode=disable \
  go test -race ./e2e/...
```

### All Tests

Use `-p 1` to avoid concurrent `TRUNCATE` conflicts between packages:

```bash
TEST_DATABASE_URL=postgres://ticket:ticket@localhost:5433/ticketdb_test?sslmode=disable \
TEST_REDIS_URL=localhost:6379 \
  go test -race -p 1 ./...
```

### Load Testing (k6)

```bash
# Smoke test (1 VU, quick validation)
docker compose --profile loadtest run --rm k6 run /scripts/smoke.js

# Load test (up to 1,333 VUs)
docker compose --profile loadtest run --rm k6 run /scripts/load.js
```

### CI Pipeline

GitHub Actions runs on every push/PR:
1. `lint` — golangci-lint + govulncheck
2. `test-unit` — no external deps, coverage ≥60%
3. `test-integration` — postgres + redis services, coverage ≥55%
4. `test-e2e` — full flow, coverage ≥25%
5. `build` — Docker image + SBOM + Trivy scan (on push to main)

---

## 12. Incident Response

### 408 Request Timeout — Queue Timeout

**Symptom:** Elevated `reservation_create_total{result="queue_timeout"}` or HTTP 408 responses.

**Cause:** Tokens are waiting in queue longer than `QUEUE_TIMEOUT` before being dispatched.

**Resolution:**
1. Check `queue_depth` — if depth is persistently high, the system is receiving more requests than it can process
2. Increase `QUEUE_TIMEOUT` to allow longer waits (trade-off: slower failures)
3. Reduce incoming traffic via rate limiting (`RATE_LIMIT_ENABLED=true`)
4. Scale vertically (faster DB queries reduce time per token)

---

### 429 Too Many Requests — Queue Full

**Symptom:** Elevated `queue_enqueue_total{result="queue_full"}` or HTTP 429 responses.

**Cause:** `QUEUE_SIZE` is reached; no more tokens are accepted.

**Resolution:**
1. This is expected under extreme load — queue acts as a circuit breaker
2. Increase `QUEUE_SIZE` to absorb more burst traffic
3. Decrease `QUEUE_TIMEOUT` to drain the queue faster (tokens fail sooner, freeing slots)
4. Reduce upstream traffic load

---

### 409 Conflict — Sold Out

**Symptom:** `reservation_create_total{result="sold_out"}` > 0 or HTTP 409 responses.

**Cause:** `active_reservations + confirmed_quantity >= total_quantity` in `ticket_stock` for the requested activity.

**Resolution:**
- Expected behavior when inventory is exhausted
- To add tickets: `UPDATE ticket_stock SET total_quantity = <new_total> WHERE activity_id = <id>;`
- Ensure new total is ≥ existing `confirmed_quantity`

---

### Counter Drift — `counter_drift_reconcile_total` > 0

**Symptom:** `counter_drift_reconcile_total` metric is non-zero.

**Cause:** `active_reservations` counter in `ticket_stock` table drifted from actual count of active reservation rows. Possible causes: manual DB edits, migration side effects, application bug.

**Resolution:**
1. Auto-reconciliation fires automatically — check if the drift is self-correcting
2. Investigate root cause in logs around the time of drift
3. Manual reconciliation if needed:
   ```sql
   UPDATE ticket_stock
   SET active_reservations = (
       SELECT COUNT(*) FROM reservations r
       WHERE r.activity_id = ticket_stock.activity_id AND r.status = 'active'
   )
   WHERE activity_id = <activity_id>;
   ```
4. If recurring, treat as a bug — file an issue

---

### Cleanup Timeout — `cleanup_tick_total{result="timeout"}`

**Symptom:** `cleanup_tick_total{result="timeout"}` incrementing; cleanup backlog growing.

**Cause:** A cleanup tick is processing more rows than can be handled within `CLEANUP_RUN_TIMEOUT`.

**Resolution:**
1. Reduce `CLEANUP_BATCH_SIZE` (default 100) to process fewer rows per tick
2. Increase `CLEANUP_RUN_TIMEOUT` (default 4s) — ensure it stays < `CLEANUP_INTERVAL`
3. Check for slow DB queries (missing index on `expires_at WHERE status='active'`?)

---

### Database Connection Pool Exhaustion

**Symptom:** Requests hang; `db_connection_wait_duration_seconds_total` growing; `db_connections_waited_total` high.

**Cause:** All `DB_MAX_OPEN_CONNS` connections are in use.

**Resolution:**
1. Increase `DB_MAX_OPEN_CONNS` (default 50) — monitor PostgreSQL `max_connections`; a k6 sweep
   (docs/experiments.md, R-18) found diminishing latency returns and a throughput dip past 50, and
   confirmed 100 leaves zero headroom against the default `max_connections=100` — re-sweep before
   raising further rather than assuming linear improvement
2. Identify slow queries holding connections (check `pg_stat_activity`)
3. Reduce request concurrency via queue tuning

---

### Redis Connection Failure

**Symptom:** API fails to start with connection error, or `/readyz` returns 503.

**Cause:** Redis is not reachable at `REDIS_URL`.

**Resolution:**
1. Verify Redis container: `docker compose ps redis`
2. Test connectivity: `redis-cli -h <host> -p <port> ping`
3. Check `REDIS_URL` environment variable is set correctly
4. Redis is required — the API will not start without it

---

### API Won't Start — JWT_SECRET too short

**Symptom:** Startup exits with `JWT_SECRET must be at least 32 characters`.

**Resolution:**
```bash
export JWT_SECRET=$(openssl rand -hex 32)
```

---

### Tracing Spans Not Appearing in Jaeger

**Symptom:** `TRACING_ENABLED=true` but no traces in Jaeger UI.

**Cause:** OTLP endpoint unreachable, or wrong endpoint configured.

**Resolution:**
1. Verify Jaeger is running: `docker compose ps jaeger`
2. Check `OTEL_EXPORTER_OTLP_ENDPOINT` points to the correct host/port (default `localhost:4317`)
3. **Note:** When `TRACING_ENABLED=true`, a failed OTLP connection at startup is **fatal** (os.Exit(1)). Ensure Jaeger is running before starting the API with tracing enabled. When `TRACING_ENABLED=false` (default), tracing setup always succeeds with a noop provider.

---

## 13. Routine Maintenance

### Tuning Parameters Quick Reference

| Scenario | Tune | Direction |
|----------|------|-----------|
| High 408 (queue timeout) | `QUEUE_TIMEOUT` | ↑ increase |
| High 429 (queue full) | `QUEUE_SIZE` | ↑ increase |
| 429 + want fast fail | `QUEUE_TIMEOUT` | ↓ decrease (drain faster) |
| Slow reservation expiry | `CLEANUP_INTERVAL` | ↓ decrease |
| Cleanup timeout | `CLEANUP_BATCH_SIZE` | ↓ decrease |
| DB connection waits | `DB_MAX_OPEN_CONNS` | ↑ increase |
| Memory pressure | `QUEUE_SIZE` | ↓ decrease |

### Expired Reservation Backlog

Check for unprocessed expired reservations:
```sql
SELECT activity_id, COUNT(*) AS backlog
FROM reservations
WHERE status = 'active' AND expires_at <= now()
GROUP BY activity_id;
```

If backlog is large:
- Temporarily decrease `CLEANUP_BATCH_SIZE` and increase `CLEANUP_INTERVAL` to avoid timeout
- Or manually expire in batches:
  ```sql
  UPDATE reservations
  SET status = 'expired'
  WHERE status = 'active' AND expires_at <= now()
  LIMIT 500;
  -- Then update counters: see counter reconciliation above
  ```

### Banning / Unbanning Users

```bash
# Ban
curl -X POST http://localhost:8080/v1/users/{id}/ban \
  -H "Authorization: Bearer <admin_token>"

# Unban
curl -X DELETE http://localhost:8080/v1/users/{id}/ban \
  -H "Authorization: Bearer <admin_token>"
```

Banned users are rejected at the `RequireActive` middleware, backed by an in-process TTL cache (`AUTH_STATUS_CACHE_TTL`, default 30s) rather than a live DB check on every request. **SLO: a ban takes effect for `RequireActive` within at most `AUTH_STATUS_CACHE_TTL`** — a request may still pass the middleware on a stale "active" read during that window. Writes are protected regardless of cache staleness: `CreateReservation`, `ConfirmReservation`, and `Checkout` each re-check status inside their own transaction (`reservation_repo.go`) before mutating state, so a banned user cannot create/confirm/checkout even during the cache's staleness window.

### Rotating JWT Secret

JWT tokens are stateless — there is no revocation list. Rotating the secret immediately invalidates all existing tokens.

1. Generate new secret: `openssl rand -hex 32`
2. Update `JWT_SECRET` environment variable
3. Restart the API
4. All users must log in again

### Swagger UI

Interactive API documentation is available at:
```
http://localhost:8080/swagger/
```

Source files: `docs/swagger.yaml`, `docs/swagger.json`, `docs/docs.go`
