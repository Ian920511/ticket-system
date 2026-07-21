#!/bin/bash
#
# No-oversell demo: fires a genuinely concurrent burst of reservation attempts
# at a fresh small-stock tier over the real HTTP API, then proves in SQL that
# exactly the stock sold and zero overselling occurred.
#
# Model: a handful of buyers hammer one hot ticket_stock row concurrently
# (default 4 buyers x 3 attempts = 12 requests racing for 3 tickets). Each buyer
# can hold only one ticket for the tier (ErrAlreadyPurchased + a max_tickets_per_user
# of 1), so a clean sellout needs BUYERS >= STOCK and the winners are exactly
# min(BUYERS, STOCK). Keeping BUYERS small stays under the auth rate-limit bucket
# (10/min/IP for register+login), so the demo needs NO rate-limit change and NO
# stack restart — the concurrency still lands on a single ticket_stock row, which
# is the real oversell guard.
#
# Requires a running stack (docker compose up -d), plus curl and jq on the host.
# The seeded admin (admin@ticket.test) creates the demo tier; the idempotent
# seeder is run first so the demo is self-contained.

set -euo pipefail
cd "$(dirname "$0")/.."

trap 'echo "demo-sellout.sh: FATAL: unexpected error at line $LINENO" >&2' ERR

API_BASE="${API_BASE:-http://localhost:8080}"
STOCK="${STOCK:-3}"
BUYERS="${BUYERS:-4}"
ATTEMPTS="${ATTEMPTS:-3}"
readonly COMPOSE_SERVICE="postgres"   # the running dev DB (5432) — the demo hits the live stack
readonly ADMIN_EMAIL="admin@ticket.test"
readonly ADMIN_PASSWORD="Admin123!"

log()  { echo "==> $*"; }
warn() { echo "==> WARNING: $*" >&2; }
fail() { echo "demo-sellout.sh: FATAL: $*" >&2; exit 1; }

total_attempts=$(( BUYERS * ATTEMPTS ))

# --- 0. Preflight -----------------------------------------------------------
command -v curl >/dev/null 2>&1 || fail "curl is required but not installed"
command -v jq   >/dev/null 2>&1 || fail "jq is required but not installed"
[ "$STOCK" -gt 0 ] && [ "$BUYERS" -gt 0 ] && [ "$ATTEMPTS" -gt 0 ] \
  || fail "STOCK, BUYERS and ATTEMPTS must all be > 0"
# Each buyer can hold only one ticket per tier, so it takes at least STOCK
# distinct buyers to sell the stock out.
[ "$BUYERS" -ge "$STOCK" ] \
  || fail "BUYERS ($BUYERS) must be >= STOCK ($STOCK): each buyer holds only one ticket per tier, so you need at least STOCK buyers to sell out"

curl -fsS -o /dev/null "$API_BASE/healthz" \
  || fail "API not reachable at $API_BASE/healthz — is the stack up? (docker compose up -d)"
docker compose exec -T "$COMPOSE_SERVICE" true >/dev/null 2>&1 \
  || fail "docker compose service '$COMPOSE_SERVICE' is not running — bring the stack up with 'docker compose up -d'"

# register + login for buyers, plus one admin login, all share the 10/min/IP
# auth bucket. Warn (don't fail) if the requested size would blow past it.
auth_calls=$(( BUYERS * 2 + 1 ))
if [ "$auth_calls" -gt 10 ]; then
  warn "this run needs ~$auth_calls auth calls but the auth rate limit is 10/min/IP — you may see 429 during setup."
  warn "lower BUYERS, wait a minute, or restart the API with RATE_LIMIT_ENABLED=false for larger bursts."
fi

# api_call METHOD PATH [JSON_BODY] [BEARER] -> sets REPLY_CODE, REPLY_BODY
api_call() {
  local method="$1" path="$2" data="${3:-}" bearer="${4:-}"
  local tmp; tmp="$(mktemp)"
  local args=(-sS -X "$method" -o "$tmp" -w '%{http_code}' -H 'Content-Type: application/json')
  [ -n "$bearer" ] && args+=(-H "Authorization: Bearer $bearer")
  [ -n "$data" ]   && args+=(-d "$data")
  REPLY_CODE="$(curl "${args[@]}" "$API_BASE$path")"
  REPLY_BODY="$(cat "$tmp")"
  rm -f "$tmp"
}

