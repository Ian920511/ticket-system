#!/bin/bash
#
# Nightly Postgres backup (R-22). Dumps the `postgres` compose service
# (port 5432, persistent pgdata volume) via `docker compose exec`, applies
# rank-based retention (7 daily + 4 weekly, no calendar-date arithmetic),
# and optionally uploads to S3-compatible object storage (unverified in
# this repo — see docs/runbook.md "15. Backup & Restore Operations").
#
# Uses #!/bin/bash, not /bin/sh (unlike scripts/docker-entrypoint.sh): the
# retention algorithm needs real arrays. docker-entrypoint.sh is stuck on
# /bin/sh because it runs inside a minimal Alpine image that may only have
# busybox ash; this script runs on a dev laptop or a Linux VPS host, both
# of which reliably have bash on PATH.
#
# Exit code is the reliable success/failure signal future alerting (R-24)
# will consume: 0 = fully successful, non-zero = FATAL message on stderr.

set -euo pipefail
cd "$(dirname "$0")/.."

trap 'echo "backup.sh: FATAL: unexpected error at line $LINENO" >&2' ERR

BACKUP_DIR="${BACKUP_DIR:-backups}"
COMPOSE_SERVICE="postgres"          # hard-coded: the persistent-volume DB, never postgres-test
KEEP_DAILY=7                        # spec: "7 日"
KEEP_WEEKLY=4                       # spec: "4 週"
WEEKLY_STRIDE=7                     # "1 out of every 7 by rank"

TIMESTAMP="$(date +%Y%m%d_%H%M%S)"  # formats "now" only — no -d/-v arithmetic anywhere in this script
FINAL_NAME="ticketdb_${TIMESTAMP}.dump"
TMP_NAME="${FINAL_NAME}.tmp"

log()  { echo "==> $*"; }

# Optional (R-24): push a result metric to Pushgateway so alerting can see
# backup success/failure — this script's exit code alone isn't observable
# from outside a shell/cron log. No-op unless PUSHGATEWAY_URL is set; a
# failed push must never itself fail the backup (success here is about
# pg_dump, not about whether the alerting pipe is reachable).
PUSHGATEWAY_URL="${PUSHGATEWAY_URL:-}"
push_metric() {
  [ -n "$PUSHGATEWAY_URL" ] || return 0
  curl -sf --data-binary @- "${PUSHGATEWAY_URL}/metrics/job/ticket_backup" <<EOF || true
backup_last_run_success $1
backup_last_run_timestamp_seconds $(date +%s)
EOF
}

fail() { echo "backup.sh: FATAL: $*" >&2; push_metric 0; exit 1; }

mkdir -p "$BACKUP_DIR"

# --- 1. Dump (atomic: write to .tmp, mv only after a verified-good dump) ---
log "Dumping $COMPOSE_SERVICE database to $BACKUP_DIR/$TMP_NAME ..."
if ! docker compose exec -T "$COMPOSE_SERVICE" sh -c \
      'PGPASSWORD="$POSTGRES_PASSWORD" pg_dump -U "$POSTGRES_USER" -d "$POSTGRES_DB" -Fc' \
      > "$BACKUP_DIR/$TMP_NAME"
then
  rm -f "$BACKUP_DIR/$TMP_NAME"
  fail "pg_dump failed (docker compose exec exited non-zero)"
fi

if [ ! -s "$BACKUP_DIR/$TMP_NAME" ]; then      # 0-byte "success" would be a silent corruption risk
  rm -f "$BACKUP_DIR/$TMP_NAME"
  fail "pg_dump produced an empty file"
fi

mv "$BACKUP_DIR/$TMP_NAME" "$BACKUP_DIR/$FINAL_NAME"
log "Backup written: $BACKUP_DIR/$FINAL_NAME ($(du -h "$BACKUP_DIR/$FINAL_NAME" | cut -f1))"

