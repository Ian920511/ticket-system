#!/bin/bash
#
# Self-signed TLS cert/key for the docker-compose `postgres` service (R-23),
# so DATABASE_URL can move from sslmode=disable to sslmode=require. Output
# is gitignored — never commit it.
#
# Runs openssl inside a throwaway `postgres:16` container (not host openssl)
# so the key file's permissions can be fixed up without host-side sudo.
# Postgres refuses to start if the private key is group/world-readable
# unless owned by root (see https://www.postgresql.org/docs/current/ssl-tcp.html)
# — but empirically, on Docker Desktop for Mac's bind-mount implementation,
# a file created inside this throwaway container (confirmed running as
# uid=0/root via `id`) ends up STAT'd as owned by uid 999 (postgres' own
# UID) once mounted into the real postgres container, not uid 0. Chasing
# the exact ownership-mapping mechanism isn't worth it: `chmod 600` (no
# group/other bits at all) satisfies Postgres's rule under EITHER
# ownership outcome (0600 is the strict "owned by the database user"
# requirement, and is also well under the looser "owned by root" 0640
# ceiling) — see the "Postgres won't start after enabling SSL" failure mode
# in docs/runbook.md if this ever needs re-diagnosing on a different setup.

set -euo pipefail
cd "$(dirname "$0")/.."

CERT_DIR="${PG_CERT_DIR:-certs/postgres}"

log()  { echo "==> $*"; }
fail() { echo "gen-dev-certs.sh: FATAL: $*" >&2; exit 1; }

mkdir -p "$CERT_DIR"

if [ -f "$CERT_DIR/server.crt" ] && [ -f "$CERT_DIR/server.key" ] && [ "${FORCE:-}" != "1" ]; then
  log "$CERT_DIR/server.{crt,key} already exist — skipping (FORCE=1 to regenerate)."
  exit 0
fi

log "Generating self-signed cert into $CERT_DIR (postgres:16 image, dev/compose only)..."
docker run --rm --entrypoint bash \
  -v "$(pwd)/$CERT_DIR:/certs" \
  postgres:16 -c "
    set -euo pipefail
    openssl req -new -x509 -days 825 -nodes -subj '/CN=postgres' \
      -keyout /certs/server.key -out /certs/server.crt
    chmod 600 /certs/server.key
    chmod 644 /certs/server.crt
  " || fail "cert generation failed"

log "Done: $CERT_DIR/server.crt (644), $CERT_DIR/server.key (600)."
log "Apply it: docker compose up -d (recreates postgres+api automatically)."
