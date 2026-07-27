#!/usr/bin/env bash
# block-dangerous-db.sh 的行為測試。
#
# 跑法：.claude/hooks/block-dangerous-db_test.sh
#
# 這支 hook 是唯一擋在破壞性資料庫操作前面的東西，而它同時要「擋住該擋的」
# 與「放行唯讀命令」——兩邊都會回歸，所以兩邊都測。
set -uo pipefail

# 可用 BLOCK_HOOK 指定要測哪一份，方便拿舊版當 canary 驗證測試真的抓得到迴歸：
#   BLOCK_HOOK=/tmp/orig-hook.sh .claude/hooks/block-dangerous-db_test.sh
HOOK="${BLOCK_HOOK:-$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)/block-dangerous-db.sh}"
pass=0
fail=0

# run <expected_exit> <描述> <json>
run() {
  local want="$1" desc="$2" json="$3" got
  printf '%s' "$json" | "$HOOK" >/dev/null 2>&1
  got=$?
  if [ "$got" -eq "$want" ]; then
    pass=$((pass + 1))
  else
    fail=$((fail + 1))
    printf '  FAIL  %s\n        expected exit %s, got %s\n' "$desc" "$want" "$got"
  fi
}

# 用 jq 組 JSON，避免命令裡的引號破壞測資本身。
cmd_json() { jq -n --arg c "$1" '{tool_input: {command: $c}}'; }
sql_json() { jq -n --arg q "$1" '{tool_input: {query: $q}}'; }

blocks() { run 2 "$1" "$(cmd_json "$2")"; }
allows() { run 0 "$1" "$(cmd_json "$2")"; }
sql_blocks() { run 2 "$1" "$(sql_json "$2")"; }
sql_allows() { run 0 "$1" "$(sql_json "$2")"; }

echo "== 必須擋下 =="
blocks 'psql DROP TABLE'        'psql -c "DROP TABLE users"'
blocks 'psql DROP DATABASE'     'psql -c "DROP DATABASE ticketdb"'
blocks 'dropdb CLI'             'dropdb ticketdb'
blocks 'goose down'             'goose -dir migrations postgres "postgres://x" down'
blocks 'goose reset'            'goose -dir migrations postgres "postgres://x" reset'
blocks 'goose down-to'          'goose -dir migrations postgres "postgres://x" down-to 20260101000000'
blocks 'compose down -v'        'docker compose down -v'
blocks 'compose down --volumes' 'docker compose down --volumes'
blocks 'docker volume rm'       'docker volume rm ticket_pgdata'
blocks 'docker volume prune'    'docker volume prune -f'
blocks 'psql TRUNCATE'          'psql -c "TRUNCATE reservations"'
blocks 'psql DELETE 無 WHERE'   'psql -c "DELETE FROM reservations"'

echo "== 快速放行不得成為後門 =="
# 命令替換在雙引號內仍會執行；挖空引號後就看不見了，必須驗原始字串。
blocks '雙引號內的 $() 執行'    'grep "$(dropdb ticketdb)" migrations/x.sql'
blocks '反引號執行'             'grep `dropdb ticketdb` migrations/x.sql'
# awk/sed 的程式碼在引號裡，剛好會被挖空——system() 必須在原始字串就攔下。
blocks 'awk system() 脫逃'      "awk 'system(\"dropdb ticketdb\")' f"
# 挖空後仍看得到 psql，代表它是被呼叫的程式而非搜尋字串。
blocks 'pipe 進 psql'           'cat drop.sql | psql -c "TRUNCATE reservations"'

echo "== 曾經被誤擋的唯讀命令（迴歸） =="
allows 'grep 樣式含 DROP INDEX 後接 sed' \
  "grep -rn -iE 'CREATE INDEX|DROP INDEX' migrations/*.sql | sed 's/CONCURRENTLY //'"
allows 'echo/grep 串接且樣式含 goose Down' \
  'echo "### markers ###"; grep -n "goose Up\|goose Down" migrations/x.sql; echo'
allows 'grep 樣式含 TRUNCATE'   'grep -rn "TRUNCATE" internal/repository/'
allows 'grep 樣式含 dropdb'     'grep -rn "dropdb" docs/runbook.md'

echo "== 一般唯讀命令 =="
allows 'ls'                     'ls -la migrations/'
allows 'cat | head'             'cat CLAUDE.md | head -20'
allows 'grep | wc'              'grep -c func internal/repository/reservation_repo.go | wc -l'

echo "== 非唯讀但無害，須照舊放行 =="
allows 'make test-all'          'make test-all'
allows 'docker ps'              'docker ps --format "{{.Names}}"'
allows 'psql SELECT'            'psql -c "SELECT count(*) FROM reservations"'
allows 'psql DELETE 有 WHERE'   'psql -c "DELETE FROM reservations WHERE id = 1"'
allows 'goose up'               'goose -dir migrations postgres "postgres://x" up'

echo "== MCP 直接 SQL 輸入 =="
sql_blocks 'MCP DROP TABLE'     'DROP TABLE reservations'
sql_blocks 'MCP TRUNCATE'       'TRUNCATE ticket_stock'
sql_blocks 'MCP DELETE 無 WHERE' 'DELETE FROM reservations'
sql_allows 'MCP SELECT'         'SELECT * FROM ticket_stock WHERE activity_id = 1'
sql_allows 'MCP DELETE 有 WHERE' 'DELETE FROM reservations WHERE id = 1'

printf '\n%s passed, %s failed\n' "$pass" "$fail"
[ "$fail" -eq 0 ]
