#!/bin/bash
#
# Restore drill (R-22): rebuilds the disposable postgres-test (port 5433,
# tmpfs) from the latest local backup, verifies the goose migration version,
# runs SQL smoke tests (including the ticket_stock invariant), and reports
# a timed RTO breakdown.
#
# SAFETY: COMPOSE_SERVICE below is a hard-coded literal, and TEST_DATABASE_URL
# is guarded to must contain :5433/ — this script must never be able to
# target the `postgres` service (5432, the real persistent-volume database).

set -euo pipefail
cd "$(dirname "$0")/.."

trap 'echo "restore-drill.sh: FATAL: unexpected error at line $LINENO" >&2' ERR

BACKUP_DIR="${BACKUP_DIR:-backups}"
readonly COMPOSE_SERVICE="postgres-test"   # NEVER "postgres" — see header comment
TEST_DATABASE_URL="${TEST_DATABASE_URL:-postgres://ticket:ticket@localhost:5433/ticketdb_test?sslmode=disable}"

log()  { echo "==> $*"; }
fail() { echo "restore-drill.sh: FATAL: $*" >&2; exit 1; }

# Hard allowlist guard (defense in depth beyond the hard-coded COMPOSE_SERVICE
# above): refuse to proceed unless the connection string explicitly targets
# port 5433.
case "$TEST_DATABASE_URL" in
  *:5433/*) : ;;
  *) fail "TEST_DATABASE_URL must target port 5433 (postgres-test); got: $TEST_DATABASE_URL" ;;
esac

t0=$(date +%s)

# --- 1. Locate latest dump --------------------------------------------------
shopt -s nullglob
glob_matches=("$BACKUP_DIR"/ticketdb_*.dump)
shopt -u nullglob
[ "${#glob_matches[@]}" -gt 0 ] || fail "no backup found in $BACKUP_DIR — run 'make backup' first"
latest="$(printf '%s\n' "${glob_matches[@]}" | sort -r | head -n1)"
log "Using latest backup: $latest"
t1=$(date +%s)

# --- 2. Drop and recreate the target database on postgres-test -------------
log "Dropping and recreating $COMPOSE_SERVICE's target database..."
docker compose exec -T "$COMPOSE_SERVICE" sh -c \
  'PGPASSWORD="$POSTGRES_PASSWORD" psql -U "$POSTGRES_USER" -d postgres -v ON_ERROR_STOP=1 -c "DROP DATABASE IF EXISTS $POSTGRES_DB WITH (FORCE);" -c "CREATE DATABASE $POSTGRES_DB OWNER $POSTGRES_USER;"' \
  || fail "drop/recreate of target database failed"
t2=$(date +%s)

# --- 3. pg_restore from the local dump file ---------------------------------
log "Restoring $latest into $COMPOSE_SERVICE ..."
docker compose exec -T "$COMPOSE_SERVICE" sh -c \
  'PGPASSWORD="$POSTGRES_PASSWORD" pg_restore -U "$POSTGRES_USER" -d "$POSTGRES_DB" --no-owner --no-privileges --single-transaction --exit-on-error' \
  < "$latest" \
  || fail "pg_restore failed"
t3=$(date +%s)

# --- 4. goose version check (host CLI, matches Makefile's migrate-test) ----
log "Checking goose migration version..."
restored_version="$(goose -dir migrations postgres "$TEST_DATABASE_URL" version 2>&1 | grep -oE '[0-9]{14}' | tail -1)"
latest_migration="$(printf '%s\n' migrations/*.sql | xargs -n1 basename | grep -oE '^[0-9]{14}' | sort | tail -1)"
[ -n "$restored_version" ] || fail "could not parse goose version output"
if [ "$restored_version" != "$latest_migration" ]; then
  fail "goose version mismatch: restored DB is at $restored_version, latest migration file is $latest_migration"
fi
log "goose version OK: $restored_version"
t4=$(date +%s)

# --- 5. SQL smoke tests ------------------------------------------------------
log "Running SQL smoke tests..."
run_psql() {
  docker compose exec -T "$COMPOSE_SERVICE" sh -c \
    "PGPASSWORD=\"\$POSTGRES_PASSWORD\" psql -U \"\$POSTGRES_USER\" -d \"\$POSTGRES_DB\" -tA -F, -c \"$1\""
}

counts="$(run_psql "SELECT (SELECT count(*) FROM activities), (SELECT count(*) FROM ticket_stock), (SELECT count(*) FROM users), (SELECT count(*) FROM reservations), (SELECT count(*) FROM orders);")" \
  || fail "smoke test: core-table row-count query failed (a table may be missing from the restore)"
IFS=',' read -r n_act n_ts n_usr n_res n_ord <<< "$counts"
log "row counts — activities=$n_act ticket_stock=$n_ts users=$n_usr reservations=$n_res orders=$n_ord"
if [ "$n_act" -eq 0 ] && [ "$n_usr" -eq 0 ]; then
  fail "restored DB has zero activities AND zero users — this drill would be vacuous; seed the source DB (go run ./cmd/seed) before 'make backup'"
fi

# Centerpiece check: CLAUDE.md's stock invariant, restated in docs/runbook.md
# section 6's "ticket_stock invariants (enforced by CHECK constraints)" list.
violations="$(run_psql "SELECT count(*) FROM ticket_stock WHERE total_quantity < 0 OR confirmed_quantity < 0 OR active_reservations < 0 OR confirmed_quantity + active_reservations > total_quantity;")" \
  || fail "smoke test: stock invariant query failed"
if [ "$violations" != "0" ]; then
  fail "STOCK INVARIANT VIOLATED in restored data — $violations ticket_stock row(s) fail the CLAUDE.md invariant (this means the SOURCE database was already bad — not a backup/restore bug)"
fi
log "stock invariant check: PASS (0 violations across $n_ts ticket_stock rows)"
t5=$(date +%s)

# --- 6. RTO report -----------------------------------------------------------
log "Restore drill PASSED."
echo "RTO breakdown:"
echo "  locate dump:          $((t1-t0))s"
echo "  drop/recreate DB:     $((t2-t1))s"
echo "  pg_restore:           $((t3-t2))s"
echo "  goose version check:  $((t4-t3))s"
echo "  SQL smoke tests:      $((t5-t4))s"
echo "  TOTAL RTO:            $((t5-t0))s"
