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

upper=$(printf '%s' "$shell_cmd" | tr '[:lower:]' '[:upper:]')

# DROP TABLE / DATABASE / SCHEMA / INDEX / VIEW / SEQUENCE / FUNCTION / PROCEDURE / TRIGGER / TYPE
if printf '%s' "$upper" | grep -qE 'DROP[[:space:]]+(TABLE|DATABASE|SCHEMA|INDEX|VIEW|SEQUENCE|FUNCTION|PROCEDURE|TRIGGER|TYPE)'; then
  block 'SQL DROP 為破壞性操作。'
fi

# dropdb CLI
if printf '%s' "$shell_cmd" | grep -qE '(^|[[:space:];|&])dropdb([[:space:]]|$)'; then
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
