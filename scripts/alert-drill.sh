#!/bin/bash
#
# R-24 acceptance drill (docs/roadmap.md R-24, criterion 2): deliberately
# creates a ticket_stock counter drift against the LIVE dev database and
# proves it flows all the way through:
#
#   counter_drift_reconcile_total (app metric)
#     -> Prometheus rule evaluation (StockCounterDriftDetected firing)
#     -> Alertmanager routing
#     -> the verification webhook receiver actually receiving a POST
#
# Requires: main stack running (`docker compose up -d`), the observability
# stack running (`make observability-up`), and alert-test-receiver running
# (`docker compose --profile observability up -d alert-test-receiver`) —
# `make alert-drill` does all of this for you.
#
# HOW THE DRIFT IS INJECTED: internal/repository/reservation_repo.go's
# ExpireReservationsBatch only returns ErrActiveReservationsDrift when it
# tries to decrement ticket_stock.active_reservations for a (activity, tier)
# row below what the counter can cover (`WHERE active_reservations >= $2`
# matches 0 rows) — ticket_stock is keyed by tier since R-31 (ticket tiers),
# not by activity alone. So this script inserts one already-expired 'active'
# reservation row (bypassing the app, same technique internal/repository's
# own integration tests use for pre-expired fixtures) and zeroes that
# tier's active_reservations counter, guaranteeing the very next
# CleanupService tick's decrement attempt fails that guard.
#
# SELF-HEALING: internal/service/cleanup_service.go's runOnce() calls
# ReconcileCounters on that error (recomputing active_reservations from the
# real reservations table) and immediately retries within the same tick —
# so the phantom reservation ends up correctly marked 'expired' and the
# counter ends up correct, typically within one CLEANUP_INTERVAL (default
# 5s). The one permanent artifact left behind is that reservation row
# (ends in status='expired') — harmless, but this script does not delete
# it afterward.
#
# Requires `jq` for parsing the Prometheus/Alertmanager HTTP APIs.

set -euo pipefail
cd "$(dirname "$0")/.."

readonly COMPOSE_SERVICE="postgres"   # the LIVE dev DB — never postgres-test; this drill needs the real running api/CleanupService
readonly RECEIVER_CONTAINER="ticket-alert-test-receiver"
readonly ALERT_NAME="StockCounterDriftDetected"
PROM_URL="${PROM_URL:-http://localhost:9095}"
ALERTMANAGER_URL="${ALERTMANAGER_URL:-http://localhost:9093}"
APP_METRICS_URL="${APP_METRICS_URL:-http://localhost:9090/metrics}"

log()  { echo "==> $*"; }
fail() { echo "alert-drill.sh: FATAL: $*" >&2; exit 1; }

command -v jq >/dev/null 2>&1 || fail "jq is required (JSON parsing of the Prometheus/Alertmanager APIs)"
docker inspect "$RECEIVER_CONTAINER" >/dev/null 2>&1 \
  || fail "$RECEIVER_CONTAINER is not running — start it first: docker compose --profile observability up -d alert-test-receiver"

run_psql() {
  docker compose exec -T "$COMPOSE_SERVICE" sh -c \
    "PGPASSWORD=\"\$POSTGRES_PASSWORD\" psql -U \"\$POSTGRES_USER\" -d \"\$POSTGRES_DB\" -tA -c \"$1\""
}

current_drift_total() {
  curl -sf "$APP_METRICS_URL" | grep -E '^counter_drift_reconcile_total ' | awk '{print $2}'
}

t0=$(date +%s)

# --- 1. Pick a target activity/tier + user, capture baselines --------------
# MUST have real headroom (total - confirmed - active > 0), not just "any
# tier": ReconcileCounters recomputes active_reservations for every
# (activity, tier) row in ticket_stock in a single UPDATE, and that UPDATE
# is all-or-nothing — one tier whose recomputed count would violate
# chk_ts_active_plus_confirmed_le_total (e.g. a sold-out tier, where
# total_quantity == confirmed_quantity) makes the ENTIRE statement fail,
# permanently blocking drift reconciliation for every OTHER tier too,
# every tick, until that one row is fixed. Confirmed the hard way: an
# earlier version of this script picked activity_id via plain
# `ORDER BY activity_id LIMIT 1` with no headroom check, happened to land
# on a sold-out activity, and silently wedged this exact mechanism system-
# wide for several minutes. Ordering by headroom DESC also picks the
# safest possible target, not just an adequate one.
log "Picking a target activity/tier/user and capturing baselines..."
read -r activity_id tier_id <<< "$(run_psql "SELECT activity_id, tier_id FROM ticket_stock WHERE total_quantity - confirmed_quantity - active_reservations > 0 ORDER BY (total_quantity - confirmed_quantity - active_reservations) DESC LIMIT 1;" | tr -d '[:space:]' | tr '|' ' ')"
user_id="$(run_psql "SELECT id FROM users LIMIT 1;" | tr -d '[:space:]')"
[ -n "$activity_id" ] || fail "no ticket_stock row with available headroom found in the dev DB — seed it first (go run ./cmd/seed)"
[ -n "$tier_id" ] || fail "no tier_id resolved for the picked ticket_stock row"
[ -n "$user_id" ] || fail "no users found in the dev DB — seed it first (go run ./cmd/seed)"
log "Using activity_id=$activity_id tier_id=$tier_id user_id=$user_id"

