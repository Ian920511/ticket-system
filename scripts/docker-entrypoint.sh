#!/bin/sh
set -e

echo "==> Running database migrations..."
/app/goose -dir /app/migrations postgres "$DATABASE_URL" up

if [ "${SEED_ENABLED:-false}" = "true" ]; then
  echo "==> Seeding database..."
  /app/seed
fi

echo "==> Starting server..."
exec /app/server
