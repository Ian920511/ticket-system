Create a git commit for staged changes in this ticket-system project.

## Steps

1. Run `git diff --staged` and `git status` to understand what is staged.

2. If nothing is staged, inspect `git status` for untracked and modified files.
   - Based on the current conversation context, identify which files belong to this work session.
   - Exclude noise files: `coverage-*.out`, `seed`, `*.exe`, `.env`, `vendor/`
   - List the proposed files and ask: "沒有加入任何檔案。建議將以下檔案加入這次的 commit：\n`<list>`\n要繼續嗎？(y/n 或調整)"
   - Wait for explicit confirmation. Only after confirmation, run `git add <proposed files>` and continue to Step 3.
   - If there are no relevant files to stage after filtering, inform the user and stop.

3. If staged changes include files in `migrations/`, `internal/repository/`, or `internal/service/`, run integration tests first.
   If `migrations/` files are staged, sync the test DB schema before testing (same as /db-migrate):
   ```
   goose -dir migrations postgres "postgres://ticket:ticket@localhost:5433/ticketdb_test?sslmode=disable" up
   ```
   Then run:
   ```
   TEST_DATABASE_URL=postgres://ticket:ticket@localhost:5433/ticketdb_test?sslmode=disable go test -race -p 1 ./internal/repository/... ./internal/service/...
   ```
   If tests fail, show the errors and stop. Do not commit with failing tests.

4. Generate a commit message following conventional commits format:
   ```
   <type>(<scope>): <short description>
   ```
   Types: `feat`, `fix`, `refactor`, `test`, `docs`, `chore`, `perf`
   Scope: the main package or area changed (e.g. `reservation`, `migration`, `queue`, `http`)

   Keep the subject line under 72 characters. Add a body only if the change needs explanation (e.g. why, not what).

5. Show the proposed commit message and ask: "這個 commit message 可以嗎？(y/n 或直接給修改意見)"

6. Only after explicit confirmation (or after incorporating feedback), run:
   ```
   git commit -m "<message>"
   ```

7. Do NOT run `git push` automatically.

## Rules
- Never commit if tests are failing
- Never auto-stage unstaged files
- Never auto-push after committing