baseline_drift="$(current_drift_total)"
baseline_drift="${baseline_drift:-0}"
baseline_lines="$(docker logs "$RECEIVER_CONTAINER" 2>/dev/null | wc -l | tr -d '[:space:]')"
log "Baseline counter_drift_reconcile_total=$baseline_drift, receiver log lines=$baseline_lines"
t1=$(date +%s)

# --- 2. Inject drift: phantom already-expired reservation + zeroed counter -
# MUST be one atomic statement (implicit transaction via a single simple-query
# string — confirmed empirically, not just in theory: an earlier version of
# this script ran these as two separate psql calls, and CleanupService's
# 5s tick occasionally interleaved between them, expiring the phantom
# reservation against the still-correct counter *before* the second call
# zeroed it — net effect: no drift, a false negative on this whole drill.
log "Injecting drift (phantom expired reservation + zeroed active_reservations counter, atomically)..."
run_psql "BEGIN; INSERT INTO reservations (id, activity_id, tier_id, status, expires_at, user_id) VALUES (gen_random_uuid(), $activity_id, $tier_id, 'active', now() - interval '1 minute', '$user_id'); UPDATE ticket_stock SET active_reservations = 0 WHERE activity_id = $activity_id AND tier_id = $tier_id; COMMIT;" >/dev/null
log "Drift injected."
t2=$(date +%s)

# --- 3. Wait for CleanupService to detect + reconcile (metric increases) ---
log "Waiting for counter_drift_reconcile_total to increase (CLEANUP_INTERVAL default 5s)..."
drift_detected=0
for _ in $(seq 1 20); do
  current="$(current_drift_total)"
  current="${current:-0}"
  if awk -v a="$current" -v b="$baseline_drift" 'BEGIN{exit !(a>b)}'; then
    drift_detected=1
    log "counter_drift_reconcile_total: $baseline_drift -> $current"
    break
  fi
  sleep 2
done
[ "$drift_detected" -eq 1 ] || fail "counter_drift_reconcile_total never increased after 40s — is the api container running and connected to $COMPOSE_SERVICE?"
t3=$(date +%s)

# --- 4. Wait for Prometheus to scrape + evaluate the rule as firing --------
log "Waiting for Prometheus to mark $ALERT_NAME as firing..."
prom_firing=0
for _ in $(seq 1 20); do
  state="$(curl -sf "$PROM_URL/api/v1/alerts" | jq -r --arg name "$ALERT_NAME" '.data.alerts[] | select(.labels.alertname==$name) | .state' | head -1)"
  if [ "$state" = "firing" ]; then
    prom_firing=1
    log "Prometheus alert state: firing"
    break
  fi
  sleep 2
done
[ "$prom_firing" -eq 1 ] || fail "Prometheus never marked $ALERT_NAME as firing after 40s — check $PROM_URL/rules for load errors"
t4=$(date +%s)

# --- 5. Wait for Alertmanager to show the alert as active ------------------
log "Waiting for Alertmanager to route $ALERT_NAME..."
am_active=0
for _ in $(seq 1 20); do
  state="$(curl -sf "$ALERTMANAGER_URL/api/v2/alerts" | jq -r --arg name "$ALERT_NAME" '.[] | select(.labels.alertname==$name) | .status.state' | head -1)"
  if [ "$state" = "active" ]; then
    am_active=1
    log "Alertmanager alert status: active"
    break
  fi
  sleep 2
done
[ "$am_active" -eq 1 ] || fail "Alertmanager never showed $ALERT_NAME as active after 40s"
t5=$(date +%s)

# --- 6. Confirm the verification webhook receiver actually got a POST -----
log "Checking alert-test-receiver logs for delivery evidence..."
receiver_hit=0
for _ in $(seq 1 15); do
  if docker logs "$RECEIVER_CONTAINER" 2>/dev/null | tail -n "+$((baseline_lines + 1))" | grep -q "$ALERT_NAME"; then
    receiver_hit=1
    log "alert-test-receiver logged a request containing '$ALERT_NAME'."
    break
  fi
  sleep 2
done
[ "$receiver_hit" -eq 1 ] || fail "alert-test-receiver never logged a request containing '$ALERT_NAME'"
t6=$(date +%s)

log "Alert drill PASSED — drift was detected, reconciled, alerted, routed, and delivered end-to-end."
echo "Timing breakdown:"
echo "  pick target + baseline:        $((t1-t0))s"
echo "  inject drift:                  $((t2-t1))s"
echo "  drift detected (metric):       $((t3-t2))s"
echo "  Prometheus firing:             $((t4-t3))s"
echo "  Alertmanager active:           $((t5-t4))s"
echo "  receiver delivery confirmed:   $((t6-t5))s"
echo "  TOTAL:                         $((t6-t0))s"