# --- 1. Ensure the seeded admin exists --------------------------------------
log "Ensuring the seeded admin exists (idempotent)..."
docker compose exec -T api /app/seed >/dev/null 2>&1 \
  || warn "seeder did not run cleanly (continuing — the admin may already exist)"

api_call POST /v1/login "$(jq -nc --arg e "$ADMIN_EMAIL" --arg p "$ADMIN_PASSWORD" '{email:$e,password:$p}')"
[ "$REPLY_CODE" = "200" ] \
  || fail "admin login failed (HTTP $REPLY_CODE): $REPLY_BODY — try: docker compose exec api /app/seed"
ADMIN_TOKEN="$(echo "$REPLY_BODY" | jq -r '.token')"
[ -n "$ADMIN_TOKEN" ] && [ "$ADMIN_TOKEN" != "null" ] || fail "admin login returned no token"

# --- 2. Create a fresh small-stock tier -------------------------------------
ts="$(date +%s)"
log "Creating a fresh demo activity with a $STOCK-ticket tier..."
create_body="$(jq -nc \
  --arg n "oversell-demo-$ts" \
  --argjson stock "$STOCK" \
  '{name:$n, max_tickets_per_user:1,
    tier:{name:"General", total_tickets:$stock, price_cents:1000, currency:"TWD"}}')"
api_call POST /v1/activities "$create_body" "$ADMIN_TOKEN"
[ "$REPLY_CODE" = "201" ] || fail "activity create failed (HTTP $REPLY_CODE): $REPLY_BODY"
ACTIVITY_ID="$(echo "$REPLY_BODY" | jq -r '.id')"
TIER_ID="$(echo "$REPLY_BODY" | jq -r '.tiers[0].id')"
{ [ -n "$ACTIVITY_ID" ] && [ "$ACTIVITY_ID" != "null" ]; } || fail "no activity id in create response: $REPLY_BODY"
{ [ -n "$TIER_ID" ] && [ "$TIER_ID" != "null" ]; }         || fail "no tier id in create response: $REPLY_BODY"
log "demo activity_id=$ACTIVITY_ID tier_id=$TIER_ID (max_tickets_per_user=1 — one ticket per buyer)"

# --- 3. Register + login the buyers -----------------------------------------
log "Preparing $BUYERS buyer(s)..."
declare -a TOKENS
for i in $(seq 1 "$BUYERS"); do
  email="demo-buyer-$ts-$i@ticket.test"
  creds="$(jq -nc --arg e "$email" --arg p "Buyer123!" '{email:$e,password:$p}')"
  api_call POST /v1/register "$creds"
  case "$REPLY_CODE" in
    200|201|409) : ;;  # created, or already exists — both fine
    429) fail "hit the auth rate limit (429) while registering — wait a minute, lower BUYERS, or disable rate limiting" ;;
    *)   fail "register failed for $email (HTTP $REPLY_CODE): $REPLY_BODY" ;;
  esac
  api_call POST /v1/login "$creds"
  [ "$REPLY_CODE" = "200" ] || fail "login failed for $email (HTTP $REPLY_CODE): $REPLY_BODY"
  tok="$(echo "$REPLY_BODY" | jq -r '.token')"
  { [ -n "$tok" ] && [ "$tok" != "null" ]; } || fail "login for $email returned no token"
  TOKENS[i]="$tok"
done

# --- 4. Fire the concurrent burst -------------------------------------------
log "Firing $total_attempts concurrent reservation attempts at $STOCK tickets..."
RESULT_DIR="$(mktemp -d)"
trap 'rm -rf "$RESULT_DIR"' EXIT
res_body="$(jq -nc --argjson a "$ACTIVITY_ID" --argjson t "$TIER_ID" '{activity_id:$a,tier_id:$t,quantity:1}')"

reserve_once() {
  local token="$1" outfile="$2"
  curl -s -o /dev/null -w '%{http_code}' \
    -X POST -H 'Content-Type: application/json' -H "Authorization: Bearer $token" \
    -d "$res_body" "$API_BASE/v1/reservations" > "$outfile" 2>/dev/null \
    || echo "000" > "$outfile"
}

n=0
for i in $(seq 1 "$BUYERS"); do
  for _ in $(seq 1 "$ATTEMPTS"); do
    n=$(( n + 1 ))
    reserve_once "${TOKENS[i]}" "$RESULT_DIR/r_$n" &
  done
