# Ticket Ordering System

[![CI](https://github.com/Ian920511/ticket-system/actions/workflows/ci.yml/badge.svg)](https://github.com/Ian920511/ticket-system/actions/workflows/ci.yml)
[![CodeQL](https://github.com/Ian920511/ticket-system/actions/workflows/codeql.yml/badge.svg)](https://github.com/Ian920511/ticket-system/actions/workflows/codeql.yml)
[![Go](https://img.shields.io/badge/Go-1.26-00ADD8?logo=go&logoColor=white)](go.mod)
[![License: MIT](https://img.shields.io/badge/License-MIT-blue.svg)](LICENSE)

A high-concurrency ticket reservation system built to explore correctness, performance, and system stability under extreme load. Built iteratively using a failure-driven approach — starting from a broken naive implementation and evolving toward a production-grade design.

---

## 🎯 Start Here — 5-Minute Tour

**The one hard problem this project solves: never oversell a ticket, no matter the concurrency.**

Proven under load: **3,000 users racing for 1,000 tickets → exactly 1,000 succeed, 2,000 get a
clean "sold out", and zero 5xx / timeouts / hung requests.** Re-run as a 30,000-arrival spike at
400 req/s with *production* queue settings — same exact-sellout result, still zero overselling.
After every run, SQL confirms the stock counter equals the actual reservation rows and there are
zero invariant violations. *(see `docs/experiments.md` → "Sellout at Scale", 2026-07-14)*

**See it for yourself in ~30 seconds:** complete [Quick Start](#quick-start) (two steps — the
stack refuses to start before you do), then run `make demo-sellout`. It fires a concurrent
reservation burst at a fresh small-stock tier and prints the SQL proof that exactly the stock
sells and zero overselling occurs. It spends 9 of the 10 requests in the per-IP `auth` bucket,
so run it as your *first* API call after startup — otherwise wait a minute for the window to roll.

**And the limit of that claim:** sell throughput is capped by a *global* admission window
(`W = 8`), so adding replicas does not raise it — ~480 reservations/s is the ceiling, by design,
because every reservation for a tier contends for one row. → [Scaling
Ceiling](#scaling-ceiling--and-why-more-replicas-dont-raise-it)

If you only read three things, read these:

1. **The atomic sell decision.** Availability check and reservation increment happen in a single
   SQL statement — a conditional `UPDATE ticket_stock SET active_reservations = active_reservations + n
   WHERE activity_id = $1 AND tier_id = $2 AND (total_quantity - confirmed_quantity - active_reservations) >= n`.
   Both key columns are pinned because a `ticket_stock` row is one *tier*, not one activity. Zero
   rows affected means sold out, not a system error. → [`internal/repository/reservation_repo.go`](internal/repository/reservation_repo.go)

2. **The database physically cannot oversell — even if the app logic is wrong.** A
   `CHECK (active_reservations + confirmed_quantity <= total_quantity)` constraint on `ticket_stock`
   is the hard backstop under the atomic UPDATE. →
   [`migrations/20260320000001_create_ticket_stock.sql`](migrations/20260320000001_create_ticket_stock.sql)

3. **A real Postgres MVCC race, found and fixed.** The sell check is a single-row counter, not a
   cross-table `COUNT(*)` — because Postgres's EvalPlanQual re-check of a blocked `UPDATE` re-reads
   the locked row but *not* a correlated subquery against another table, which could let a stale
   availability check slip through and oversell. Reproduced deterministically with `pg_sleep`. →
   [`docs/decisions.md`](docs/decisions.md) (Decision 27); test
   `TestCreateReservation_ConcurrentBlockedUpdate_NoStaleAvailabilityCheck` in
   [`internal/repository/reservation_repo_test.go`](internal/repository/reservation_repo_test.go)

Want more? [Architecture](#system-architecture) · [Run it in 2 steps](#quick-start) ·
[Testing](#testing). Full engineering narrative lives in `docs/decisions.md` (30 ADRs).

---

## Table of Contents

- [Start Here — 5-Minute Tour](#-start-here--5-minute-tour)
- [System Architecture](#system-architecture)
- [Tech Stack](#tech-stack)
- [Quick Start](#quick-start)
- [Deployment](#deployment)
- [API Overview](#api-overview)
- [Testing](#testing)
- [Observability](#observability)
- [Configuration Reference](#configuration-reference)
- [Engineering Approach](#engineering-approach)

---

## System Architecture

### Request Flow

```
Client Request
     │
     ▼
┌─────────────────────────────────────────────────────────┐
│  Chi Router                                              │
│                                                         │
│  Middleware Chain (in order):                           │
│  1. OTel (trace context)                                │
│  2. CORS                                                │
│  3. Request ID                                          │
│  4. Max Body Size (1 MB)                                │
│  5. Prometheus Metrics                                  │
│  6. Structured Logger                                   │
│  7. Panic Recoverer (innermost, so 5–6 observe the 500) │
│  8. RequireAuth → RequireActive → RequireAdmin (route)  │
└───────────────────┬─────────────────────────────────────┘
                    │
                    ▼
           ┌────────────────┐
           │  HTTP Handler  │
           └───────┬────────┘
                   │
                   ▼
           ┌────────────────┐
           │    Service     │
           │  (business     │
           │   logic +      │
           │   retry)       │
           └───────┬────────┘
          ┌────────┴────────┐
          ▼                 ▼
  ┌──────────────┐  ┌──────────────┐
  │ Redis Queue  │  │  Repository  │
  │  (FIFO gate) │  │   (DB layer) │
  └──────┬───────┘  └──────┬───────┘
         │                 │
         ▼                 ▼
     ┌───────┐       ┌──────────┐
     │ Redis │       │ Postgres │
     └───────┘       └──────────┘
```

### Reservation Lifecycle

```
POST /v1/reservations
        │
        ▼
 Enqueue(userID) ──► Redis waiting ZSET (ZADD, seq-scored FIFO)
        │                     │
        │              admission: rank < W AND
        │              admitted count < W (shared Lua)
        ▼
 WaitTurn(token) ──── polls own ZRANK (adaptive interval)
        │
        ▼
 CreateReservation (DB)
  ├── Conditional UPDATE on ticket_stock (atomic availability check)
  │   WHERE activity_id = $1 AND tier_id = $2
  │     AND (total_quantity - confirmed_quantity - active_reservations) >= $3
  ├── Increment ticket_stock.active_reservations
  └── Insert reservation (status=active, TTL=30s)
        │
        ▼
 201 {"reservation_id": "uuid"}
        │
        ├──────────────────────────────────┐
        │  (user has 30s to confirm)       │  (user cancels early)
        ▼                                  ▼
POST /v1/reservations/{id}/confirm    DELETE /v1/reservations/{id}
        │                                  │
        ▼                                  ▼
 ConfirmReservation (DB transaction)  CancelReservation (DB transaction)
  ├── Check status=active AND          ├── Check status=active AND owner
  │   expires_at > now()               ├── Set reservation status=cancelled
  ├── Conditional UPDATE ticket_stock   └── Decrement ticket_stock
  │   SET confirmed_quantity  += $3,        .active_reservations
  │       active_reservations -= $3         204 (slot released immediately)
  │   WHERE activity_id = $1
  │     AND tier_id = $2
  │     AND confirmed_quantity + $3 <= total_quantity
  │     AND active_reservations >= $3
  │   ├── 0 rows affected →
  │   │   ErrActiveReservationsDrift (500)
  │   └── 1 row affected → continue
  ├── Create order record (idempotent)
  └── Set reservation status=confirmed
        │
        ▼
 200 {} (ticket secured)


Background cleanup (every 5s):
  expired active reservations ──► status=expired
                                   ticket_stock.active_reservations decremented
  counter mismatch detected    ──► ReconcileCounters() auto-heals active_reservations
                                   counter_drift_reconcile_total metric incremented
```

### Scaling Ceiling — and why more replicas don't raise it

The obvious follow-up to "3,000 users, zero oversell" is "so run it for 300,000." The honest
answer is that **adding replicas does not increase sell throughput at all**, and it is worth
being precise about why.

Every reservation for a ticket tier contends for one `ticket_stock` row. Past the point where
that row lock saturates, more concurrency stops becoming throughput and starts becoming lock
waits, exhausted pool connections, and timeouts. So the queue admits only
`QUEUE_ADMISSION_WINDOW` (**W**, default 8) reservation transactions at a time — and because the
admission ZSETs live in shared Redis, **W is global, not per replica**. Two pods and forty pods
both run at most 8 concurrent reservations.

```
throughput  ≈  W ÷ time-per-transaction
            ≈  8 ÷ 11ms  ≈  727/s theoretical,  ~480/s measured
```

That cap is deliberate — it is what turns "ten thousand callers pile onto a row lock and all time
out" into "eight are working, the rest hold a fair FIFO position," which is why saturation
produces clean 409s instead of 5xx. The HPA in `overlays/prod` cannot help either: the bottleneck
is a lock, so CPU never reaches its scale-up target.

The genuine design gap is not the cap but its **granularity**. `Queue.Enqueue(ctx, userID)` has no
activity or tier dimension, so ten activities owning ten independent `ticket_stock` rows — rows
that never contend and could sell fully in parallel — still share one W and one FIFO. One
ten-thousand-person concert stalls sales for every unrelated event on the platform.

Where it would go next, in order:

| Step | Buys | Costs |
|---|---|---|
| Key the queue per tier (`ticket:queue:v2:{tier}:z`) | Removes cross-activity blocking; W becomes a per-tier budget | Nothing structural — the ceiling for one hot tier is unchanged |
| Shard a tier's stock across N rows, hash requests to a bucket, borrow across buckets on exhaustion | Removes the single hot row, the actual ceiling | "Tickets remaining" is no longer one query; needs periodic rebalancing |
| Front the database with PgBouncer | Decouples app connection count from backend capacity | One more component in the critical path |

Also worth stating plainly: every queue operation targets a single Redis key, so Redis Cluster
cannot shard this workload, and Redis is a hard dependency — if it is down, `Enqueue` fails and
reservations stop. Full reasoning in `docs/decisions.md` (Decision 26, 2026-07-26 addendum).

---

## Tech Stack

| Layer | Technology |
|-------|-----------|
| Language | Go 1.26 |
| Database | PostgreSQL 16 (goose migrations) |
| Cache / Queue | Redis 7 |
| HTTP Router | chi v5 |
| Auth | JWT (golang-jwt/jwt/v5), bcrypt |
| Metrics | Prometheus (client_golang) |
| Tracing | OpenTelemetry v1.44 → Jaeger |
| API Docs | Swagger / swaggo |
| Load Testing | k6 (Grafana) |
| Containerization | Docker + Docker Compose |

---

## Quick Start

### Prerequisites

Needed to run the stack:

- Docker + Docker Compose (v2.24+, for `env_file` with `required: false`)
- `make`, `curl`, `openssl` — used from step 1 onward
- `jq` (used by the curl examples below)

Needed for the optional sections:

| Tool | Needed for |
|------|-----------|
| Go **1.26.5+** (matching `go.mod`; earlier 1.26.x will refuse to build) | seeding demo data, `make test*` |
| [k6](https://grafana.com/docs/k6/latest/set-up/install-k6/) | the load tests run natively (`k6 run loadtest/hotspot.js`); the smoke/load tests can use the containerized `k6` compose service instead |
| `kubectl` + [kind](https://kind.sigs.k8s.io/) | the `make k8s-*` targets in [Deployment](#deployment) |
| [goose](https://github.com/pressly/goose) CLI | `make migrate-test` only — the test suites apply migrations themselves via embedded goose, so this is not needed to run tests |

### 1. Create `.env` and set real secrets

```bash
cp .env.example .env
```

Edit `.env` and replace the three placeholder values — the placeholders are
intentionally invalid (`JWT_SECRET` and `PAYMENT_WEBHOOK_SECRET` must be at
least 32 characters; startup exits otherwise):

| Variable | Set to |
|----------|--------|
| `POSTGRES_PASSWORD` | any password (avoid `@ / : #` — it is interpolated into a DSN) |
| `JWT_SECRET` | output of `openssl rand -hex 32` |
| `PAYMENT_WEBHOOK_SECRET` | output of `openssl rand -hex 32` |

### 2. Generate the TLS cert and start all services

```bash
make up
```

Equivalent to `make db-certs && docker compose up -d`. The `postgres` service
runs with `ssl=on` and needs a self-signed cert/key that is gitignored;
`make db-certs` generates it and is idempotent, so `make up` is safe to re-run.

The first run builds the API image (takes a few minutes). This starts: `api` (8080), `postgres` (5432), `redis` (6379), `jaeger` (16686), plus the test database `postgres-test` (5433) and a one-shot `migrate-test` job that migrates it and then exits — `Exited (0)` for `ticket-migrate-test` in `docker compose ps` is the expected steady state, not a failure.

> Compose refuses to start if `POSTGRES_PASSWORD`, `JWT_SECRET`, or
> `PAYMENT_WEBHOOK_SECRET` is unset, and names the missing one. This is
> deliberate: an empty password lets Postgres initialize a cluster *without*
> the `ticketdb` database, after which `pg_isready` reports healthy while the
> API crash-loops on `FATAL: database "ticketdb" does not exist`. If you hit
> that state from an older checkout, reset the volume with `docker compose down -v`.

Note: the initial migration used to seed a `demo activity` row; migration `20260713060258` removes it automatically (skipped if the row has ever been referenced).

### Verify

```bash
# Liveness
curl http://localhost:8080/healthz

# Readiness (checks DB + Redis)
curl http://localhost:8080/readyz

# Metrics (compose publishes 9090:9090 to the host; in Kubernetes the port stays cluster-internal)
curl -s http://localhost:9090/metrics | head -5
```

### Explore the API

Open the Swagger UI in your browser:

```
http://localhost:8080/swagger/index.html
```

### Typical Flow

A fresh database has no activities — seed the demo data first (see
[Seeding](#seeding); requires Go):

```bash
DATABASE_URL="postgres://ticket:<your POSTGRES_PASSWORD>@localhost:5432/ticketdb?sslmode=require" \
  go run ./cmd/seed/
```

```bash
# 1. Register
curl -X POST http://localhost:8080/v1/register \
  -H 'Content-Type: application/json' \
  -d '{"email":"user@example.com","password":"secret123"}'

# 2. Login → get JWT token
TOKEN=$(curl -s -X POST http://localhost:8080/v1/login \
  -H 'Content-Type: application/json' \
  -d '{"email":"user@example.com","password":"secret123"}' | jq -r .token)

# 3. List activities → pick an activity and one of its tiers
ACTIVITY_ID=$(curl -s http://localhost:8080/v1/activities | jq -r '.activities[0].id')
TIER_ID=$(curl -s http://localhost:8080/v1/activities | jq -r '.activities[0].tiers[0].id')

# 4. Reserve a ticket (all three fields are required; don't hardcode IDs —
#    seeded IDs start at 2, and a nonexistent tier_id reads as 409 "sold out")
RES_ID=$(curl -s -X POST http://localhost:8080/v1/reservations \
  -H "Authorization: Bearer $TOKEN" \
  -H 'Content-Type: application/json' \
  -d "{\"activity_id\":$ACTIVITY_ID,\"tier_id\":$TIER_ID,\"quantity\":1}" | jq -r .reservation_id)

# 5. Confirm within 30s (default TTL)
curl -X POST http://localhost:8080/v1/reservations/$RES_ID/confirm \
  -H "Authorization: Bearer $TOKEN"

# --- OR ---

# 5. Cancel the reservation (releases the slot immediately)
curl -X DELETE http://localhost:8080/v1/reservations/$RES_ID \
  -H "Authorization: Bearer $TOKEN"
```

---

## Deployment

Kubernetes manifests live in `deploy/k8s/` — a kustomize `base/` (Deployment ×2, Services, Ingress, PDB,
ConfigMap, and a one-shot migration Job) plus `overlays/{dev,prod}`. Postgres and Redis are deliberately
**not** deployed in-cluster in either overlay — they stay on the same host's docker-compose (or a managed
service), same as this project's compose setup already runs. See `docs/decisions.md` ("Decision 29") for
the full reasoning and `docs/runbook.md` ("Kubernetes Operations") for the complete operational procedure
and failure-mode table.

To smoke-test it locally against a throwaway [kind](https://kind.sigs.k8s.io/) cluster:

```bash
brew install kind
cp deploy/k8s/overlays/dev/secret/secrets.env.example deploy/k8s/overlays/dev/secret/secrets.env
# edit secrets.env: POSTGRES_PASSWORD must match this repo's own .env, plus two openssl rand -hex 32 values
make k8s-dev-up    # cluster up, image built+loaded, migrations run, Deployment rolled out
make k8s-smoke     # port-forward + k6 run loadtest/smoke.js against it
make k8s-dev-down  # tear down the kind cluster
```

`make k8s-smoke` runs the same `loadtest/smoke.js` as the [k6 section](#k6-load-tests), so it
needs the same load-test admin account seeded first — the dev overlay points at this repo's own
compose Postgres, so seeding it once covers both. Run the `loadtest/seed/main.go` command from
[Smoke Test](#smoke-test--quick-sanity-check-1-vu-30s) before `make k8s-smoke`, or its `setup()`
aborts with `Admin login failed`.

`make k8s-dev-up` runs 2 replicas behind a PodDisruptionBudget — killing one pod (`make k8s-kill-pod`)
or a rolling restart (`kubectl rollout restart deployment/ticket-api -n ticket-system`) should never
produce a failed request; this is exactly what R-20's acceptance criteria verify.

TLS termination is handled at the Ingress via cert-manager (R-23) — `make k8s-dev-up` now also installs
cert-manager and applies a per-overlay `ClusterIssuer` (self-signed on dev/kind, an aspirational Let's
Encrypt ACME issuer on prod) before deploying. On kind this proves cert-manager actually issues a working
certificate (`make k8s-cert-check`), but doesn't prove live HTTPS traffic through the Ingress itself — kind
has no ingress controller installed, unlike k3s's built-in Traefik. See `docs/runbook.md` ("TLS /
cert-manager" and "16. TLS / Transport Security") for the full picture, including what's honestly left
unverified.

---

## API Overview

Base path: `/v1`
Authentication: `Authorization: Bearer <jwt>`

| Method | Path | Auth | Description |
|--------|------|------|-------------|
| GET | `/healthz` | — | Liveness probe |
| GET | `/readyz` | — | Readiness probe (DB + Redis) |
| GET | `/swagger/*` | — | Interactive API docs |
| POST | `/v1/register` | — | Register new user |
| POST | `/v1/login` | — | Login, returns access + refresh tokens |
| POST | `/v1/refresh` | — | Rotate refresh token, returns a new token pair |
| POST | `/v1/logout` | Public | Revoke the presented refresh token (no Bearer token: the caller is identified by the `refresh_token` in the body, so logout still works after the access token expires) |
| GET | `/v1/activities` | — | List activities (keyset-paginated, `?limit=&after_id=`, default 20, max 100; response carries `next_cursor`) |
| GET | `/v1/activities/{id}` | — | Get activity details |
| POST | `/v1/payments/webhook` | — (HMAC-signed) | Payment provider callback; idempotent on `provider_payment_id` |
| POST | `/v1/reservations` | User | Create pending reservation |
| POST | `/v1/reservations/{id}/confirm` | User | Confirm pending reservation |
| POST | `/v1/reservations/{id}/checkout` | User | Extend into a payment window, create a pending_payment order, request a payment intent (idempotent) |
| GET | `/v1/reservations/{id}` | User | Get reservation details |
| DELETE | `/v1/reservations/{id}` | User | Cancel active reservation |
| GET | `/v1/users/me` | User | My profile + reservations + orders |
| GET | `/v1/orders` | User | My orders (keyset-paginated, `?limit=&after_created_at=&after_id=`, default 20, max 100; response carries `next_cursor`) |
| POST | `/v1/orders/{id}/refund` | User | Request a refund for a paid order (202; completed by the `charge.refunded` webhook) |
| POST | `/v1/activities` | Admin | Create activity |
| PUT | `/v1/activities/{id}` | Admin | Update activity metadata (`name`, `max_tickets_per_user`) — pricing and capacity live on tiers, see the tier endpoint below |
| POST | `/v1/activities/{id}/tiers` | Admin | Add a ticket tier to an activity |
| PUT | `/v1/activities/{id}/tiers/{tierId}` | Admin | Update a tier (name, total_tickets, price_cents, currency) |
| GET | `/v1/admin/users` | Admin | List all users (paginated, `?limit=&offset=`, default 20, max 100) |
| POST | `/v1/users/{id}/role` | Admin | Change a user's role (`user`/`admin`) |
| POST | `/v1/users/{id}/ban` | Admin | Ban a user |
| DELETE | `/v1/users/{id}/ban` | Admin | Unban a user |

### Notable Status Codes

| Code | Meaning |
|------|---------|
| 200 | Success (confirm, GET endpoints) |
| 201 | Reservation / resource created successfully |
| 202 | Refund accepted — settled asynchronously by the `charge.refunded` webhook |
| 204 | No content: reservation cancelled, user banned/unbanned, role changed |
| 400 | Invalid input (UUID parse failure, validation error) |
| 401 | Missing or invalid JWT token |
| 403 | Banned user / resource owned by another user / non-admin on admin route |
| 404 | Resource not found |
| 408 | Queue timeout — try again |
| 409 | Sold out / duplicate reservation / already purchased / already confirmed / activity capacity violation |
| 410 | Reservation expired or already cancelled |
| 413 | Request body exceeds `MAX_BODY_BYTES` (default 1 MB) |
| 429 | Queue full / rate limited / retry limit exceeded |
| 500 | System error; also returned when counter drift (`ErrActiveReservationsDrift`) is detected during confirm |
| 502 | Payment provider call failed (checkout / refund) |
| 503 | `/readyz` — DB or Redis unavailable; also `POST /v1/reservations` once the queue is closed during graceful shutdown |

---

## Testing

All test commands go through the `Makefile`; CI runs the same targets.

### Unit Tests (no database or Redis required)

Runs every package with `go test -race ./...` — tests that need PostgreSQL or
Redis skip themselves when the corresponding env var is unset:

```bash
make test
```

### Integration Tests (requires PostgreSQL; Redis optional)

Covers the repository, queue, and service packages. Uses the `postgres-test`
container (port 5433, in-memory tmpfs for speed) — `make up` already started it,
so this needs no extra setup:

```bash
make test-integration

# Include the real-Redis queue cases (skipped when TEST_REDIS_URL is unset):
TEST_REDIS_URL=localhost:6379 make test-integration
```

> `postgres-test` is pinned to the credentials `ticket:ticket` regardless of the
> `POSTGRES_PASSWORD` you chose in step 1 — it is a disposable tmpfs database and
> CI uses the same fixed DSN. That is why the Makefile's default
> `TEST_DATABASE_URL` works unmodified.

> Schema setup is automatic: the repository/service/e2e `TestMain`s apply the
> real goose migrations (embedded via `migrations/embed.go`, idempotent), so a
> fresh tmpfs database needs no manual `goose up` before running tests.
> `make migrate-test` applies them manually if needed.
>
> The `migrate-test` compose service bakes migrations into its image at build
> time — run `docker compose build migrate-test` before using it, or a stale
> image will silently migrate to an old version. Tests don't need it.

### All Tests

```bash
make test-all
```

> The target runs with `-p 1`, required to prevent parallel `TRUNCATE` conflicts between packages that share the test database, and to serialize the first-run migrations each package's `TestMain` applies.
>
> It also forces `-count=1`: without it, an unchanged source tree makes `go test` replay cached
> `ok` results without touching the database at all — which silently defeats the point of a full
> verification run (e.g. against a freshly recreated test DB).

### E2E Tests

Full reservation flow against a running database (register → login → reserve → confirm):

```bash
make test-e2e
```

### k6 Load Tests

#### Smoke Test — quick sanity check (1 VU, 30s)

Exercises all endpoints: health, activities, register, login, reserve, confirm.

Two prerequisites (mirroring what `.github/workflows/loadtest.yml` does):

1. Seed the load-test admin the script's `setup()` logs in as:

   ```bash
   go run ./loadtest/seed/main.go \
     --db-url "postgres://ticket:<your POSTGRES_PASSWORD>@localhost:5432/ticketdb?sslmode=require" \
     --email admin@loadtest.test --password 'AdminLoad123!'
   ```

2. Disable rate limiting — each iteration registers + logs in, which trips the
   default per-IP `auth` bucket (10/min) and blows the <1% error threshold.
   Set `RATE_LIMIT_ENABLED=false` in `.env`, then `docker compose up -d api`.
   (Revert it afterwards.)

```bash
docker compose --profile loadtest run --rm k6 run /loadtest/smoke.js
```

Thresholds: p95 < 500ms, error rate < 1%

#### Load Test — sustained concurrent load (5 min)

Two concurrent scenarios:

| Scenario | VUs | Pattern | Thresholds |
|----------|-----|---------|------------|
| `browse` | 30 constant (default) | GET /activities + detail | p95 < 300ms |
| `reservation_flow` | 0→10→0 (ramp, default) | register → login → reserve → confirm | p95 < 1,000ms |

```bash
docker compose --profile loadtest run --rm k6 run /loadtest/load.js
```

VU counts default to a light sanity check. Override `BROWSE_VUS`/`RESERVATION_VUS` to
reproduce the pool-saturation scenario (up to 1,333 VUs) documented in
`docs/experiments.md`'s DB Connection Pool Sizing experiment:

```bash
BROWSE_VUS=1000 RESERVATION_VUS=333 \
  docker compose --profile loadtest run --rm -e BROWSE_VUS -e RESERVATION_VUS k6 run /loadtest/load.js
```

Overall error rate threshold: < 5%. Note that k6's `http_req_failed` counts every 4xx —
including expected 409 sold-out/duplicate responses; the default scenario stays under the
threshold by giving each iteration a fresh user against a large-stock activity, not by
excluding 409s.

#### Single-activity hot-row / sellout scenarios

`loadtest/hotspot.js` drives every request at ONE activity with pre-registered users
(bcrypt kept out of the measurement window). `MODE=churn` (default) loops reserve→cancel for
hot-row throughput measurements; `MODE=sellout` has each user attempt exactly one
reserve-and-hold, for oversell/starvation acceptance:

```bash
k6 run loadtest/hotspot.js
MODE=sellout POOL=400 TOTAL_TICKETS=200 k6 run loadtest/hotspot.js
```

> Both prerequisites from [Smoke Test](#smoke-test--quick-sanity-check-1-vu-30s) apply here too,
> and `setup()` throws rather than degrades if either is missing: it logs in as the load-test
> admin to create the hot activity, then registers `POOL` users in a tight loop — with rate
> limiting on, registration #11 gets a 429 and the run aborts with `setup register failed (429)`.

#### Dual-replica runs

`docker-compose.dual.yml` adds a second API replica (8081/9091) sharing the same Postgres and
Redis. `BASE_URL` accepts a comma-separated host list; VUs are spread across hosts:

```bash
DB_MAX_OPEN_CONNS=45 docker compose -f docker-compose.yml -f docker-compose.dual.yml \
  up -d --force-recreate api api2
BASE_URL=http://localhost:8080,http://localhost:8081 \
  BROWSE_VUS=1000 RESERVATION_VUS=333 k6 run loadtest/load.js
```

(45 = the per-replica pool budget `(max_connections − headroom) / 2`; see
`docs/experiments.md`'s Dual-Replica Connection Budget.)

#### Against a custom host

```bash
BASE_URL=http://localhost:8080 \
ADMIN_EMAIL=admin@loadtest.test \
ADMIN_PASSWORD=AdminLoad123! \
  k6 run loadtest/smoke.js
```

---

## Observability

### Prometheus Metrics (separate port, `:9090`)

Metrics are served on their own port. Docker Compose publishes it to the host
(`9090:9090`), so `curl http://localhost:9090/metrics` works locally; in
Kubernetes the port stays cluster-internal and Prometheus scrapes
`http://api:9090/metrics` from inside the network. To inspect from inside the
container:

```bash
docker exec ticket-api wget -qO- http://localhost:9090/metrics | head -20
```

Metrics are served on a separate port from the API to prevent scraping from skewing measurements.

| Metric | Type | Description |
|--------|------|-------------|
| `http_requests_total` | Counter | Total requests by method/path/status |
| `http_request_duration_seconds` | Histogram | Request latency (buckets: 1ms–5s) |
| `http_requests_in_flight` | Gauge | Current concurrent requests |
| `http_rate_limited_requests_total` | Counter | Rate-limited rejections by path |
| `auth_status_cache_total` | Counter | Auth-state cache lookups: `hit`/`miss` |
| `auth_refresh_rotation_total` | Counter | Refresh token rotations: `rotated`/`reuse_detected`/`banned`/`invalid` |
| `auth_refresh_revocation_total` | Counter | Refresh token revocations by reason: `ban`/`demotion`/`logout`/`reuse_detected` |
| `stock_cache_total` | Counter | Activity stock read-cache lookups: `hit`/`miss`/`error` |
| `queue_depth` | Gauge | Tokens currently waiting in queue |
| `queue_enqueue_total` | Counter | Enqueue results: `success`/`queue_full`/`closed` |
| `queue_wait_duration_seconds` | Histogram | Time from enqueue to WaitTurn |
| `reservation_create_total` | Counter | Create outcomes: `success`/`sold_out`/`queue_full`/`queue_closed`/`queue_timeout`/`already_in_queue`/`already_purchased`/`purchase_limit_exceeded`/`error` |
| `reservation_confirm_total` | Counter | Confirm outcomes: success/expired/drift/error |
| `reservation_cancel_total` | Counter | Cancel outcomes: `success`/`already_cancelled`/`already_confirmed`/`expired`/`error` |
| `reservation_expired_total` | Counter | Cumulative expirations from cleanup |
| `checkout_total` | Counter | Checkout attempts by result |
| `refund_total` | Counter | Refund initiation attempts by result |
| `webhook_events_total` | Counter | Payment webhook events: `success`/`replay`/`no_op`/`invalid_signature`/`unknown_event_type`/`error` |
| `counter_drift_reconcile_total` | Counter | Activity counter corrections by cleanup service |
| `counter_reconcile_failed_total` | Counter | Counter corrections rejected by the stock CHECK constraint (manual intervention required) |
| `http_response_size_bytes` | Histogram | HTTP response body size in bytes |
| `cleanup_expired_per_run` | Histogram | Reservations expired per cleanup tick |
| `cleanup_tick_duration_seconds` | Histogram | Wall-clock time per cleanup tick |
| `cleanup_tick_total` | Counter | Cleanup tick outcomes: `ok`/`timeout` |
| `db_connections_open` | Gauge | Open DB connections (polled every 15s) |
| `db_connections_in_use` | Gauge | In-use DB connections |
| `db_connections_idle` | Gauge | Idle DB connections |
| `db_connections_waited_total` | Counter | Times a connection was waited for |
| `db_connection_wait_duration_seconds_total` | Gauge | Cumulative wait time for DB connections (seconds) |

Example PromQL queries:

```promql
# Error rate over last 5 minutes
rate(http_requests_total{status_code=~"5.."}[5m]) / rate(http_requests_total[5m])

# p95 reservation latency
histogram_quantile(0.95, rate(http_request_duration_seconds_bucket{path="/v1/reservations"}[5m]))

# Queue depth trend
queue_depth

# Sold-out rate
rate(reservation_create_total{result="sold_out"}[1m])
```

### Distributed Tracing (Jaeger)

Enable tracing by setting `TRACING_ENABLED=true` in docker-compose or your environment. Jaeger UI is available at `http://localhost:16686`.

Traces cover the full request path: HTTP handler → queue enqueue/wait → repository operations. Log lines include `trace_id` and `span_id` fields for cross-signal correlation.

The queue decorator chain (`RedisZSetQueue → MetricsQueue → TracedQueue`) wraps each queue operation with spans.

**Trust boundary (R-23):** OTLP export is plaintext gRPC (`otlptracegrpc.WithInsecure()`) — accepted
because the API and Jaeger share the same docker-compose network and never cross a host boundary (the k8s
deployment currently disables tracing entirely, so this isn't exposed in-cluster). See `docs/runbook.md`
section 8 and "16. TLS / Transport Security" if this ever needs to change.

### Structured Logging

Logs are JSON by default (`LOG_FORMAT=json`). Each request log includes:

```json
{
  "time": "2025-01-01T00:00:00Z",
  "level": "INFO",
  "method": "POST",
  "path": "/v1/reservations",
  "status": 201,
  "duration_ms": 12,
  "trace_id": "abc123",
  "span_id": "def456",
  "request_id": "req-xyz"
}
```

Set `LOG_FORMAT=text` for human-readable output during local development.

---

## Configuration Reference

All configuration is via environment variables. Required variables must be set; optional ones fall back to defaults.

### Required

| Variable | Description |
|----------|-------------|
| `DATABASE_URL` | PostgreSQL connection string |
| `REDIS_URL` | Redis `host:port` |
| `JWT_SECRET` | Secret key for JWT signing |
| `PAYMENT_WEBHOOK_SECRET` | HMAC-SHA256 key for verifying payment provider webhook signatures |

### Server

| Variable | Default | Description |
|----------|---------|-------------|
| `SERVER_ADDR` | `:8080` | API listen address |
| `SERVER_READ_HEADER_TIMEOUT` | `5s` | Deadline for reading request headers. Separate from `SERVER_READ_TIMEOUT`, which also covers the body and so must stay generous enough for a slow upload — that makes it useless as a bound on a client that dribbles headers and never finishes them |
| `SERVER_READ_TIMEOUT` | `30s` | HTTP read timeout (headers + body) |
| `SERVER_WRITE_TIMEOUT` | `60s` | HTTP write timeout |
| `SERVER_IDLE_TIMEOUT` | `120s` | HTTP idle timeout |
| `REQUEST_TIMEOUT` | `10s` | Per-request work budget for every reservation route (create/confirm/checkout/get/cancel) and order refund; exceeded → 408 (`0` disables) |
| `READYZ_TIMEOUT` | `2s` | Bounds the whole `/readyz` check. Keep below the readiness probe's `timeoutSeconds` so a hung dependency yields a specific 503 rather than an ambiguous probe timeout (`0` disables) |
| `MAX_BODY_BYTES` | `1048576` | Max request body size (bytes) |
| `SHUTDOWN_TIMEOUT` | `10s` | Graceful shutdown wait |

### Seeding

Run the seed binary manually to insert demo users and activities (idempotent).
The DSN password must match `POSTGRES_PASSWORD` in your `.env`:

```bash
DATABASE_URL="postgres://ticket:<your POSTGRES_PASSWORD>@localhost:5432/ticketdb?sslmode=require" \
  go run ./cmd/seed/
```

Without a host Go toolchain, run the copy baked into the image instead:

```bash
docker compose exec api /app/seed
```

This creates: `admin@ticket.test` / `Admin123!` (admin), `user1-3@ticket.test` / `User123!` (users), `banned@ticket.test` / `User123!` (banned), and 4 sample activities (200 / 500 / 50 / 10 tickets; IDs start at 2).

### Database

| Variable | Default | Description |
|----------|---------|-------------|
| `DB_MAX_OPEN_CONNS` | `50` | Max open connections in pool |
| `DB_MAX_IDLE_CONNS` | `10` | Max idle connections in pool |
| `DB_CONN_MAX_LIFETIME` | `30m` | Connection max lifetime |
| `DB_CONN_MAX_IDLE_TIME` | `5m` | How long a connection may sit idle before being closed |

These three are read by `docker-compose.yml`, not by the Go binary — they
initialize the `postgres` container and must stay consistent with the
`DATABASE_URL` you use from the host:

| Variable | Default | Description |
|----------|---------|-------------|
| `POSTGRES_USER` | `ticket` | Role the `postgres` container is initialized with |
| `POSTGRES_PASSWORD` | *(required)* | Password for that role; compose refuses to start if unset |
| `POSTGRES_DB` | `ticketdb` | Database the `postgres` container is initialized with |

`postgres-test` (5433) is deliberately **not** governed by these — it is pinned
to `ticket:ticket` so the Makefile's default `TEST_DATABASE_URL` always works.

### Redis

Redis sits on the queue and rate-limit hot paths, so the client uses explicit
timeouts: a slow or unreachable Redis fails fast (429/503) instead of hanging
requests. The queue never issues blocking Redis commands — waiters poll at an
adaptive interval — so every command is bounded by `REDIS_READ_TIMEOUT`.

| Variable | Default | Description |
|----------|---------|-------------|
| `REDIS_PASSWORD` | *(empty)* | AUTH password; empty disables auth |
| `REDIS_TLS` | `false` | Enable TLS (min TLS 1.2) |
| `REDIS_DIAL_TIMEOUT` | `3s` | Connection establishment timeout |
| `REDIS_READ_TIMEOUT` | `500ms` | Per-command read timeout |
| `REDIS_WRITE_TIMEOUT` | `500ms` | Per-command write timeout |
| `REDIS_POOL_SIZE` | `50` | Max connections in pool |
| `REDIS_MIN_IDLE_CONNS` | `5` | Warm idle connections kept open |

### Queue

The queue is a Redis ZSET position-polling admission gate, multi-instance safe by construction
(see `docs/decisions.md` Decision 26). Waiters poll their own rank; admission requires both
`rank < W` and a global admitted-count `< W`, so `W` caps concurrency across all replicas
combined. Tune these to control how aggressively traffic is shaped.

| Variable | Default | Description |
|----------|---------|-------------|
| `QUEUE_SIZE` | `1000` | Max waiting+admitted tokens (returns 429 when full) |
| `QUEUE_ADMISSION_WINDOW` | `8` | Global concurrent-admission cap `W` |
| `QUEUE_WAIT_LEASE_TTL` | `6s` | Waiter liveness lease; dead waiters are lazily GC'd |
| `QUEUE_PROCESSING_SLOT_TTL` | `10s` | Admitted-slot lease; crashed holders are evicted |

**Effect of `QUEUE_ADMISSION_WINDOW`:** higher admits more concurrent reservations (better
throughput, more DB hot-row contention); `1` degenerates to strict one-at-a-time admission.
How long a caller keeps waiting is bounded by the request budget (`REQUEST_TIMEOUT`), not by a
queue-side timeout. See `docs/experiments.md` for measurements. Because this cap is global rather
than per replica, it — not instance count — is what bounds sell throughput; see [Scaling
Ceiling](#scaling-ceiling--and-why-more-replicas-dont-raise-it).

### Reservation

| Variable | Default | Description |
|----------|---------|-------------|
| `RESERVATION_TTL` | `30s` | Time window to confirm a pending reservation |
| `PAYMENT_TTL` | `5m` | Payment window after checkout — extends the reservation's existing TTL, reusing the same expiry/cleanup machinery |
| `RESERVATION_MAX_HOLD` | `15m` | Ceiling on a reservation's **total** lifetime from creation, however many times checkout renews the payment window. Repeat calls still succeed and still return the same order; they just stop buying more time. Without a ceiling, calling checkout on a timer holds stock indefinitely without ever paying |
| `CLEANUP_INTERVAL` | `5s` | How often expired reservations are cleaned up |
| `CLEANUP_BATCH_SIZE` | `100` | Rows processed per cleanup tick |
| `CLEANUP_RUN_TIMEOUT` | `4s` | Per-tick context timeout for the cleanup loop |

### Stock Read Cache

Redis read-through cache for activity browse/detail tier+stock reads. Display-only:
the sell decision never consults it (the Postgres conditional UPDATE remains the sole
authority), so a stale entry can at worst show a slightly optimistic "tickets left"
number for up to `STOCK_CACHE_TTL`.

| Variable | Default | Description |
|----------|---------|-------------|
| `STOCK_CACHE_ENABLED` | `true` | Enable the read-through cache for `GET /v1/activities*` stock numbers |
| `STOCK_CACHE_TTL` | `10s` | Cache entry lifetime (staleness upper bound) |

### Rate Limiting

Four independent Redis-backed (Lua-script atomic) fixed-window buckets, each with its own key namespace:

- **`auth`** (per-IP): `POST /v1/register`, `POST /v1/login`, `POST /v1/refresh`.
- **`public`** (per-IP): the unauthenticated read routes `GET /v1/activities` and `GET /v1/activities/{id}` — IP-keyed because there is no user identity before `RequireAuth`, and namespaced separately so browsing never eats the `auth` bucket's login allowance. Shares `RATE_LIMIT_REQUESTS`/`RATE_LIMIT_WINDOW` with `auth`/`default`.
- **`default`** (per authenticated user ID): `GET /v1/users/me`, `GET /v1/reservations/{id}`, `GET /v1/orders`, `POST /v1/reservations/{id}/confirm`, `POST /v1/reservations/{id}/checkout`, `DELETE /v1/reservations/{id}`, `POST /v1/orders/{id}/refund`, and the admin-only routes (`POST /v1/activities`, `PUT /v1/activities/{id}`, `POST /v1/activities/{id}/tiers`, `PUT /v1/activities/{id}/tiers/{tierId}`, `GET /v1/admin/users`, `POST /v1/users/{id}/role`, `POST`/`DELETE /v1/users/{id}/ban`).
- **`reservation`** (per authenticated user ID): `POST /v1/reservations` only — sized more generously than `default` since it's the only route that interacts with the admission queue, and a saturated sale legitimately drives a higher per-user retry rate (limit co-designed with queue capacity).

| Variable | Default | Description |
|----------|---------|-------------|
| `RATE_LIMIT_ENABLED` | `true` | Enable rate limiting |
| `RATE_LIMIT_REQUESTS` | `10` | Requests allowed per window, `auth`/`public`/`default` buckets |
| `RATE_LIMIT_WINDOW` | `1m` | Fixed window duration, `auth`/`public`/`default` buckets |
| `RATE_LIMIT_TRUST_PROXY` | `false` | Trust `X-Forwarded-For` / `X-Real-IP` headers (IP-keyed `auth`/`public` buckets only — user-keyed buckets can't be IP-spoofed) |
| `RATE_LIMIT_RESERVATION_REQUESTS` | `90` | Requests allowed per window, `reservation` bucket |
| `RATE_LIMIT_RESERVATION_WINDOW` | `1m` | Fixed window duration, `reservation` bucket |

### Auth (JWT)

| Variable | Default | Description |
|----------|---------|-------------|
| `JWT_EXPIRY` | `15m` | Access token lifetime (short by design, R-26; sessions continue via refresh tokens) |
| `REFRESH_TOKEN_TTL` | `720h` | How long a refresh token chain stays usable before forcing a full re-login |
| `REFRESH_TOKEN_CLEANUP_INTERVAL` | `1h` | How often the background sweep deletes rows past their retention window |
| `REFRESH_TOKEN_RETENTION` | `720h` | How long expired/used/revoked rows are kept after expiry before being purged |
| `AUTH_STATUS_CACHE_TTL` | `30s` | In-process TTL cache for RequireActive/RequireAdmin's user-status+role check; bans/demotions still revoke refresh tokens immediately |

### Payment

| Variable | Default | Description |
|----------|---------|-------------|
| `PAYMENT_WEBHOOK_SECRET` | *(required)* | HMAC-SHA256 shared secret for `POST /v1/payments/webhook` signature verification (≥32 characters, same rule as `JWT_SECRET`) |

### Observability

| Variable | Default | Description |
|----------|---------|-------------|
| `METRICS_ADDR` | `:9090` | Prometheus metrics listen address |
| `LOG_LEVEL` | `info` | Log level: `debug`, `info`, `warn`, `error` |
| `LOG_FORMAT` | `json` | Log format: `json` or `text` |
| `TRACING_ENABLED` | `false` (code default; `.env.example` ships `true` because compose runs Jaeger) | Enable OpenTelemetry tracing |
| `OTEL_EXPORTER_OTLP_ENDPOINT` | `localhost:4317` | Jaeger OTLP/gRPC endpoint |
| `OTEL_SERVICE_NAME` | `ticket-system` | Service name in traces |
| `OTEL_SAMPLING_RATIO` | `1.0` | Trace sampling rate (0.0–1.0) |

### CORS

| Variable | Default | Description |
|----------|---------|-------------|
| `CORS_ALLOWED_ORIGINS` | `*` | Comma-separated allowed origins |
| `CORS_ALLOWED_METHODS` | `GET,POST,PUT,DELETE,OPTIONS,HEAD,PATCH` | Allowed methods |
| `CORS_ALLOWED_HEADERS` | `Authorization,Content-Type,X-Request-ID` | Allowed headers |
| `CORS_MAX_AGE` | `300` | Preflight cache duration (seconds) |
| `CORS_ALLOW_CREDENTIALS` | `false` | Allow cookies/credentials |

---

## Engineering Approach

The system was built iteratively using a failure-driven approach:

1. **Reproduce Oversell** — Demonstrated overselling under concurrent requests with a naive implementation
2. **Correctness at Database Level** — Pessimistic locking, then optimistic concurrency control using conditional updates
3. **Performance Measurement** — Benchmarked pessimistic vs optimistic locking; measured throughput and tail latency
4. **System Boundary: Queue** — Introduced a Redis-backed FIFO gate to regulate traffic; demonstrated significant tail latency reduction
5. **Final Safety Net** — Enforced a database-level CHECK constraint to guarantee inventory invariants
6. **Drift Detection & Recovery** — Added `ErrActiveReservationsDrift` to catch counter mismatches in the confirm path; CleanupService auto-reconciles via `ReconcileCounters()` when drift is detected during batch expiration

### Key Learnings

- Correctness must be established before performance optimization
- Optimistic concurrency scales better under contention
- Queueing improves system stability by shaping traffic, not increasing capacity
- Database constraints are essential as a final line of defense
- Counter drift is an operational reality — detect it explicitly and auto-reconcile rather than silently overselling

### Further Reading

- [`docs/decisions.md`](docs/decisions.md) — Engineering decisions and trade-offs (why each design choice was made)
- [`docs/experiments.md`](docs/experiments.md) — Reproducible performance experiments with measured results
- [`docs/runbook.md`](docs/runbook.md) — Operational guide: alerts, troubleshooting, and recovery procedures
- [`docs/observability-metrics.md`](docs/observability-metrics.md) — Complete metric verification guide