# --- 2. Retention: rank-based, not calendar-based --------------------------
# Filenames embed a sortable YYYYMMDD_HHMMSS, so plain lexicographic sort ==
# chronological sort. Retention is decided by rank (newest-first index), not
# by calling `date -d`/`date -v`: GNU date, BSD/macOS date, and Alpine
# busybox date all disagree on flags, and this script needs to run
# unmodified on both a macOS dev laptop and (eventually) a Linux VPS host.
log "Applying retention policy ($KEEP_DAILY daily + $KEEP_WEEKLY weekly)..."

shopt -s nullglob
glob_matches=("$BACKUP_DIR"/ticketdb_*.dump)
shopt -u nullglob

# NOTE: this repo's default host /bin/bash is 3.2.57 (macOS's frozen
# pre-GPLv3 default). Under `set -u`, expanding "${arr[@]}" on a zero-element
# array throws "unbound variable" on that version, and the common
# "${arr[@]:-}" workaround silently produces a 1-element array containing an
# empty string rather than a 0-element one. Every array expansion below is
# therefore guarded by an explicit length check instead of that trick.
dumps=()
if [ "${#glob_matches[@]}" -gt 0 ]; then
  while IFS= read -r f; do
    dumps+=("$f")
  done < <(printf '%s\n' "${glob_matches[@]}" | sort -r)
fi

total="${#dumps[@]}"
keep=()
if [ "$total" -gt 0 ]; then
  if [ "$total" -le "$KEEP_DAILY" ]; then
    keep=("${dumps[@]}")
  else
    keep=("${dumps[@]:0:$KEEP_DAILY}")            # ranks 1..7 (daily tier)
    remaining=("${dumps[@]:$KEEP_DAILY}")          # rank 8.. (candidates for weekly tier)
    remaining_count="${#remaining[@]}"
    idx=0
    kept_weekly=0
    while [ "$idx" -lt "$remaining_count" ] && [ "$kept_weekly" -lt "$KEEP_WEEKLY" ]; do
      keep+=("${remaining[$idx]}")
      kept_weekly=$((kept_weekly + 1))
      idx=$((idx + WEEKLY_STRIDE))
    done
  fi
fi

retention_failed=0
if [ "$total" -gt 0 ]; then
  for f in "${dumps[@]}"; do
    is_kept=0
    for k in "${keep[@]}"; do
      [ "$f" = "$k" ] && is_kept=1 && break
    done
    if [ "$is_kept" -eq 0 ]; then
      if rm -f -- "$f"; then
        log "Pruned old backup: $f"
      else
        echo "backup.sh: FATAL: failed to delete old backup $f" >&2
        retention_failed=1
      fi
    fi
  done
fi
[ "$retention_failed" -eq 0 ] || { push_metric 0; exit 1; }
log "Retention complete: ${#keep[@]} file(s) retained (of $total)."

# --- 3. Upload: OPTIONAL, UNVERIFIED (no real bucket exists in this repo) ---
if [ "${BACKUP_UPLOAD_ENABLED:-false}" = "true" ]; then
  : "${BACKUP_S3_BUCKET:?BACKUP_S3_BUCKET must be set when BACKUP_UPLOAD_ENABLED=true}"
  dest="s3://$BACKUP_S3_BUCKET/${BACKUP_S3_PREFIX:-}$FINAL_NAME"
  log "Uploading $FINAL_NAME to $dest ..."
  if [ -n "${BACKUP_S3_ENDPOINT:-}" ]; then
    aws s3 cp "$BACKUP_DIR/$FINAL_NAME" "$dest" --endpoint-url "$BACKUP_S3_ENDPOINT" || fail "upload to object storage failed"
  else
    aws s3 cp "$BACKUP_DIR/$FINAL_NAME" "$dest" || fail "upload to object storage failed"
  fi
  log "Upload complete."
else
  log "BACKUP_UPLOAD_ENABLED != true — skipping object storage upload (local-only backup)."
fi

push_metric 1
log "backup.sh completed successfully."
