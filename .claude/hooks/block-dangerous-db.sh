#!/usr/bin/env bash
set -euo pipefail

input=$(cat)
command=$(printf '%s' "$input" | jq -r '.tool_input.command // empty' 2>/dev/null)
[ -z "$command" ] && exit 0

upper=$(printf '%s' "$command" | tr '[:lower:]' '[:upper:]')

# DROP TABLE / DATABASE / SCHEMA / INDEX / VIEW / SEQUENCE / FUNCTION / PROCEDURE / TRIGGER / TYPE
if printf '%s' "$upper" | grep -qE 'DROP[[:space:]]+(TABLE|DATABASE|SCHEMA|INDEX|VIEW|SEQUENCE|FUNCTION|PROCEDURE|TRIGGER|TYPE)'; then
  printf 'BLOCKED: SQL DROP 為破壞性操作。\n依 CLAUDE.md：必須先詢問使用者才能執行。\n' >&2
  exit 2
fi

# goose down / reset / down-to
if printf '%s' "$command" | grep -qiE 'goose[[:space:]].*\b(down|reset|down-to)\b'; then
  printf 'BLOCKED: goose migrate down/reset 為破壞性操作。\n依 CLAUDE.md：必須先詢問使用者才能執行。\n' >&2
  exit 2
fi

# TRUNCATE via psql（允許 go test 內部的 truncateAll，只擋直接 SQL 呼叫）
if printf '%s' "$command" | grep -qi 'psql' && printf '%s' "$upper" | grep -qi 'TRUNCATE'; then
  printf 'BLOCKED: psql TRUNCATE 為破壞性操作。\n依 CLAUDE.md：必須先詢問使用者才能執行。\n' >&2
  exit 2
fi

exit 0
