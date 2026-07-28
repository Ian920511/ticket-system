Create a new goose migration for this ticket-system project.

## Steps

1. If the user provided a description as an argument to this command, use it. Otherwise, ask: "這個 migration 要做什麼？（例如：add index on reservations.user_id）"

2. Generate the migration filename using the current timestamp in format `YYYYMMDDhhmmss_<snake_case_name>.sql`. Use the Bash tool to get the current timestamp: `date +%Y%m%d%H%M%S`

3. Write the migration file to `migrations/<timestamp>_<name>.sql` with this structure:
   ```sql
   -- +goose Up
   <up SQL here>

   -- +goose Down
   <down SQL here>
   ```

4. Apply the migration-review skill to check for:
   - Table lock risk (ACCESS EXCLUSIVE, blocking reads/writes)
   - Long-running operations or full table rewrites
   - Backward compatibility and zero-downtime safety
   - Constraint correctness for the stock invariant

5. Show the user the complete migration file content AND the review findings. Ask: "確認建立並套用這個 migration 嗎？(y/n)"

6. Only after explicit confirmation, run:
   ```
   make migrate-test
   ```
   (The Makefile is the single entry point — see CLAUDE.md. `migrate-test` expands to
   `goose -dir migrations postgres "$TEST_DATABASE_URL" up`, whose default DSN is the
   5433 test database.)

## Rules
- Never touch the `activities` table for stock data
- The stock invariant must hold: `available = total - confirmed - active_reservations`
- Index on an EXISTING table: use `CREATE INDEX CONCURRENTLY` in its own migration with `-- +goose NO TRANSACTION` at the top — goose wraps each migration in a transaction by default, and CONCURRENTLY cannot run inside one; without the directive the migration fails. Inline indexes in `CREATE TABLE` for brand-new tables need neither
- Always write a safe `-- +goose Down` that fully reverses the Up
- Do not run `goose up` without explicit user confirmation
