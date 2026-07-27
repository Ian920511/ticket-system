#!/bin/bash
#
# Self-signed TLS cert/key for the docker-compose `postgres` service (R-23),
# so DATABASE_URL can move from sslmode=disable to sslmode=require. Output
# is gitignored — never commit it.
#
# Runs openssl inside a throwaway `postgres:16` container (not host openssl)
# so the key file's ownership and permissions can be fixed up without
# host-side sudo.
#
# Postgres refuses to start if the private key is group/world-readable unless
# owned by root (https://www.postgresql.org/docs/current/ssl-tcp.html), so this
# used to just `chmod 600` and reason that 0600 satisfies the rule under either
# ownership outcome. That reasoning was sound and still wrong, because it
# addressed Postgres's *policy* check and not the kernel's: on Docker Desktop
# for Mac the bind-mount layer remaps ownership so the key arrives owned by
# uid 999 and the server can open it, but on a Linux bind mount the real
# ownership survives — root-owned, 0600 — and the server runs as uid 999, which
# simply cannot read it. The failure is an OS-level "Permission denied" on
# open(), never reaching the policy check at all. It surfaced the first time
# this ran on a Linux runner (the Load Test workflow, 2026-07-27).
#
# So: chown to 999:999 explicitly, and then *verify the property that matters*
# — that uid 999 can read the key — rather than trusting any particular
# ownership mechanism. chown is best-effort because Docker Desktop's mount
# layer may ignore it; the readability check is what actually gates success, and
# it behaves identically on both backends because both are bind mounts of the
# same host directory.
#
# See the "Postgres won't start after enabling SSL" failure mode in
# docs/runbook.md if this ever needs re-diagnosing on a different setup.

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
    chown 999:999 /certs/server.key /certs/server.crt 2>/dev/null || true
    chmod 600 /certs/server.key
    chmod 644 /certs/server.crt
    su -s /bin/sh postgres -c 'test -r /certs/server.key' || {
      echo 'gen-dev-certs.sh: FATAL: uid 999 (postgres) cannot read the generated key.' >&2
      ls -ln /certs >&2
      exit 1
    }
  " || fail "cert generation failed"

log "Done: $CERT_DIR/server.crt (644), $CERT_DIR/server.key (600, readable by uid 999)."
log "Apply it: docker compose up -d (recreates postgres+api automatically)."
