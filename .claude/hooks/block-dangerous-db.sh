#!/usr/bin/env bash
set -euo pipefail

# 安全 hook 依賴 jq；缺 jq 時 fail-closed（擋下並說明），避免守門員無聲失效。
if ! command -v jq >/dev/null 2>&1; then
  printf 'block-dangerous-db hook: 找不到 jq，無法檢查命令內容。請安裝 jq（brew install jq）。\n' >&2
  exit 2
fi

input=$(cat)
shell_cmd=$(printf '%s' "$input" | jq -r '.tool_input.command // empty')
sql_text=$(printf '%s' "$input" | jq -r '.tool_input.query // .tool_input.sql // empty')

block() {
  printf 'BLOCKED: %s\n依 CLAUDE.md：必須先詢問使用者才能執行。\n' "$1" >&2
  exit 2
}

# --- 直接 SQL 輸入（例如 MCP postgres 工具）---
if [ -n "$sql_text" ]; then
  sql_upper=$(printf '%s' "$sql_text" | tr '[:lower:]' '[:upper:]')
  if printf '%s' "$sql_upper" | grep -qE 'DROP[[:space:]]+(TABLE|DATABASE|SCHEMA|INDEX|VIEW|SEQUENCE|FUNCTION|PROCEDURE|TRIGGER|TYPE)'; then
    block 'SQL DROP 為破壞性操作。'
  fi
  if printf '%s' "$sql_upper" | grep -q 'TRUNCATE'; then
    block 'TRUNCATE 為破壞性操作。'
  fi
  if printf '%s' "$sql_upper" | grep -qE 'DELETE[[:space:]]+FROM' && ! printf '%s' "$sql_upper" | grep -q 'WHERE'; then
    block '無 WHERE 的 DELETE 為破壞性操作（delete-all）。'
  fi
fi

[ -z "$shell_cmd" ] && exit 0

# --- 唯讀搜尋快速放行 ---
#
# 底下的規則比對的是「整條命令字串」，所以連 grep 的搜尋樣式裡出現危險字樣
# 也會中招。實際踩過兩次，兩者都不可能執行任何東西：
#   grep -rn -iE 'CREATE INDEX|DROP INDEX' migrations/*.sql | sed '...'
#   echo '...'; grep -n 'goose Up\|goose Down' migrations/x.sql; echo
# 誤擋的代價不只是慢：它逼人把樣式寫成 DR[O]P 來迴避自家守門員，而一個需要
# 被繞過才能工作的守門員，很快就會被整個關掉。
#
# 關鍵觀察：這類誤判的危險字樣一律出現在「被引號包住的參數」裡——那是資料，
# 不是被呼叫的程式。所以先把引號區段整段挖空再判斷：
#   grep -E "DROP INDEX" migrations/  ->  grep -E  migrations/   開頭 grep，放行
#   psql -c "DROP TABLE x"            ->  psql -c               開頭 psql，照舊全檢
# 判斷用挖空後的字串，實際檢查仍跑在原始字串上——只要走不到快速路徑，引號內
# 的內容完全不受影響。
readonly_search() {
  local stripped segments seg first

  # 命令替換即使包在雙引號裡也會執行，所以這項必須驗原始字串。若等挖空後才
  # 驗，grep "$(dropdb x)" 會因為整段被當成引號內容而漏掉。
  case "$shell_cmd" in
    *'$('*|*'`'*) return 1 ;;
  esac

  # awk/sed 可經 system() 脫逃到 shell，而那段程式必然在引號裡、剛好會被挖空。
  if printf '%s' "$shell_cmd" | grep -qE 'system[[:space:]]*\(|-exec|-delete'; then
    return 1
  fi

  stripped=$(printf '%s' "$shell_cmd" | sed "s/'[^']*'/ /g; s/\"[^\"]*\"/ /g")

  # 切開所有命令分隔符。引號已挖空，此時切才不會把 grep -E 'a|b' 誤切成兩段。
  segments=$(printf '%s' "$stripped" | sed 's/&&/\
/g; s/||/\
/g' | tr ';|' '\n\n')

  # 切完仍殘留 & 是背景執行；重導向會寫檔，兩者都不走快速路徑。
  case "$segments" in
    *'&'*|*'>'*|*'<'*) return 1 ;;
  esac

  # 每一段的第一個字都必須是唯讀工具，才算整條命令都是唯讀。psql/goose/docker
  # 等都不在白名單，所以 `cat x | psql` 這種會在第二段被擋下——而 `grep psql f`
  # 的第一個字是 grep，照樣放行。判斷「位置」而非「有沒有出現」，才不會把
  # 「搜尋這個字」誤當成「執行這個程式」。
  local saw_segment=0
  while IFS= read -r seg; do
    seg="${seg#"${seg%%[![:space:]]*}"}"
    if [ -z "$seg" ]; then
      continue
    fi
    saw_segment=1
    first="${seg%%[[:space:]]*}"
    first="${first##*/}"
    case "$first" in
      grep|rg|egrep|fgrep|ag|ls|cat|head|tail|wc|sort|uniq|cut|nl|tr|column|comm|diff|sed|awk|basename|dirname|file|stat|jq|echo|printf) ;;
      *) return 1 ;;
    esac
  done <<< "$segments"

  if [ "$saw_segment" -eq 0 ]; then
    return 1
  fi
  return 0
}

