Sync the test database schema to the latest migration.

## When to use
- After `docker compose restart` or first `docker compose up`
- After pulling a branch that added new migrations
- After creating a new migration with `/migration`

## Steps

1. Run goose up on the test database:
   ```
   make migrate-test
   ```

2. Show the output. If migrations were applied, list which ones. If already up to date, say so.

3. If goose fails (e.g. DB not reachable), show the error and suggest:
   - Check `docker compose ps` to confirm postgres is running on port 5433
   - Run `docker compose up -d` if not running

## Notes
- Always targets port 5433 (test DB). Never port 5432 (production). `make migrate-test`
  expands to `goose -dir migrations postgres "$TEST_DATABASE_URL" up`, and the Makefile's
  default `TEST_DATABASE_URL` is the 5433 test DB — go through the make target rather than
  a hand-written goose command, so this guarantee holds in one place.
- Does not run tests — just migrates the schema.
