Sync the test database schema to the latest migration.

## When to use
- After `docker compose restart` or first `docker compose up`
- After pulling a branch that added new migrations
- After creating a new migration with `/migration`

## Steps

1. Run goose up on the test database:
   ```
   goose -dir migrations postgres "postgres://ticket:ticket@localhost:5433/ticketdb_test?sslmode=disable" up
   ```

2. Show the output. If migrations were applied, list which ones. If already up to date, say so.

3. If goose fails (e.g. DB not reachable), show the error and suggest:
   - Check `docker compose ps` to confirm postgres is running on port 5433
   - Run `docker compose up -d` if not running

## Notes
- Always targets port 5433 (test DB). Never port 5432 (production).
- Does not run tests — just migrates the schema.
