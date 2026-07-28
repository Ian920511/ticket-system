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
14. [Kubernetes Operations](#14-kubernetes-operations)
15. [Backup & Restore Operations](#15-backup--restore-operations)
16. [TLS / Transport Security](#16-tls--transport-security)
17. [Alerting](#17-alerting)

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
5. Queue.Enqueue: ZADD token into waiting ZSET (seq-scored), SETNX dedup key
6. Queue.WaitTurn: polls own ZRANK until admitted (rank < W and admitted count < W) or ctx timeout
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
| `DATABASE_URL` | `postgres://ticket:ticket@localhost:5432/ticketdb?sslmode=require` | PostgreSQL DSN — `sslmode=require` since R-23 (see [§16](#16-tls--transport-security)) |
| `REDIS_URL` | `localhost:6379` | Redis host:port |
| `JWT_SECRET` | _(32+ char random string)_ | HS256 signing key — minimum 32 bytes |
| `PAYMENT_WEBHOOK_SECRET` | _(32+ char random string)_ | HMAC-SHA256 key for payment webhook signatures — minimum 32 bytes, same rule as `JWT_SECRET` |

Generate a secure secret (one per variable):
```bash
openssl rand -hex 32
```

### Server

| Variable | Default | Description |
|----------|---------|-------------|
| `SERVER_ADDR` | `:8080` | Listen address |
| `SERVER_READ_HEADER_TIMEOUT` | `5s` | Header-read deadline; bounds slow-header connections that `SERVER_READ_TIMEOUT` is too generous to catch |
| `SERVER_READ_TIMEOUT` | `30s` | HTTP read timeout (headers + body) |
| `SERVER_WRITE_TIMEOUT` | `60s` | HTTP write timeout |
| `SERVER_IDLE_TIMEOUT` | `120s` | HTTP idle timeout |
| `READYZ_TIMEOUT` | `2s` | Whole-check budget for `/readyz`; must stay below the readiness probe's `timeoutSeconds` |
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
| `QUEUE_SIZE` | `1000` | Max waiting+admitted tokens; 429 when full |
| `QUEUE_ADMISSION_WINDOW` | `8` | Global concurrent-admission cap `W` (across all replicas) |
| `QUEUE_WAIT_LEASE_TTL` | `6s` | Waiter liveness lease; expired waiters are GC'd |
| `QUEUE_PROCESSING_SLOT_TTL` | `10s` | Admitted-slot lease; crashed holders are evicted |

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
| `JWT_EXPIRY` | `15m` | Access token lifetime (shortened from 24h in R-26 — see "Refresh Tokens" below) |
| `REFRESH_TOKEN_TTL` | `720h` | How long a refresh token chain stays usable before forcing full re-login |
| `REFRESH_TOKEN_CLEANUP_INTERVAL` | `1h` | How often the expired-refresh-token sweep runs |
| `REFRESH_TOKEN_RETENTION` | `720h` | How long expired/used/revoked refresh_tokens rows are kept before being purged |
| `AUTH_STATUS_CACHE_TTL` | `30s` | TTL for RequireActive/RequireAdmin's in-process user-status+role cache (ban/demotion delay SLO) |

### Stock Read Cache (display-only)

| Variable | Default | Description |
|----------|---------|-------------|
| `STOCK_CACHE_ENABLED` | `true` | Redis read-through cache for activity browse/detail tier+stock reads. Display-only: the sell decision never consults it — reservation creation stays on the Postgres conditional UPDATE |
| `STOCK_CACHE_TTL` | `10s` | Upper bound on displayed-stock staleness; on any Redis error reads degrade to Postgres directly |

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

Three buckets (R-28): `auth` (per-IP, pre-login routes), `default` (per-user,
general authenticated write routes), `reservation` (per-user, `POST
/reservations` only — see README.md's Rate Limiting section for the full
route breakdown).

| Variable | Default | Description |
|----------|---------|-------------|
| `RATE_LIMIT_ENABLED` | `true` | Enable rate limiting |
| `RATE_LIMIT_REQUESTS` | `10` | Requests per window, `auth`/`default` buckets |
| `RATE_LIMIT_WINDOW` | `1m` | Window duration, `auth`/`default` buckets |
| `RATE_LIMIT_TRUST_PROXY` | `false` | Use X-Forwarded-For for IP (`auth` bucket only) |
| `RATE_LIMIT_RESERVATION_REQUESTS` | `90` | Requests per window, `reservation` bucket |
| `RATE_LIMIT_RESERVATION_WINDOW` | `1m` | Window duration, `reservation` bucket |

---

## 4. Running the System

### Start all services

First run only — create `.env` (compose interpolates `POSTGRES_PASSWORD`,
`JWT_SECRET`, `PAYMENT_WEBHOOK_SECRET` from it; the `.env.example` placeholders
are intentionally too short and fail startup validation) and generate the
Postgres TLS cert (see [§16](#16-tls--transport-security)):

```bash
cp .env.example .env   # then set POSTGRES_PASSWORD + two openssl rand -hex 32 secrets
```

```bash
make up   # = make db-certs && docker compose up -d
```

`make up` exists so the cert can never be missing at first start. Compose also
hard-fails (naming the variable) if any of the three secrets is unset — without
that guard, an empty `POSTGRES_PASSWORD` leaves initdb having created `PGDATA`
but not `ticketdb`, and the volume stays broken until `docker compose down -v`.

Services start in dependency order: postgres → redis → api. Jaeger starts in parallel.

### Apply migrations (first run or after restart)

Production DB:
```bash
goose -dir migrations postgres \
  "postgres://ticket:ticket@localhost:5432/ticketdb?sslmode=require" up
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
DATABASE_URL="postgres://ticket:<your POSTGRES_PASSWORD>@localhost:5432/ticketdb?sslmode=require" \
  go run ./cmd/seed/
```

(Or, without a host Go toolchain: `docker compose exec api /app/seed`.)

Creates:
- `admin@ticket.test` / `Admin123!` (admin role)
- `user1@ticket.test`, `user2@ticket.test`, `user3@ticket.test` / `User123!` (user role)
- `banned@ticket.test` / `User123!` (banned status)
- 4 sample activities (200 / 500 / 50 / 10 tickets; IDs start at 2)

### Run the API locally (without Docker)

```bash
export DATABASE_URL=postgres://ticket:ticket@localhost:5432/ticketdb?sslmode=require
export REDIS_URL=localhost:6379
export JWT_SECRET=$(openssl rand -hex 32)
export PAYMENT_WEBHOOK_SECRET=$(openssl rand -hex 32)
go run ./cmd/api/
```

### Stop everything

```bash
docker compose down
# To also remove volumes (full reset):
docker compose down -v
```

### Enable tracing

Requires the same exports as "Run the API locally" above (`DATABASE_URL`,
`REDIS_URL`, `JWT_SECRET`, `PAYMENT_WEBHOOK_SECRET`):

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
| POST | `/v1/login` | `{"email":"..","password":".."}` | 200 `{"token":"..","access_token":"..","refresh_token":".."}` | Login, returns access+refresh tokens (`token` is a deprecated alias for `access_token`) |
| POST | `/v1/refresh` | `{"refresh_token":".."}` | 200 `{"access_token":"..","refresh_token":".."}` / 401 | Rotate a refresh token for a new pair (R-26) |
| POST | `/v1/logout` | `{"refresh_token":".."}` | 204 | Revoke a single refresh token (R-26) |

### Payments (no user auth — signature-verified)

| Method | Path | Body | Response | Description |
|--------|------|------|----------|-------------|
| POST | `/v1/payments/webhook` | provider event | 200 | Payment provider callback; authenticated by HMAC signature (`PAYMENT_WEBHOOK_SECRET`), not by `RequireAuth`. Idempotent on the event ID |

### Activities (public read, admin write)

| Method | Path | Auth | Response | Description |
|--------|------|------|----------|-------------|
| GET | `/v1/activities` | — | 200 `{"activities":[...],"next_cursor":{"after_id":N}\|null}` | List activities (keyset paginated); each activity carries its `tiers` |
| GET | `/v1/activities/{id}` | — | 200 `{...}` | Get activity |
| POST | `/v1/activities` | Admin | 201 `{...}` | Create activity (with its first tier) |
| PUT | `/v1/activities/{id}` | Admin | 200 `{...}` | Update activity metadata: `{"name":"..","max_tickets_per_user":N}` only — pricing/capacity live on tiers |
| POST | `/v1/activities/{id}/tiers` | Admin | 201 `{...}` | Add a ticket tier |
| PUT | `/v1/activities/{id}/tiers/{tierId}` | Admin | 200 `{...}` | Update a tier (`name`, `total_tickets`, `price_cents`, `currency`) |

### Reservations (user auth)

| Method | Path | Body | Response | Description |
|--------|------|------|----------|-------------|
| POST | `/v1/reservations` | `{"activity_id":N,"tier_id":N,"quantity":N}` — all three required | 201 `{"reservation_id":"..."}` | Create reservation. Stock is per tier, so `tier_id` is not optional; a nonexistent tier reads as 409 sold out |
| POST | `/v1/reservations/{id}/confirm` | — | 200 `{}` | Confirm reservation |
| POST | `/v1/reservations/{id}/checkout` | — | 200 `{...}` / 502 | Start payment; renews the payment window up to `RESERVATION_MAX_HOLD` |
| GET | `/v1/reservations/{id}` | — | 200 `{...}` | Get reservation |
| DELETE | `/v1/reservations/{id}` | — | 204 | Cancel reservation |

### Orders (user auth)

| Method | Path | Response | Description |
|--------|------|----------|-------------|
| GET | `/v1/orders` | 200 `{"orders":[...],"next_cursor":{...}\|null}` | My orders (keyset paginated) |
| POST | `/v1/orders/{id}/refund` | 202 / 502 | Request a refund; settled asynchronously by the `charge.refunded` webhook |

### User Profile (user auth)

| Method | Path | Response | Description |
|--------|------|----------|-------------|
| GET | `/v1/users/me` | 200 `{id,email,role,reservations:[...],orders:[...]}` | My profile |

### Admin (admin auth)

| Method | Path | Response | Description |
|--------|------|----------|-------------|
| GET | `/v1/admin/users` | 200 `{"total":N,"users":[...]}` | List all users (`?limit=&offset=`) |
| POST | `/v1/users/{id}/ban` | 204 | Ban user (also revokes their refresh tokens, R-26) |
| DELETE | `/v1/users/{id}/ban` | 204 | Unban user |
| POST | `/v1/users/{id}/role` | 204 | Promote/demote user (`{"role":"admin"\|"user"}`); demotion revokes refresh tokens (R-26) |

### Notable Status Codes

| Code | Meaning | Trigger |
|------|---------|---------|
| 201 | Created | Reservation or activity created |
| 202 | Accepted | Refund requested; settled by the `charge.refunded` webhook |
| 204 | No Content | Reservation cancelled; user banned/unbanned; role changed |
| 408 | Request Timeout | Request budget (`REQUEST_TIMEOUT`) exhausted while waiting in queue |
| 409 | Conflict | Sold out, duplicate reservation, or already ordered |
| 410 | Gone | Reservation expired or already cancelled |
| 429 | Too Many Requests | Queue at `QUEUE_SIZE` capacity or rate limited |
| 502 | Bad Gateway | Payment provider call failed (checkout / refund) |
| 503 | Service Unavailable | DB or Redis unreachable (`/readyz`); also `POST /v1/reservations` after the queue closes during graceful shutdown |

---

## 6. Database Operations

### Schema Overview

| Table | Key Columns | Purpose |
|-------|-------------|---------|
| `activities`   | `id`, `name`, `max_tickets_per_user` | Event metadata (no pricing or stock columns — both moved to tiers) |
| `ticket_tiers` | `id`, `activity_id` (FK), `name`, `price_cents`, `currency` | Ticket tiers of an activity |
| `ticket_stock` | **PK `(activity_id, tier_id)`**, `total_quantity`, `confirmed_quantity`, `active_reservations` | Inventory — **one row per tier**, not per activity |
| `users` | `id UUID`, `email`, `password` (bcrypt), `role`, `status` | Accounts |
| `reservations` | `id UUID`, `activity_id`, `tier_id`, `quantity`, `user_id`, `status`, `expires_at` | Booking lease |
| `orders` | `id`, `activity_id`, `tier_id`, `quantity`, `user_id`, `reservation_id` (UNIQUE), `idempotency_key` (UNIQUE) | Confirmed tickets |
| `user_activity_ticket_counts` | `user_id`, `activity_id`, count | Enforces `max_tickets_per_user` |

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

### A Failed `NO TRANSACTION` Migration Looks Successful to goose

**Observed on this project, 2026-07-26.** Migrations that build indexes concurrently carry
`-- +goose NO TRANSACTION` (required — `CREATE INDEX CONCURRENTLY` cannot run inside a
transaction). Without a transaction, goose's version bookkeeping cannot be rolled back with the
migration, so when the SQL fails you get **both** of these:

- the statement errors and the index is left behind as **invalid** (`pg_index.indisvalid = f`) —
  the planner ignores it, it does **not** enforce a unique constraint, but it still costs write
  overhead on every insert;
- the row in `goose_db_version` is nonetheless marked **`is_applied = t`**, so `goose up` skips
  the migration forever. The gap never self-heals and nothing reports it.

The failure that surfaced this: `CREATE UNIQUE INDEX CONCURRENTLY` on
`reservations (user_id, tier_id) WHERE status = 'active'` failed with `23505` because rows
violating the new constraint already existed. `goose up` exited non-zero, yet a later
`goose status` showed the migration applied and a subsequent run was a no-op.

**Detection** — an invalid index is the reliable signal, since the version table lies:

```bash
psql "$DATABASE_URL" -c "
  SELECT c.relname AS index_name, i.indisvalid
    FROM pg_class c JOIN pg_index i ON i.indexrelid = c.oid
   WHERE NOT i.indisvalid;"
```

Any row returned means a concurrent index build failed part-way. Treat it as an unapplied
migration regardless of what `goose status` says.

**Recovery**

```bash
# 1. Remove the invalid index (it enforces nothing and only costs writes).
psql "$DATABASE_URL" -c "DROP INDEX CONCURRENTLY IF EXISTS <index_name>;"

# 2. Fix whatever made the build fail. For a UNIQUE index that is pre-existing
#    duplicates — find them before retrying:
psql "$DATABASE_URL" -c "
  SELECT user_id, tier_id, count(*) FROM reservations
   WHERE status = 'active' GROUP BY 1, 2 HAVING count(*) > 1;"

# 3. Un-record the falsely-applied version so goose will retry it.
psql "$DATABASE_URL" -c "
  DELETE FROM goose_db_version WHERE version_id = <version_id>;"

# 4. Re-apply and confirm the index came back valid.
goose -dir migrations postgres "$DATABASE_URL" up
```

On the disposable test database (tmpfs, port 5433) skip all of the above and just recreate the
container — `docker compose rm -sf postgres-test && docker compose up -d postgres-test`, then
`make migrate-test`. That also re-verifies the migration against a clean schema.

**Prevention.** Any migration adding a UNIQUE index to a table that already has rows must state
its duplicate-check query in a comment, and that query must be run against production *before*
deploying. Every `NO TRANSACTION` migration in `migrations/` shares this exposure:
`20260710084116`, `20260712192318`, `20260712192321`, `20260726113109`, `20260726114805`.

### Expand→Contract Migrations — Old-Version Writer Check

Multi-step migrations follow the expand → migrate → contract naming convention
(e.g. the `202607121923xx_expand_*` / `_migrate_*` / `_contract_*` series that re-keyed
`ticket_stock` to a per-tier composite PK). The *expand* and *migrate* steps are
backward-compatible by design. The **contract** steps are not — and, critically, old
binaries do not *fail* against the contracted schema. They keep running with the old
semantics and **silently corrupt data** (no errors, no failed queries, nothing in their
logs that looks wrong).

**Rule: run contract migrations only after confirming that no old-version writer is
still connected to the database.** In a rolling deploy this means: wait until the old
ReplicaSet is scaled to zero (`kubectl rollout status`), *then* apply the contract
steps — never the other way around.

Writer inventory checklist (every one of these has actually happened on this project):

```bash
# 1. Compose stack — including the dual-instance override's api2
docker compose ps

# 2. Kubernetes pods — old-image replicas keep their workers (cleanup!) running
kubectl -n ticket-system get pods -o wide

# 3. Stray host processes — a forgotten `go run ./cmd/api` survives for days
ps aux | grep -E 'go-build.*exe/api|cmd/api' | grep -v grep

# 4. Final authority — ask Postgres who is actually connected
docker exec ticket-postgres psql -U ticket -d ticketdb -c \
  "SELECT pid, client_addr, backend_start, state FROM pg_stat_activity
   WHERE datname = 'ticketdb' ORDER BY backend_start;"
```

Any connection whose `backend_start` predates the current deploy — or any `client_addr`
you cannot attribute to a known current-version instance — must be identified and
stopped before contract.

**Incident: old-version writers after the R-31 contract (2026-07-12).** Right after the
`ticket_stock` PK contract, per-tier `active_reservations` counters started drifting
with zero errors anywhere. Root cause: two 38-hour-old kind pods (pre-R-31 image, left
over from R-20 verification) plus one week-old stray `go run ./cmd/api` process were
still connected to the dev DB. Their cleanup workers raced the current binary for expiry
batches via `FOR UPDATE SKIP LOCKED` — every batch the old code won was settled with
activity-scoped semantics against the now tier-scoped schema (the old
`ReconcileCounters` even wrote the *activity-wide* active total into *each* tier row).
Diagnosis trail, reusable as a template: `xmin` transaction archaeology on the affected
rows → `ALTER SYSTEM SET log_statement='all'` caught two different SQL shapes of the
expiry batch running concurrently → the old pods' logs showed the pre-R-31
`activities_fixed` log field, closing the case. Detection and repair of the resulting
drift: see [Counter Drift — Silent / Residual](#counter-drift--silent--residual-drift-with-the-metric-at-zero)
in section 12.

### Useful Queries

A `ticket_stock` row is one **tier**, keyed by `(activity_id, tier_id)`. Every query
below carries `tier_id` for that reason — an `activity_id`-only predicate silently
spans every tier of the activity.

Check inventory state:
```sql
SELECT a.id, a.name, t.id AS tier_id, t.name AS tier_name,
       ts.total_quantity, ts.confirmed_quantity, ts.active_reservations,
       ts.total_quantity - ts.confirmed_quantity - ts.active_reservations AS remaining
FROM activities a
JOIN ticket_stock ts ON ts.activity_id = a.id
JOIN ticket_tiers t  ON t.id = ts.tier_id
ORDER BY a.id, t.id;
```

Check active reservations with expiry:
```sql
SELECT r.id, r.activity_id, r.tier_id, r.quantity, u.email, r.status, r.expires_at,
       r.expires_at - now() AS ttl_remaining
FROM reservations r
JOIN users u ON u.id = r.user_id
WHERE r.status = 'active'
ORDER BY r.expires_at;
```

Manually reconcile counter drift: use the per-tier `SUM(quantity)` statement in
[Counter Drift](#counter-drift--counter_drift_reconcile_total--0) (section 12), one
tier at a time. Do **not** write an `activity_id`-only `UPDATE` with `COUNT(*)` — that
is the pre-R-31 shape and it corrupts every tier of the activity.

Count expired-but-unprocessed reservations (cleanup backlog):
```sql
SELECT activity_id, tier_id, COUNT(*) AS backlog, SUM(quantity) AS units
FROM reservations
WHERE status = 'active' AND expires_at <= now()
GROUP BY activity_id, tier_id;
```

---

## 7. Queue Operations

The queue is the ZSET position-polling `RedisZSetQueue` (R-14, Decision 26) — since 2026-07-10 the
only implementation. The legacy dispatcher-based `RedisQueue` was retired after the k6 A/B and
dual-replica acceptance (Decision 26 Addendum; experiments.md "Legacy vs ZSET Queue A/B +
Dual-Replica k6"). If you are operating a pre-retirement build, use a runbook from that revision —
the legacy `ticket:queue:list`/`ticket:queue:processing` List keys and the `QUEUE_TIMEOUT` /
`QUEUE_ZSET_ENABLED` settings no longer exist here.

### Redis Key Schema

| Key | Type | Purpose |
|-----|------|---------|
| `ticket:queue:v2:z` | ZSET | Waiting set, scored by a global monotonic `seq` (FIFO order) |
| `ticket:queue:v2:processing` | ZSET | Admitted/in-flight set, scored by admission timestamp |
| `ticket:queue:v2:seq` | String (counter) | `INCR`-based source of the `seq` score above |
| `ticket:queue:v2:user:{userID}` | String | Dedup: one token per user (SETNX, refreshed each poll) |
| `ticket:queue:v2:token:{token}` | String | Reverse lookup + liveness/heartbeat lease (refreshed each poll) |

### Token Lifecycle

```
Enqueue → ZADD z <seq> <token> + SETNX dedup key
    │       (rejected with ErrQueueFull when waiting+admitted ≥ QUEUE_SIZE)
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

No synchronous startup routine — recovery is continuous and lazy, piggybacked on every admission
attempt by any caller:
1. **Crashed after admission** — a processing entry whose slot TTL (`QUEUE_PROCESSING_SLOT_TTL`) has elapsed
   is evicted by score (`ZREMRANGEBYSCORE`) before the next admission is granted.
2. **Crashed before admission** — a waiting entry whose liveness key
   (`ticket:queue:v2:token:{token}`, TTL `QUEUE_WAIT_LEASE_TTL`) has expired is dropped the next time any
   caller's admission attempt scans the front of the queue.
3. Both mechanisms self-heal continuously; there is nothing to run manually and no startup ordering to reason
   about.

### Multi-Instance Support

**Multi-instance safe by construction** — there is no in-process signal to lose, since every
instance polls shared Redis state directly for its own tokens (see Decision 26). Admission is
arbitrated by a shared Lua script: `rank < W` **and** global `ZCARD(processing) < W`, so `W`
(`QUEUE_ADMISSION_WINDOW`) caps concurrency across **all** replicas combined, not per replica.
Validated 2026-07-10 with two compose replicas sharing one Redis + one Postgres
(`docker-compose.dual.yml`): full k6 suite green, reservation successes split 54/46, sellout run
terminated every attempt cleanly (starvation = 0, oversell = 0). Honest remaining costs: Redis
read volume scales with replica count × poll rate (mitigated by the adaptive interval); both Lua
scripts assume a single-node Redis (`redis.NewClient`), not `redis.ClusterClient` — a future
Cluster migration would need to redesign them. Per-replica DB pool budget when scaling:
`DB_MAX_OPEN_CONNS ≈ (max_connections − headroom) / N` (see experiments.md "Dual-Replica
Connection Budget"; N=2 → 45, validated live).

**N is the replica *ceiling*, not the current count.** `DB_MAX_OPEN_CONNS` is per replica, so
under an autoscaler the binding constraint is `maxReplicas`, not `minReplicas` — and getting this
backwards fails at the worst possible moment, because an autoscaler only scales up under load.
The first `sorry, too many clients already` therefore arrives at peak traffic, when the extra
replicas that caused it are also the ones you most need.

`overlays/prod` overrides the base value for exactly this reason: its HPA allows 4, so it budgets
`(100 − 10) / 4 = 22` rather than base's `45` (correct only for a fixed pair). Both files carry a
comment pointing at the other, since the two numbers are meaningless apart. Verify after any
change to either — kustomize is declarative, so read the built output rather than the source:

```bash
kubectl kustomize deploy/k8s/overlays/prod | grep -E 'DB_MAX_OPEN_CONNS|maxReplicas'
# maxReplicas × DB_MAX_OPEN_CONNS + headroom must stay ≤ max_connections
```

Past a ceiling of 4, raising it further needs either a larger `max_connections` (each Postgres
connection is a backend process, so this trades RAM and context-switching for concurrency) or a
transaction pooler such as PgBouncer, which decouples app-side connection count from backend
capacity entirely. Neither is currently deployed.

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
counter_drift_reconcile_total                      # auto-reconciliation events (alert if > 0 — see section 17 "Alerting")
counter_reconcile_failed_total                     # activities whose counter the CHECK constraint made unrepairable (alert if > 0 — data corruption, see section 17)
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

**Trust boundary (R-23):** OTLP export (`otlptracegrpc.WithInsecure()`, `internal/tracing/tracing.go:46`) is plaintext gRPC — an accepted trust boundary, not an oversight. The api and jaeger containers share the same docker-compose bridge network, which never crosses a host boundary; the k8s deployment currently ships with `TRACING_ENABLED=false` (`deploy/k8s/base/config.env`), so this path isn't exposed in-cluster at all today. If tracing is ever pointed at a collector outside that boundary (a different host, a managed SaaS, cross-cluster), revisit this — either `otlptracegrpc.WithTLSCredentials` instead of `WithInsecure`, or route through an already-encrypted tunnel. See [§16](#16-tls--transport-security) for the full R-23 write-up.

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

**Tuning `SHUTDOWN_TIMEOUT`:** Should be set to at least `REQUEST_TIMEOUT` so all in-flight requests (including their queue waits, which are bounded by the same budget) can drain before connections are closed.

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
docker compose --profile loadtest run --rm k6 run /loadtest/smoke.js

# Load test (up to 1,333 VUs)
docker compose --profile loadtest run --rm k6 run /loadtest/load.js
```

### CI Pipeline

GitHub Actions runs on every push/PR:
1. `lint` — golangci-lint + govulncheck + gitleaks secret scan (full git history, R-30)
2. `test-unit` — no external deps, coverage ≥60%
3. `test-integration` — postgres + redis services, coverage ≥55%
4. `test-e2e` — full flow, coverage ≥25%
5. `build` — build image (loaded locally, not pushed) → SBOM → Trivy scan → push to ghcr.io only if the scan passes (on push to main; CRITICAL/HIGH fixable CVEs block the push, not just the job) → cosign keyless-signs the pushed image by digest, then `cosign verify` immediately proves the signature (R-30; both steps push-gated the same as SBOM/Trivy/Push)

Two standalone workflows also run outside `ci.yml` (R-30):
6. `codeql.yml` — CodeQL static analysis for Go; push/PR to `main` plus a weekly schedule
7. `dependency-review.yml` — blocks PRs introducing a new Go dependency with a known CRITICAL/HIGH vulnerability; `pull_request`-only (this action only compares base-ref vs head-ref, it has no meaningful behavior on `push`)

---

## 12. Incident Response

### 408 Request Timeout — Queue Timeout

**Symptom:** Elevated `reservation_create_total{result="queue_timeout"}` or HTTP 408 responses.

**Cause:** Tokens exhaust their request budget (`REQUEST_TIMEOUT`) before reaching the admission window.

**Resolution:**
1. Check `queue_depth` — if depth is persistently high, the system is receiving more requests than it can process
2. Increase `QUEUE_ADMISSION_WINDOW` to admit more tokens concurrently (trade-off: more concurrent load on the DB hot row)
3. Increase `REQUEST_TIMEOUT` to allow longer waits (trade-off: slower failures; also raises how long a saturated request can hold a DB transaction before being cancelled — see R-27 note in roadmap)
4. Rate limiting is on by default (R-28) — tighten it further if traffic is the driver: lower `RATE_LIMIT_RESERVATION_REQUESTS` (the `POST /reservations` bucket) or `RATE_LIMIT_REQUESTS` (everything else)
5. Scale horizontally (multi-instance safe since Decision 26) or vertically (faster DB queries reduce time per token)

---

### 429 Too Many Requests — Queue Full

**Symptom:** Elevated `queue_enqueue_total{result="queue_full"}` or HTTP 429 responses.

**Cause:** `QUEUE_SIZE` is reached; no more tokens are accepted.

**Resolution:**
1. This is expected under extreme load — queue acts as a circuit breaker
2. Increase `QUEUE_SIZE` to absorb more burst traffic
3. Increase `QUEUE_ADMISSION_WINDOW` to drain the queue faster (trade-off: DB hot-row concurrency)
4. Reduce upstream traffic load

---

### 409 Conflict — Sold Out

**Symptom:** `reservation_create_total{result="sold_out"}` > 0 or HTTP 409 responses.

**Cause:** `active_reservations + confirmed_quantity >= total_quantity` in `ticket_stock` for the requested **tier** (stock is per `(activity_id, tier_id)`, not per activity).

**Resolution:**
- Expected behavior when inventory is exhausted
- To add tickets, pin both key columns — an `activity_id`-only predicate rewrites
  every tier of the activity to the same total:
  ```sql
  UPDATE ticket_stock
  SET total_quantity = <new_total>
  WHERE activity_id = <activity_id> AND tier_id = <tier_id>;
  ```
- Ensure new total is ≥ existing `confirmed_quantity + active_reservations`, or
  `chk_ts_active_plus_confirmed_le_total` rejects the update

---

### Counter Drift — `counter_drift_reconcile_total` > 0

**Symptom:** `counter_drift_reconcile_total` metric is non-zero.

**Cause:** `active_reservations` counter in `ticket_stock` drifted from the actual
`SUM(quantity)` of active reservation rows for that tier. Possible causes: manual DB
edits, migration side effects, application bug, or an **old-version writer** still
connected after a contract migration (see
[Expand→Contract Migrations — Old-Version Writer Check](#6-database-operations),
incident of 2026-07-12).

**Resolution:**
1. Auto-reconciliation fires automatically — check if the drift is self-correcting
2. Investigate root cause in logs around the time of drift
3. Manual reconciliation if needed — per tier, `SUM(quantity)`, matching what
   `ReconcileCounters` does (post-R-31 schema; an activity-scoped `COUNT(*)` is the
   *old* semantics and will itself corrupt the counters):
   ```sql
   UPDATE ticket_stock ts
   SET active_reservations = sub.actual
   FROM (
       SELECT COALESCE(SUM(quantity), 0) AS actual
       FROM reservations
       WHERE activity_id = <activity_id> AND tier_id = <tier_id> AND status = 'active'
   ) sub
   WHERE ts.activity_id = <activity_id> AND ts.tier_id = <tier_id>
     AND ts.active_reservations <> sub.actual;
   ```
   Run it one tier at a time. A single all-tiers `UPDATE` rolls back *everything* if
   any one tier's real rows violate `chk_ts_active_plus_confirmed_le_total` — the exact
   cascade-wedge mechanism documented in section 17's 2026-07-11 incident. If a tier's
   update is rejected by that CHECK, the tier's *rows* are corrupt (not just the
   counter): fix the rows first.
4. If recurring, treat as a bug — file an issue

---

### Counter Drift — Silent / Residual (drift with the metric at zero)

**Symptom:** a tier's `active_reservations` disagrees with its actual active rows, but
`counter_drift_reconcile_total` is **zero**, there is no `"counter drift reconciled"`
log line, and no alert ever fired.

**Why the alert is blind here:** `ReconcileCounters` is only invoked when an expiry
batch's counter decrement on that tier comes back with zero affected rows. A residual
drift where the counter is *too high* (undersell direction) on a tier with **no future
expiry traffic** never makes a decrement fail — so it never triggers reconciliation,
never increments the metric, and never self-heals. This is exactly the state the
2026-07-12 old-version-writer incident left behind.

**Detection** (also run as routine maintenance, see
[Counter Drift Sweep](#13-routine-maintenance)):
```sql
SELECT ts.activity_id, ts.tier_id, ts.active_reservations AS counter,
       COALESCE(SUM(r.quantity) FILTER (WHERE r.status = 'active'), 0) AS actual
FROM ticket_stock ts
LEFT JOIN reservations r
  ON r.activity_id = ts.activity_id AND r.tier_id = ts.tier_id
GROUP BY ts.activity_id, ts.tier_id, ts.active_reservations
HAVING ts.active_reservations
       <> COALESCE(SUM(r.quantity) FILTER (WHERE r.status = 'active'), 0);
```
Zero rows = healthy. (`status = 'active'` without an `expires_at` filter is correct:
expired-but-not-yet-swept rows still hold their counter share until the cleanup batch
settles them.)

**Resolution:** apply the per-tier manual reconciliation from the previous entry to
each row the query returns, then re-run the detection query and confirm it returns
zero rows. Drift in the *oversell* direction (counter lower than actual) is a
sell-more-than-stock risk — treat as an incident, not maintenance.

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
| High 408 (queue timeout) | `QUEUE_ADMISSION_WINDOW` | ↑ increase (or ↑ `REQUEST_TIMEOUT`) |
| High 429 (queue full) | `QUEUE_SIZE` | ↑ increase |
| 429 + want faster drain | `QUEUE_ADMISSION_WINDOW` | ↑ increase (watch DB hot-row load) |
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
- Or manually expire in batches (PostgreSQL has no `UPDATE ... LIMIT`; bound the
  batch through a subquery, `SKIP LOCKED` so it never blocks on the cleanup worker):
  ```sql
  UPDATE reservations
  SET status = 'expired'
  WHERE id IN (
      SELECT id FROM reservations
      WHERE status = 'active' AND expires_at <= now()
      ORDER BY expires_at
      LIMIT 500
      FOR UPDATE SKIP LOCKED
  );
  -- Then release the counters: run the per-tier reconciliation from
  -- section 12 (manual expiry bypasses the worker's stock release).
  ```

### Counter Drift Sweep

The drift alert only covers drift that expiry traffic *trips over*; residual drift on
quiet tiers is invisible to it (see
[Counter Drift — Silent / Residual](#counter-drift--silent--residual-drift-with-the-metric-at-zero)
in section 12). Compensate by running the detection query from that entry proactively:

- **after every deploy that included a contract migration** (this is the moment
  old-version writers would have left residue — 2026-07-12 incident), and
- **periodically** (weekly is proportionate for current traffic).

Zero rows = healthy. Any hit: follow the resolution steps in section 12. A hit in the
oversell direction (counter *lower* than actual) is an incident, not maintenance.

### Banning / Unbanning Users

```bash
# Ban (also revokes all of the user's active refresh tokens, R-26)
curl -X POST http://localhost:8080/v1/users/{id}/ban \
  -H "Authorization: Bearer <admin_token>"

# Unban (does not restore any refresh token revoked by the ban above --
# the user must log in again)
curl -X DELETE http://localhost:8080/v1/users/{id}/ban \
  -H "Authorization: Bearer <admin_token>"
```

Banned users are rejected at the `RequireActive` middleware, backed by an in-process TTL cache (`AUTH_STATUS_CACHE_TTL`, default 30s) rather than a live DB check on every request. **SLO: a ban takes effect for `RequireActive` within at most `AUTH_STATUS_CACHE_TTL`** — a request may still pass the middleware on a stale "active" read during that window. Writes are protected regardless of cache staleness: `CreateReservation`, `ConfirmReservation`, and `Checkout` each re-check status inside their own transaction (`reservation_repo.go`) before mutating state, so a banned user cannot create/confirm/checkout even during the cache's staleness window.

Since R-26, `BanUser` also revokes every active refresh token for that user in the same transaction as the status change — this part is immediate, not bounded by `AUTH_STATUS_CACHE_TTL`. **The remaining exposure is whatever's left of the user's current access token's TTL** (`JWT_EXPIRY`, default 15m): that token is not itself revoked and keeps working for `RequireAuth`/`RequireActive` until it naturally expires or the cache-bounded status check above catches it, whichever comes first. A banned user cannot silently extend their session past that point, since `POST /v1/refresh` will reject their (now-revoked) refresh token.

### Promoting / Demoting Users

```bash
curl -X POST http://localhost:8080/v1/users/{id}/role \
  -H "Authorization: Bearer <admin_token>" \
  -H "Content-Type: application/json" \
  -d '{"role":"admin"}'   # or {"role":"user"} to demote
```

Admins cannot change their own role (self-change is rejected with 403, same guard as self-ban). Demoting an admin (`admin` → `user`) revokes all of their active refresh tokens in the same transaction, mirroring `BanUser` above — the same "immediate revocation, access-token-TTL-bounded residual exposure" SLO applies. Promoting a user (`user` → `admin`) revokes nothing; an upgrade needs no blast-radius bound.

### Refresh Tokens (R-26)

Login (`POST /v1/login`) returns both an `access_token` (short-lived, `JWT_EXPIRY`, default 15m; the deprecated `token` field is a byte-identical alias) and a `refresh_token` (long-lived, `REFRESH_TOKEN_TTL`, default 30 days; DB-backed in the `refresh_tokens` table, not a JWT).

```bash
# Exchange a refresh token for a new access/refresh pair (rotation: the
# presented refresh token is consumed and cannot be used again)
curl -X POST http://localhost:8080/v1/refresh \
  -H "Content-Type: application/json" \
  -d '{"refresh_token":"<refresh_token>"}'

# Revoke a single refresh token (e.g. user-initiated logout)
curl -X POST http://localhost:8080/v1/logout \
  -H "Content-Type: application/json" \
  -d '{"refresh_token":"<refresh_token>"}'
```

`/v1/refresh` always returns a uniform 401 on any rejection (expired, already revoked, not found, or the token was already rotated once before) — the response never reveals which case occurred. **Presenting an already-rotated refresh token is treated as a possible theft signal: it revokes every active refresh token for that user**, not just the one presented, forcing a full re-login on all devices/sessions. A background sweep (`REFRESH_TOKEN_CLEANUP_INTERVAL`, default hourly) permanently deletes rows once they've been expired/used/revoked for longer than `REFRESH_TOKEN_RETENTION` (default 30 days) — this is storage hygiene only, not a security boundary.

### Rotating JWT Secret

Access tokens are stateless — rotating `JWT_SECRET` immediately invalidates all existing access tokens (they fail signature verification on their next request). **This does not revoke refresh tokens**, which are DB rows, not JWTs, and are unaffected by a secret rotation: a client holding a still-valid refresh token can call `POST /v1/refresh` right after the rotation and receive a new access token signed with the new secret. If a secret rotation is meant to force every user to fully re-authenticate, also revoke the relevant refresh tokens directly (e.g. `UPDATE refresh_tokens SET revoked_at = now(), revoked_reason = 'ban' WHERE revoked_at IS NULL AND used_at IS NULL` for all users, or ban/demote the specific accounts of concern).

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

---

## 14. Kubernetes Operations

Manifests live in `deploy/k8s/` — `base/` (Deployment ×2, two Services, Ingress, PDB, ConfigMap, and a
`migrate/` sub-kustomization holding the one-shot migration Job) + `overlays/{dev,prod}`. Postgres and
Redis are deliberately **not** deployed in-cluster in either overlay — see `docs/decisions.md` Decision 29
for why. `overlays/dev` targets a local `kind` cluster and is what's actually validated; `overlays/prod`
(a real k3s VPS) is structurally complete but aspirational — this repo has no git remote configured and no
image has ever been pushed to `ghcr.io`.

Liveness (`/healthz`) and readiness (`/readyz`) semantics are unchanged from §9; graceful shutdown order is
unchanged from §10 — the Deployment's `terminationGracePeriodSeconds: 30` and 5-second `preStop` sleep are
sized around the same `SHUTDOWN_TIMEOUT` discussed there, bridging the gap between a pod entering
`Terminating` and its removal from the Service's endpoints actually propagating.

### Deploy Procedure (local kind)

Migrations run to completion in a standalone Job **before** the Deployment rolls out — `kubectl apply -k`
applies an entire kustomization in one shot, so this is two separate applies with an explicit wait between
them, not one command. Always use the `make k8s-*` targets below rather than raw `kubectl`/`kustomize`
invocations — they're the single source of truth for the correct order.

```bash
make k8s-dev-deps-up        # docker compose up -d postgres redis (host-side deps for kind to reach)
make k8s-cluster-up         # kind create cluster
make k8s-cert-manager-install  # install cert-manager (CRDs+controller+webhook), wait for it to be ready
make k8s-cert-issuer-apply  # apply the ClusterIssuer (its own standalone kustomization — see §16)
make k8s-image-load         # docker build + kind load docker-image (never pulls from a registry)
make k8s-secrets-check      # verify deploy/k8s/overlays/dev/secret/secrets.env exists
make k8s-migrate            # delete old Job (if any) -> apply migrate/ -> wait for completion
make k8s-deploy             # apply the main overlay -> wait for rollout
make k8s-cert-check         # verify the Ingress's Certificate reached Ready: True
```

Or `make k8s-dev-up` to run all of the above in sequence. First-time setup: copy
`deploy/k8s/overlays/dev/secret/secrets.env.example` to `secret/secrets.env` and fill in real values —
`POSTGRES_PASSWORD` must match the repo root `.env`'s value (the kind cluster reaches the host's
docker-compose Postgres/Redis via `host.docker.internal`, confirmed to resolve with zero extra kind config
on Docker Desktop for Mac), and generate `JWT_SECRET`/`PAYMENT_WEBHOOK_SECRET` with `openssl rand -hex 32`.

Tear down with `make k8s-dev-down` (deletes the kind cluster only; `make k8s-dev-deps-down` additionally
stops the Postgres/Redis containers if you don't need them for other local work).

### Checking Rollout Status

```bash
make k8s-rollout-status                                          # kubectl rollout status, standalone
kubectl get pods -n ticket-system -l app.kubernetes.io/component=api -o wide
kubectl describe pod -n ticket-system <pod-name>                 # probe failures show up here
```

### Verifying the Two Acceptance Criteria

These are the same checks R-20 was accepted against — re-run them any time after a change to confirm
nothing regressed:

- **Kill one pod, service uninterrupted**: `make k8s-kill-pod` while something is polling
  `http://ticket-api.ticket-system.svc.cluster.local:8080/v1/activities` from inside the cluster (a
  `curlimages/curl` pod in a loop — not `kubectl port-forward`, which pins to one specific backing pod for
  its whole session and would produce a false failure if it happened to pin to the pod being killed).
  Expect zero failed requests and the Deployment back at 2/2 within seconds.
- **Rolling update produces zero 5xx**: run `loadtest/smoke.js` from inside the cluster (mount it via a
  throwaway ConfigMap into a `grafana/k6` pod, `BASE_URL` pointed at the in-cluster Service DNS) spanning a
  `kubectl rollout restart deployment/ticket-api`. Expect the k6 summary's `checks` line at 100.00% and
  `http_req_failed` at 0.00%.

### TLS / cert-manager

`deploy/k8s/base/ingress.yaml` carries a `tls:` block and a `cert-manager.io/cluster-issuer` annotation
(R-23). `ClusterIssuer` is cluster-scoped and isn't in kustomize's built-in list of recognized
cluster-scoped Kinds, so it lives in its own standalone kustomization
(`overlays/{dev,prod}/cert-issuer/`, no `namespace:` field anywhere in it) rather than as a `resources:`
entry anywhere else — folding it into a tree that sets `namespace: ticket-system` would make kustomize
incorrectly stamp a namespace onto a cluster-scoped object. `overlays/dev` backs the issuer with
`selfSigned: {}`; `overlays/prod` carries an aspirational Let's Encrypt ACME issuer (same gap as the rest
of `overlays/prod` — no real domain/VPS exists to actually complete an HTTP-01 challenge against).

Verify issuance:
```bash
kubectl get pods -n cert-manager                                    # 3 Running: controller, webhook, cainjector
kubectl get clusterissuer ticket-system-issuer                       # Ready: True
kubectl get certificate ticket-api-tls -n ticket-system               # Ready: True
kubectl get secret ticket-api-tls -n ticket-system -o jsonpath='{.data.tls\.crt}' \
  | base64 -d | openssl x509 -noout -subject -issuer -dates
```

**What this proves vs. what it doesn't**: `Certificate: Ready=True` proves cert-manager's ingress-shim
correctly watches the Ingress annotation and issues a real cert/key pair into the `ticket-api-tls` Secret
— the wiring between Ingress, ClusterIssuer, and cert-manager is genuinely exercised. It does **not** prove
that HTTPS traffic actually flows through the Ingress: this repo's kind setup has no ingress controller
installed (unlike k3s, which ships Traefik built in), so nothing is actually listening on the Ingress's
behalf. Standing up Traefik on kind just to re-prove that already-battle-tested software terminates TLS
correctly was judged disproportionate to this item's scope — see `docs/roadmap.md` R-23. Consequently
`testssl.sh` (the roadmap's literal acceptance criterion) is not run anywhere in this validation — there is
no live HTTPS endpoint to point it at, on kind or otherwise (no real public domain exists either, which
would be required for a real Let's Encrypt cert in any case). See [§16](#16-tls--transport-security) for
the full acceptance-criteria accounting.

### Failure Modes

**Symptom:** Pod stuck in `CrashLoopBackOff`.

**Cause:** Postgres or Redis unreachable from inside the pod. Both connections are checked once at boot
(`db.Ping()` / `rdb.Ping()`, `cmd/api/main.go`) with no retry/backoff loop — the process exits immediately
rather than waiting, so this surfaces as a crash loop, not a hang.

**Resolution:**
1. `kubectl logs -n ticket-system <pod-name>` — look for the specific `DATABASE_URL is not set` /
   connection-refused style fail-fast message
2. dev/kind: confirm `docker compose ps postgres redis` shows both `healthy`, and re-run the DNS
   pre-flight check below
3. prod: confirm network/firewall rules from the cluster's nodes to the external DB/Redis host

---

**Symptom:** `ticket-migrate` Job failing or never reaching `Complete`.

**Cause:** Either a real migration error, or a stale Job from a previous deploy still sitting around.

**Resolution:**
1. `make k8s-migrate-logs` — goose prints the specific migration file and SQL error, if any
2. If retrying: `Job.spec.template` is immutable, so `make k8s-migrate` always deletes the old Job first —
   if you ran `kubectl apply -k .../migrate` directly instead of through `make`, delete it yourself first
   (`kubectl delete job ticket-migrate -n ticket-system --ignore-not-found`)

---

**Symptom:** `ImagePullBackOff`.

**Cause (dev/kind):** Forgot `make k8s-image-load` after rebuilding, or the kind cluster was recreated
(loaded images don't survive `kind delete cluster`).

**Cause (prod):** The image was never actually pushed — this repo has no git remote configured, so CI's
`ghcr.io` push has never run. `overlays/prod`'s `ghcr.io/CHANGE_ME_GITHUB_OWNER/ticket-system` is a
placeholder until that's set up.

---

**Symptom:** `/readyz` returns 503 after an otherwise-successful deploy.

**Cause:** DNS or network path from inside the cluster to the out-of-cluster Postgres/Redis isn't correct
(§9 covers what `/readyz` actually checks).

**Resolution:**
1. dev/kind: re-run the DNS pre-flight check —
   ```bash
   kubectl run dns-test --rm -i --restart=Never --image=busybox:1.36 -- nslookup host.docker.internal
   ```
   Expect an `Address:` line. If this fails (not observed in this repo's validation, but not
   100%-guaranteed across every kind/CoreDNS version combination either), resolve the hostname at the node
   level instead and pin it explicitly:
   ```bash
   docker exec <kind-control-plane-container> getent hosts host.docker.internal
   ```
   then add a matching `hostAliases` entry to the affected pod spec(s).
2. prod: confirm the VPS's k3s node can reach the external DB/Redis host on its own network (this is a
   different failure surface than #1 — no kind, no `host.docker.internal` magic hostname involved at all)

---

**Symptom:** `make k8s-cert-issuer-apply` fails, or `kubectl apply -f .../cert-manager.yaml` succeeds but
the ClusterIssuer never reaches `Ready`.

**Cause:** cert-manager's webhook (which validates `ClusterIssuer`/`Certificate` objects on admission)
wasn't actually serving yet when the apply ran — `k8s-cert-manager-install`'s `kubectl wait` only waits for
the Deployments to report `Available`, which can trail slightly behind the webhook's own readiness.

**Resolution:**
1. `kubectl get pods -n cert-manager` — confirm all 3 (`cert-manager`, `cert-manager-webhook`,
   `cert-manager-cainjector`) are `Running` and `1/1 Ready`, not just `Available` at the Deployment level
2. Retry `make k8s-cert-issuer-apply` after a few seconds — this is a timing race, not a config error
3. `kubectl describe clusterissuer ticket-system-issuer` — check `Status.Conditions` for the specific
   rejection reason if it still fails

---

**Symptom:** `certificate/ticket-api-tls` stuck at `Ready: False`.

**Cause (dev/kind, `selfSigned` issuer):** should self-heal within seconds — this issuer type does no
external validation at all, so a persistent failure here almost always means the `ClusterIssuer` itself
isn't `Ready` yet (see the failure mode above), not a Certificate-specific problem.

**Cause (prod, aspirational ACME issuer):** expected and permanent until this repo has a real, publicly
resolvable domain and a reachable port 80 — the HTTP-01 challenge cert-manager creates cannot be solved
without both. This is not a bug to chase; it's the same "no real VPS/domain" gap as `overlays/prod`
elsewhere (see [§16](#16-tls--transport-security)).

**Resolution (dev/kind only):**
1. `kubectl describe certificate ticket-api-tls -n ticket-system` — `Status.Conditions` names the specific
   blocking reason
2. `kubectl get certificaterequest -n ticket-system` and `kubectl describe` the newest one — cert-manager
   creates an intermediate `CertificateRequest` per issuance attempt, which usually has a more specific error
   than the `Certificate` object itself

---

## 15. Backup & Restore Operations

Scripts live in `scripts/backup.sh` and `scripts/restore-drill.sh`. Backups are taken from the `postgres`
compose service (port 5432, the persistent `pgdata` volume — see §6 for schema and the `ticket_stock`
invariants a restore must still satisfy); restore drills always target `postgres-test` (port 5433,
disposable tmpfs) and **never** the reverse — the drill script hard-codes this and refuses to run against
anything that isn't port 5433.

Retention (7 daily + 4 weekly, per the roadmap's R-22 spec) is **rank-based, not calendar-date-based**:
dump filenames embed a sortable `YYYYMMDD_HHMMSS`, so "keep the newest 7, then 1 out of every 7 by rank for
up to 4 more slots" is computed by array indexing alone, with no call to `date -d`/`date -v` anywhere — GNU
date, BSD/macOS date, and Alpine busybox date all disagree on flags, and this avoids that entirely so the
same script works unmodified on a dev laptop and a Linux VPS.

The object-storage upload step (`BACKUP_UPLOAD_ENABLED`) is implemented and parameterized for any
S3-compatible provider (AWS S3, Cloudflare R2, Backblaze B2 — it shells out to `aws s3 cp`), but **has
never been exercised against a real bucket**: this repo has no cloud storage account configured, the same
honesty gap already documented for `overlays/prod` and R-21's skipped CD job (§14, Decision 29). Only the
local retain-then-restore path is verified end-to-end below.

"Nightly" is this section's intended cadence, not an installed artifact — there is no long-lived host in
this project to put a crontab entry on yet. What a real deployment's crontab would look like:
```
# 0 2 * * *  cd /path/to/ticket-system && make backup >> /var/log/ticket-backup.log 2>&1
```

### Backup Procedure

```bash
make backup                        # BACKUP_DIR defaults to ./backups (gitignored)
make backup BACKUP_DIR=/some/path  # override the output directory
```

Steps: `pg_dump -Fc` via `docker compose exec postgres` → write to a `.tmp` file → verify non-empty → atomic
`mv` to the final `ticketdb_<timestamp>.dump` name (a failed or partial dump is never treated as a valid
backup) → apply retention → optionally upload (see above).

Retention table (assuming nightly cadence; ranks are newest-first):

| Rank | Age (nights) | Tier | Kept? |
|---|---|---|---|
| 1–7 | 0–6 | daily | yes, all 7 |
| 8 | 7 | weekly #1 | yes |
| 9–14 | 8–13 | — | pruned |
| 15 | 14 | weekly #2 | yes |
| 16–21 | 15–20 | — | pruned |
| 22 | 21 | weekly #3 | yes |
| 23–28 | 22–27 | — | pruned |
| 29 | 28 | weekly #4 | yes |
| 30+ | 29+ | — | pruned |

Verified against synthetic dated filenames for N=15/30/50 during implementation: retained counts were
9/11/11 respectively, at exactly the ranks in the table above.

### Restore Drill Procedure

```bash
make restore-drill                 # uses the latest file in BACKUP_DIR
```

Steps: locate the latest `.dump` in `BACKUP_DIR` → `DROP DATABASE IF EXISTS ... WITH (FORCE)` +
`CREATE DATABASE` on `postgres-test` (see the safety note below) → `pg_restore --single-transaction
--exit-on-error` (restore either fully succeeds or fully rolls back, no half-restored state) → goose
version check (`goose -dir migrations postgres "$TEST_DATABASE_URL" version`, compared against the newest
filename in `migrations/`) → SQL smoke tests → print a timed RTO breakdown.

**Safety:** this only ever targets `postgres-test`. The compose service name is a hard-coded literal in the
script and `TEST_DATABASE_URL` is additionally guarded to contain `:5433/` before anything runs. Do not run
this concurrently with `make test-integration` / `make test-e2e` / `make test-all` — they share
`postgres-test`, and the drill drops and recreates its database.

The SQL smoke tests are two checks against the restored `postgres-test` data:
1. Row counts on `activities`/`ticket_stock`/`users`/`reservations`/`orders` (all-zero is treated as a
   vacuous drill, not a pass).
2. The `ticket_stock` invariant from §6 — `total_quantity/confirmed_quantity/active_reservations >= 0` and
   `confirmed_quantity + active_reservations <= total_quantity` — checked directly with SQL. A violation
   here means the *source* database was already inconsistent before the dump was taken; it is a P0 in the
   live `postgres` database, not a backup/restore bug (see §12's Counter Drift entry).

### RTO / RPO

Measured end-to-end on 2026-07-11, against a real 12 MB `pg_dump -Fc` of the then-current dev database (36
activities / 98,008 users / 45,783 reservations / 38,635 orders — restored row counts matched the source
exactly, and the stock invariant check passed with 0 violations):

| Step | Time |
|---|---|
| Locate dump | 0s |
| Drop/recreate DB | 0s |
| pg_restore | 1s |
| goose version check | 0s |
| SQL smoke tests | 0s |
| **Total RTO** | **1s** |

These numbers are near-instant because everything runs locally (Docker on localhost, no network hop) at a
modest 12 MB dataset size — they demonstrate the mechanism works end-to-end, not what RTO would look like
against a multi-GB production database over a real network. Re-run `make backup && make restore-drill` to
get a fresh measurement as the dataset grows.

**RPO** is policy-derived, not benchmarked: with nightly backups, the worst-case data-loss window is
**≈24 hours** (a failure right before the next scheduled run loses everything since the last successful
one). If the backup job itself silently stops running for multiple nights, real RPO degrades further and
nothing in this repo would currently notice — that gap is exactly what R-24's alerting is meant to close;
this section does not implement that mechanism, only names it.

### Verifying the Acceptance Criteria

These are the two criteria from the roadmap's R-22 entry:

1. **"A restore drill was actually executed once, with elapsed time recorded"** — see the RTO table above.
   Re-run any time with `make backup && make restore-drill`.
2. **"Backup job failure is alertable"** — R-22's scope is limited to making the failure signal reliable:
   `scripts/backup.sh` exits 0 only on a fully successful run (dump + retention + any enabled upload) and
   exits non-zero with a `backup.sh: FATAL: ...` line on stderr for any failure. Wiring that signal into an
   actual alert (Prometheus textfile collector, Pushgateway, or whatever mechanism R-24 settles on) is
   explicitly out of scope here and deferred to R-24.

### Failure Modes

**Symptom:** `backup.sh: FATAL: pg_dump failed`.

**Cause:** the `postgres` container is down/unhealthy, or the disk backing `BACKUP_DIR` is full.

**Resolution:**
1. `docker compose ps postgres` — confirm it's `healthy`
2. check available disk space where `BACKUP_DIR` lives
3. re-run `make backup`

---

**Symptom:** `restore-drill.sh: FATAL: no backup found in backups`.

**Cause:** `make backup` was never run, or `BACKUP_DIR` differs between the two invocations.

**Resolution:** run `make backup` first, or pass a matching `BACKUP_DIR=` to both targets.

---

**Symptom:** `restore-drill.sh: FATAL: goose version mismatch`.

**Cause:** drilling a dump taken before a since-applied migration (or vice versa) — the restored database's
migration state doesn't match what's currently in `migrations/`.

**Resolution:** run `make backup` again for a fresh dump, or acknowledge this is an intentional drill
against an older backup and disregard.

---

**Symptom:** `restore-drill.sh: FATAL: STOCK INVARIANT VIOLATED in restored data`.

**Cause:** `pg_dump` faithfully mirrors its source — this means the *live* `postgres` database already had
bad `ticket_stock` data before the backup was taken. This is not a backup/restore bug.

**Resolution:** treat as P0. Investigate the live database directly via §6's queries and §12's Counter
Drift entry. Re-running the drill will not resolve it — the corruption is upstream of the backup.

---

**Symptom:** upload step fails when `BACKUP_UPLOAD_ENABLED=true`.

**Cause:** `aws` CLI not installed on the host, or bad/missing `AWS_*` credentials, `BACKUP_S3_BUCKET`, or
`BACKUP_S3_ENDPOINT`.

**Resolution:** verify `aws --version`; verify the relevant env vars are actually exported into the shell
running `make backup` (they live in `.env`/`.env.example` for documentation, but `scripts/backup.sh` runs
on the host directly, not through compose's automatic `.env` interpolation — `set -a && source .env && set
+a` before `make backup` if you want them picked up). Remember this path is unverified in this repo — there
is no real bucket to test against.

---

## 16. TLS / Transport Security

R-23 addresses the three plaintext paths named in the roadmap's gap analysis: the Postgres connection, the
Ingress (HTTP-only until now), and the OTLP exporter. Each is handled differently based on what's actually
achievable without real production infrastructure (this repo has no VPS, no public domain, no git remote —
the same constraint R-20/R-21/R-22 hit before it).

### Postgres TLS

The compose `postgres` service (port 5432, the one with the persistent `pgdata` volume — same one §15's
backups are taken from) runs with a self-signed cert generated by `make db-certs`
(`scripts/gen-dev-certs.sh`), and `DATABASE_URL` across all "production" config (`.env`, `docker-compose.yml`,
`docker-compose.dual.yml`, `deploy/k8s/overlays/{dev,prod}/secret/`) now uses `sslmode=require` instead of
`sslmode=disable`. `postgres-test` (port 5433, `TEST_DATABASE_URL`) and CI's test-integration job
deliberately stay on `sslmode=disable` — that's the CLAUDE.md-protected, disposable test database, not
production, and the roadmap's own acceptance wording targets the production DSN specifically.

`sslmode=require` (not `verify-ca`/`verify-full`) is the deliberate choice: it forces the connection to be
encrypted but never validates the server certificate against a CA, so a self-signed cert is sufficient and
no CA bundle needs distributing to any client.

Setup:
```bash
make db-certs           # generates certs/postgres/{server.crt,server.key} if they don't already exist
docker compose up -d    # recreates postgres (new command:/volumes) and api (new DATABASE_URL) automatically
```

Verify:
```bash
docker compose exec postgres psql -U ticket -d ticketdb -c "SHOW ssl;"   # expect: on
curl -sf http://localhost:8080/readyz && echo OK                          # app's own DB connection still works
```

To confirm a client connection is actually encrypted (not just that the server supports it), from a
one-off container on the same compose network:
```bash
docker run --rm --network ticket-system_default postgres:16 \
  psql "postgres://ticket:ticket@postgres:5432/ticketdb?sslmode=require" \
  -c "SELECT ssl, version, cipher FROM pg_stat_ssl WHERE pid = pg_backend_pid();"
# expect: ssl=t, a real TLS version and cipher name
```

**What's deliberately not done:** `pg_hba.conf` still has a plain `host all all all scram-sha-256` rule
(confirmed via `docker exec ticket-postgres cat .../pg_hba.conf`), not `hostssl` — so the server technically
still accepts a plaintext connection if a client explicitly requests `sslmode=disable`. Locking that down
to reject plaintext outright is optional additional hardening beyond this item's scope (the roadmap's
acceptance criterion targets the DSN *value*, not server-side enforcement), noted here rather than silently
skipped.

**Failure mode — Postgres won't start after enabling SSL (`FATAL: could not load private key file`
or similar in `docker compose logs postgres`):** almost always a permissions problem on the mounted key
file. Postgres refuses to start if the private key is group/world-readable unless owned appropriately
(mode 0640, group `ssl-cert`/gid 101 for this image — see the comment header in
`scripts/gen-dev-certs.sh` for why the cert is generated inside a throwaway container rather than with host
`openssl`+`chown`). Re-run `FORCE=1 make db-certs` to regenerate, or inspect
`ls -l certs/postgres/server.key` directly (expect `-rw-r-----` and group `101`/`ssl-cert` from the
container's perspective — `docker run --rm -v "$(pwd)/certs/postgres:/certs" postgres:16 ls -l /certs`).

### Ingress TLS

Covered in [§14 "TLS / cert-manager"](#14-kubernetes-operations) — cert-manager + per-overlay
`ClusterIssuer`, validated on local kind up through `Certificate: Ready=True`, with an explicit note on
what's NOT verified (live HTTPS traffic through the Ingress — kind has no ingress controller installed,
unlike k3s's built-in Traefik).

### OTLP

Covered in [§8 "Distributed Tracing"](#8-monitoring--observability) — stays plaintext by the roadmap's own
design, with the trust boundary now spelled out explicitly rather than left implicit.

### Verifying the Acceptance Criteria

The roadmap's R-23 entry states two criteria. Accounting for both honestly:

1. **"`sslmode=disable` disappears from production config"** — met. `grep -rn "sslmode=disable"` across
   the repo now only matches `TEST_DATABASE_URL`/`postgres-test`(5433)-scoped locations (`.env.example`,
   `docker-compose.yml`'s `migrate-test`/`postgres-test` block, `Makefile`, `CLAUDE.md`, CI's
   `test-integration` job, test fixtures) — never a production `DATABASE_URL`.
2. **"External scan (e.g. testssl.sh) grade A"** — **not met, and not achievable in this repo's current
   state.** testssl.sh needs a live, publicly-or-at-least-network-reachable HTTPS endpoint to scan; grade A
   specifically also weighs certificate trust, which a self-signed cert cannot achieve regardless of protocol
   /cipher configuration. This repo has no real public domain, no VPS, and (deliberately, per this item's
   scoped-down validation depth) no ingress controller running on the local kind cluster either — so there is
   no HTTPS endpoint anywhere to point testssl.sh at, not even a locally-scannable one. This is the same
   category of gap as R-20's real k3s VPS, R-21's real CD deploy target, and R-22's real object-storage
   account: real value was delivered (Postgres connections are genuinely encrypted end-to-end; cert-manager's
   issuance mechanics are genuinely proven on kind), but the literal external-scan criterion requires
   infrastructure this project does not have.

## 17. Alerting

Turns the metrics cataloged in [section 8](#8-monitoring--observability) into actual alerts. Before this
section, the only "alerting" in this repo was a code comment (`counter_drift_reconcile_total ... alert if
> 0`) — nothing evaluated it, nothing fired, nothing was delivered anywhere. R-24 closes that gap.

### Overview

Config lives entirely under `deploy/observability/` and is deployed as five new docker-compose services —
`prometheus`, `alertmanager`, `grafana`, `blackbox_exporter`, `pushgateway` — all gated behind
`profiles: ["observability"]` (the same mechanism `k6` already uses for `profiles: ["loadtest"]`), so a plain
`docker compose up` is unaffected. A sixth service, `alert-test-receiver`, exists only to make the "alert
delivers end-to-end" acceptance criterion verifiable locally (see below) — it is not a real notification
channel and must be swapped for a real one (`slack_configs`, `pagerduty_configs`, etc. in
`deploy/observability/alertmanager/alertmanager.yml`) before any real deployment.

```
make observability-up      # start prometheus/alertmanager/grafana/blackbox_exporter/pushgateway
make observability-check   # local promtool/amtool syntax validation, no containers needed
make observability-down    # stop them
make alert-drill           # full acceptance drill — see "Verifying the Acceptance Criteria" below
```

| Service | Host port | Purpose |
|---|---|---|
| Prometheus | 9095 (container 9090) | scrape + rule evaluation |
| Alertmanager | 9093 | alert routing |
| Grafana | 3000 | the 2 dashboards below, auto-provisioned |
| blackbox_exporter | 9115 | actively probes `/readyz` (no in-app metric exists for it — see `internal/http/middleware/metrics.go`'s explicit `/healthz`/`/readyz` exclusion) |
| Pushgateway | 9094 (container 9091) | receives `scripts/backup.sh`'s result metric |
| alert-test-receiver | 9096 | **verification only** — logs received webhook POSTs to stdout |

### Alert Catalog

| Alert | Signal | Severity | Meaning |
|---|---|---|---|
| `StockCounterDriftDetected` | `counter_drift_reconcile_total` increase | critical | `ReconcileCounters` had to correct a `ticket_stock` row — the stock invariant's safety net caught real drift |
| `StockCounterReconcileFailed` | `counter_reconcile_failed_total` increase | critical | An activity's counter could not be repaired: its real rows violate the stock invariant (data corruption from outside the app). Quarantined from expiry; needs manual surgery — see "Incident & Fix" below |
| `HighErrorRate` | 5xx ratio of `http_requests_total` > 1% (5m) | warning | Error budget burn |
| `ReadinessProbeFailing` | blackbox `probe_success` on `/readyz` == 0 (2m) | critical | Postgres or Redis dependency check is failing |
| `QueueDepthNearCapacity` | `queue_depth` > 900 (5m) | warning | Hardcoded to ~90% of `QUEUE_SIZE`'s default (1000) — **must be updated by hand if `QUEUE_SIZE` is overridden**, since `QUEUE_SIZE` itself is not exposed as a metric |
| `CleanupTickTimeout` | `cleanup_tick_total{result="timeout"}` increase | warning | Expiry/reconciliation falling behind `CLEANUP_INTERVAL` |
| `DBConnectionPoolSaturation` | `rate(db_connections_waited_total)` > 0 (1m) | warning | Requests are queuing for a DB connection |
| `BackupJobFailed` | `backup_last_run_success == 0` or metric absent 26h | critical | Nightly backup failed, or isn't running at all |

Full PromQL is in `deploy/observability/prometheus/rules/alerts.yml`.

### Dashboards

- **API Golden Four Signals** (`api-golden-signals.json`) — traffic, errors, latency (p95/p99), saturation
  (in-flight requests, DB pool, goroutines).
- **Stock & Queue Health** (`stock-queue-health.json`) — queue depth vs. capacity, admission rate, reservation
  lifecycle rates, counter drift corrections (should stay flat at zero), cleanup tick health.

### Failure Modes

**Symptom:** Prometheus's Status → Targets page shows a target as `down`.
**Cause:** The target container isn't running, or (for `ticket-api`'s `api2` target specifically) `docker-compose.dual.yml` isn't active — that target is expected to show `down` in single-replica dev.
**Resolution:** `docker compose ps` to confirm the target's container is actually up; for anything other than the known `api2` case, check `docker compose logs <service>`.

---

**Symptom:** A rule's condition looks true (e.g. `queue_depth` is clearly over 900) but the alert never fires.
**Cause:** Usually the `for:` duration hasn't elapsed yet, or the rule file failed to load.
**Resolution:** Check `$PROM_URL/rules` for load errors first; if the rules loaded fine, check the alert's `for:` in `alerts.yml` against how long the condition has actually been true.

---

**Symptom:** Alertmanager's `/api/v2/alerts` shows the alert as `active`, but `alert-test-receiver`'s logs show nothing.
**Cause:** `alert-test-receiver` isn't running (it's started separately from the rest of the observability stack — see `make alert-drill`), or a compose network/DNS issue between `alertmanager` and `alert-test-receiver`.
**Resolution:** `docker inspect ticket-alert-test-receiver` to confirm it's up; `docker compose logs alertmanager` for delivery errors.

---

**Symptom:** `backup_last_run_success` never appears in Prometheus.
**Cause:** `PUSHGATEWAY_URL` isn't set when `scripts/backup.sh` runs, or the `pushgateway` container isn't up.
**Resolution:** Confirm `PUSHGATEWAY_URL` is exported (see `.env.example`) and `make observability-up` has been run before `make backup`.

---

**Symptom:** `QueueDepthNearCapacity` fires at the wrong depth (too early or too late relative to real queue saturation).
**Cause:** The rule's `900` threshold is a hardcoded constant tracking `QUEUE_SIZE`'s *default* (1000) — `QUEUE_SIZE` itself isn't a Prometheus metric, so nothing keeps them in sync automatically.
**Resolution:** If the deployment overrides `QUEUE_SIZE`, update the threshold in `deploy/observability/prometheus/rules/alerts.yml` to match (documented limitation, not a bug).

---

**Symptom:** `StockCounterReconcileFailed` is firing, and the api ERROR log repeats `counter reconciliation rejected by CHECK constraint` every cleanup tick with the same activity IDs.
**Cause:** Those activities' *real* reservation rows violate the stock invariant (more active+confirmed than total) — a state the app cannot produce itself; something wrote rows out-of-band (manual SQL, inconsistent restore). No counter value can represent this, so auto-reconciliation is impossible by design and the activities are quarantined from expiry processing.
**Resolution:** Manual data surgery, deliberately not automated. Follow the steps under "Incident & Fix: ReconcileCounters Cascade Wedge" at the end of this section; once the excess rows are repaired, the next tick reconciles and expiry resumes automatically.

### Verifying the Acceptance Criteria

The roadmap's R-24 entry states two criteria:

1. **"amtool validates rule syntax in CI"** — `.github/workflows/ci.yml`'s `lint` job runs `promtool check
   config`, `promtool check rules`, and `amtool check-config` against every file in
   `deploy/observability/`. (Technically `amtool` only validates Alertmanager's own config; rule syntax is
   `promtool`'s job — both run, which is a more accurate reading of "validate rule syntax" than the literal
   tool name.) Locally: `make observability-check`.

2. **"Manually trigger a drift, verify alert delivers end-to-end"** — met, actually run (2026-07-11), not
   simulated. `scripts/alert-drill.sh` injects a real `ticket_stock` counter drift against the live dev
   database (a phantom already-expired `active` reservation on a real headroom-checked activity, with its
   activity's `active_reservations` zeroed in the same transaction), then polls the app's `/metrics`,
   Prometheus's `/api/v1/alerts`, and Alertmanager's `/api/v2/alerts` in turn, finishing by confirming
   `alert-test-receiver` actually logged the delivered webhook. Real output:
   ```
   ==> Picking a target activity/user and capturing baselines...
   ==> Using activity_id=27 user_id=72dcfece-673f-40f1-a333-4d266d12b852
   ==> Baseline counter_drift_reconcile_total=0, receiver log lines=1
   ==> Injecting drift (phantom expired reservation + zeroed active_reservations counter, atomically)...
   ==> Drift injected.
   ==> Waiting for counter_drift_reconcile_total to increase (CLEANUP_INTERVAL default 5s)...
   ==> counter_drift_reconcile_total: 0 -> 1
   ==> Waiting for Prometheus to mark StockCounterDriftDetected as firing...
   ==> Prometheus alert state: firing
   ==> Waiting for Alertmanager to route StockCounterDriftDetected...
   ==> Alertmanager alert status: active
   ==> Checking alert-test-receiver logs for delivery evidence...
   ==> alert-test-receiver logged a request containing 'StockCounterDriftDetected'.
   ==> Alert drill PASSED — drift was detected, reconciled, alerted, routed, and delivered end-to-end.
   Timing breakdown:
     pick target + baseline:        0s
     inject drift:                  0s
     drift detected (metric):       2s
     Prometheus firing:             23s
     Alertmanager active:           0s
     receiver delivery confirmed:   0s
     TOTAL:                         25s
   ```
   The 23s Prometheus-firing step is the dominant cost — two `scrape_interval: 10s` cycles plus evaluation,
   not `for:` duration (`StockCounterDriftDetected` uses `for: 0s`). Also confirmed independently before this
   run: `BackupJobFailed` genuinely fired on its own (zero setup) the first time the observability stack came
   up, because no backup had ever been pushed to Pushgateway yet (`absent_over_time` correctly treating "never
   ran" as failure) — and cleared itself within one scrape after a real `PUSHGATEWAY_URL=... make backup`.
   **A real, separate bug was found while producing this evidence** (by manual reproduction of the same
   drift-injection mechanism, before the drill script's headroom check existed) — see "Incident &
   Fix: ReconcileCounters Cascade Wedge" below. It has since been fixed.

### Incident & Fix: ReconcileCounters Cascade Wedge (found and fixed 2026-07-11)

Discovered 2026-07-11 while producing the acceptance evidence above (not introduced by R-24 — a latent
defect in `ReconcileCounters` dating to R-16 / Decision 27), **fixed the same day** as its own follow-up
change (repository + cleanup-service logic, deterministic regression tests, plus the
`StockCounterReconcileFailed` alert above).

**The original mechanism**: `ReconcileCounters` recomputed `active_reservations` for *every* activity in
one atomic `UPDATE ... FROM (SELECT ... GROUP BY activity_id) sub` statement. If recomputing *any one*
activity's count would violate `chk_ts_active_plus_confirmed_le_total` — possible only when the activity's
*real rows* violate the stock invariant, e.g. a sold-out activity (`total_quantity == confirmed_quantity`)
with an extra `active` reservation injected outside the app (manual SQL, bad restore) — the *entire*
statement rolled back, for every activity. And because `ExpireReservationsBatch` was also all-or-nothing
(one transaction per batch, oldest-first pick, so the poisoned row was selected every time and its counter
decrement guard could never pass), *all* expiry stalled system-wide too. Both safety mechanisms repeated
the same failure every `CLEANUP_INTERVAL` tick, forever, until manual cleanup. Observed live: 88
consecutive identical Jaeger `ReservationRepo.ReconcileCounters` error spans over ~7.5 minutes
(`pq: ... violates check constraint "chk_ts_active_plus_confirmed_le_total"`), matching
`"counter reconciliation failed"` application logs, and reservations on *healthy* activities stuck
`active` for 3+ minutes; resolved that day by hand-cancelling the phantom row.

**The fix (2026-07-11)**:

1. `ReconcileCounters` (`internal/repository/reservation_repo.go`) now corrects each drifted activity in
   its own statement. An activity whose recompute the CHECK constraint rejects (SQLSTATE `23514`) is
   collected and reported (`fixed, failed, err` return) instead of rolling back the others.
2. `ExpireReservationsBatch` accepts an exclusion list; `CleanupService.runOnce` quarantines the
   unfixable activities for the remainder of the tick, so every healthy activity's expiry proceeds in the
   *same* tick. The quarantine is tick-local — next tick retries from scratch (one ERROR log + metric
   increment per tick until the corruption is repaired by hand, which is intentional: the condition is
   un-auto-fixable by design, since silently clamping the counter would hide real oversell).
3. New `counter_reconcile_failed_total` metric + `StockCounterReconcileFailed` critical alert (see
   catalog above) make the failure mode directly visible instead of only inferable from logs.

**Regression coverage**: `TestReconcileCounters_PoisonedActivityDoesNotBlockOthers` (repo),
`TestExpireReservationsBatch_ExcludesActivities` (repo),
`TestCleanupServiceRealDB_PoisonedActivityQuarantined` (service integration — the full live incident as a
deterministic test), `TestCleanupRunOnce_UnfixableActivityQuarantined` (service unit), and
`TestReconcileCounters_ConcurrentWithCreateReservation` (per-activity reconcile racing live creates,
`-race`).

**Manual surgery when `StockCounterReconcileFailed` fires**: get the activity IDs from the api ERROR log
(`"counter reconciliation rejected by CHECK constraint..."`), inspect why the activity's real rows exceed
its stock (`SELECT` the `active` reservations vs. `ticket_stock`), and repair the rows — typically by
cancelling the injected/excess reservation (`UPDATE reservations SET status='cancelled' WHERE id=...`).
The next cleanup tick then reconciles and expiry resumes for that activity automatically.
