Create a git commit for staged changes in this ticket-system project.

## Steps

1. Run `git diff --staged` and `git status` to understand what is staged.
   - If files ARE already staged, still check them against the current conversation
     context. Anything unrelated to this work session must not ride along: list it
     and ask "以下已 staged 的檔案看起來與本次工作無關：\n`<list>`\n要 `git restore --staged` 移出嗎？(y/n)"
   - Never fold leftover changes into this commit, and never open a separate commit
     just to absorb them — leave them unstaged for the user to decide.

2. If nothing is staged, inspect `git status` for untracked and modified files.
   - Based on the current conversation context, identify which files belong to this work session.
   - Exclude noise files: `coverage-*.out`, `seed`, `*.exe`, `.env`, `vendor/`
   - List the proposed files and ask: "沒有加入任何檔案。建議將以下檔案加入這次的 commit：\n`<list>`\n要繼續嗎？(y/n 或調整)"
   - Wait for explicit confirmation. Only after confirmation, run `git add <proposed files>` and continue to Step 3.
   - If there are no relevant files to stage after filtering, inform the user and stop.

3. If staged changes include files in `migrations/`, `internal/repository/`,
   `internal/service/`, `internal/queue/`, or `internal/payment/`, run integration
   tests first.

   Always go through the Makefile — it is the single entry point for test commands
   (CLAUDE.md), and hand-written `go test` invocations drift from it silently. The
   flag that matters most here is `-count=1`: without it `go test` replays a cached
   `ok` without ever opening a database connection, so a green result would prove
   nothing. `make test-integration` carries it.

   If `migrations/` files are staged, sync the test DB schema first (same as /db-migrate):
   ```
   make migrate-test
   ```
   Then run:
   ```
   TEST_REDIS_URL=localhost:6379 make test-integration
   ```
   `TEST_REDIS_URL` is what makes the real-Redis queue cases actually run; without it
   they skip in silence. If Redis is not up, rerun as plain `make test-integration`
   and say explicitly in the report that those cases were skipped.

   If tests fail, show the errors and stop. Do not commit with failing tests.

4. Generate a commit message following conventional commits format:
   ```
   <type>(<scope>): <short description>
   ```
   Types: `feat`, `fix`, `refactor`, `test`, `docs`, `chore`, `perf`, `ci`
   Scope: the main package or area changed (e.g. `reservation`, `migration`, `queue`, `http`)

   Keep the subject line under 72 characters. Add a body only if the change needs explanation (e.g. why, not what).

   Write the subject and body in **English** — this is a public repo and the
   existing history is English. (Conversation with the user stays in 繁體中文.)

   End the message with the `Co-Authored-By:` trailer, matching the existing history.

5. Show the proposed commit message and ask: "這個 commit message 可以嗎？(y/n 或直接給修改意見)"

6. Only after explicit confirmation (or after incorporating feedback), commit.
   Use a heredoc, not `-m`: the message has a body and a trailer, and `-m` mangles
   blank lines and forces awkward quoting.
   ```
   git commit -F - <<'EOF'
   <message>
   EOF
   ```

7. Do NOT run `git push` automatically.

## Rules
- Never commit if tests are failing
- Never auto-stage unstaged files
- Never auto-push after committing
- Commit only the files belonging to this work session — unrelated leftover changes
  are neither committed nor swept into a separate commit
- Never put roadmap task IDs (`R-10`, `R-28`, ...) in the subject or body; describe
  what the change does instead
- Run test commands through the Makefile, never a hand-written `go test`/`goose`