done
wait

# Tally the HTTP outcomes.
c201=0; c409=0; cother=0; other_codes=""
for f in "$RESULT_DIR"/r_*; do
  code="$(cat "$f")"
  case "$code" in
    201) c201=$(( c201 + 1 )) ;;
    409) c409=$(( c409 + 1 )) ;;
    *)   cother=$(( cother + 1 )); other_codes="$other_codes $code" ;;
  esac
done

# --- 5. Prove it in SQL (Postgres is the source of truth) -------------------
log "Verifying against PostgreSQL..."
run_psql() {
  docker compose exec -T "$COMPOSE_SERVICE" sh -c \
    "PGPASSWORD=\"\$POSTGRES_PASSWORD\" psql -U \"\$POSTGRES_USER\" -d \"\$POSTGRES_DB\" -tA -F, -c \"$1\""
}

# (a) whole-DB oversell invariant (same query as scripts/restore-drill.sh) -> must be 0
violations="$(run_psql "SELECT count(*) FROM ticket_stock WHERE total_quantity < 0 OR confirmed_quantity < 0 OR active_reservations < 0 OR confirmed_quantity + active_reservations > total_quantity;")" \
  || fail "stock invariant query failed"

# (b) this tier's counters
stock_row="$(run_psql "SELECT total_quantity, confirmed_quantity, active_reservations, total_quantity - confirmed_quantity - active_reservations FROM ticket_stock WHERE activity_id = $ACTIVITY_ID AND tier_id = $TIER_ID;")" \
  || fail "stock row query failed"
IFS=',' read -r ts_total ts_confirmed ts_active ts_available <<< "$stock_row"

# (c) counter vs actual active-row SUM(quantity) for this tier -> must be 0 drift rows
drift="$(run_psql "SELECT count(*) FROM (SELECT 1 FROM ticket_stock ts LEFT JOIN reservations r ON r.activity_id = ts.activity_id AND r.tier_id = ts.tier_id WHERE ts.activity_id = $ACTIVITY_ID AND ts.tier_id = $TIER_ID GROUP BY ts.active_reservations HAVING ts.active_reservations <> COALESCE(SUM(r.quantity) FILTER (WHERE r.status = 'active'), 0)) d;")" \
  || fail "counter-drift query failed"

# --- 6. Report and assert ---------------------------------------------------
echo
echo "===================== RESULT ====================="
printf '  reserve outcomes:   201=%s  409=%s  other=%s\n' "$c201" "$c409" "$cother"
[ -n "$other_codes" ] && printf '  other status codes: %s\n' "$other_codes"
printf '  ticket_stock:       total=%s confirmed=%s active=%s available=%s\n' \
  "$ts_total" "$ts_confirmed" "$ts_active" "$ts_available"
printf '  oversell violations (whole DB): %s\n' "$violations"
printf '  counter-drift rows  (this tier): %s\n' "$drift"
echo "=================================================="

ok=1
[ "$c201" -eq "$STOCK" ]                        || { warn "expected 201=$STOCK, got $c201"; ok=0; }
[ "$c409" -eq $(( total_attempts - STOCK )) ]   || { warn "expected 409=$(( total_attempts - STOCK )), got $c409"; ok=0; }
[ "$cother" -eq 0 ]                             || { warn "expected zero other/5xx/429 responses, got $cother ($other_codes)"; ok=0; }
[ "$violations" = "0" ]                         || { warn "stock invariant violated: $violations row(s)"; ok=0; }
[ "$ts_active" = "$STOCK" ]                     || { warn "expected active_reservations=$STOCK, got $ts_active"; ok=0; }
[ "$ts_available" = "0" ]                       || { warn "expected available=0, got $ts_available"; ok=0; }
[ "$drift" = "0" ]                              || { warn "counter drift detected: $drift row(s)"; ok=0; }

if [ "$ok" -eq 1 ]; then
  log "PASS — exactly $STOCK tickets sold under $total_attempts concurrent attempts; zero overselling."
  echo "     (the $STOCK winners hold 'active' reservations, so available is now 0 = sold out;"
  echo "      unconfirmed holds are released automatically after RESERVATION_TTL.)"
  exit 0
fi
fail "demo assertions FAILED — see warnings above"