# 注意：全程用 if/then，不用 `cmd && return 1`。在 set -e 之下，一個回傳
# 非零的 && 串列會直接讓整個腳本結束——守門員會在「沒有偵測到危險」時無聲
# 退出並放行。同 repo 的 go-build-on-edit.sh 就踩過這個坑。
if readonly_search; then
  exit 0
fi

upper=$(printf '%s' "$shell_cmd" | tr '[:lower:]' '[:upper:]')

# DROP TABLE / DATABASE / SCHEMA / INDEX / VIEW / SEQUENCE / FUNCTION / PROCEDURE / TRIGGER / TYPE
if printf '%s' "$upper" | grep -qE 'DROP[[:space:]]+(TABLE|DATABASE|SCHEMA|INDEX|VIEW|SEQUENCE|FUNCTION|PROCEDURE|TRIGGER|TYPE)'; then
  block 'SQL DROP 為破壞性操作。'
fi

# dropdb CLI
# 分隔符用 [^A-Za-z0-9_-] 而非 [[:space:];|&]：舊字元類別不含 ( 與反引號，
# 所以 $(dropdb x)、`dropdb x`、awk 'system("dropdb x")' 全都漏過去。允許 /
# 當分隔符，/usr/bin/dropdb 才擋得到。
if printf '%s' "$shell_cmd" | grep -qE '(^|[^A-Za-z0-9_-])dropdb([^A-Za-z0-9_-]|$)'; then
  block 'dropdb 為破壞性操作。'
fi

# goose down / reset / down-to
if printf '%s' "$shell_cmd" | grep -qiE 'goose[[:space:]].*\b(down|reset|down-to)\b'; then
  block 'goose migrate down/reset 為破壞性操作。'
fi

# docker compose down -v / --volumes（刪除 volume = 資料庫重置）
if printf '%s' "$shell_cmd" | grep -qiE 'docker([[:space:]]+compose|-compose)[[:space:]]' \
   && printf '%s' "$shell_cmd" | grep -qiE '[[:space:]]down([[:space:]]|$)' \
   && printf '%s' "$shell_cmd" | grep -qE '(^|[[:space:]])-[A-Za-z]*v([[:space:]]|$)|--volumes'; then
  block 'docker compose down -v/--volumes 會刪除資料庫 volume。'
fi

# docker volume rm / prune
if printf '%s' "$shell_cmd" | grep -qiE 'docker[[:space:]]+volume[[:space:]]+(rm|prune)'; then
  block 'docker volume rm/prune 為破壞性操作。'
fi

# TRUNCATE via psql（允許 go test 內部的 truncateAll，只擋直接 SQL 呼叫）
if printf '%s' "$shell_cmd" | grep -qi 'psql' && printf '%s' "$upper" | grep -q 'TRUNCATE'; then
  block 'psql TRUNCATE 為破壞性操作。'
fi

# DELETE FROM 無 WHERE via psql（delete-all）
if printf '%s' "$shell_cmd" | grep -qi 'psql' && printf '%s' "$upper" | grep -qE 'DELETE[[:space:]]+FROM' \
   && ! printf '%s' "$upper" | grep -q 'WHERE'; then
  block 'psql 無 WHERE 的 DELETE 為破壞性操作（delete-all）。'
fi

exit 0
