#!/usr/bin/env bash
set -euo pipefail

input=$(cat)
file_path=$(printf '%s' "$input" | jq -r '.tool_input.file_path // empty' 2>/dev/null)

# 只針對 .go 檔
[[ "$file_path" != *.go ]] && exit 0

# 找 git root（即專案根目錄）
project_root=$(git -C "$(dirname "$file_path")" rev-parse --show-toplevel 2>/dev/null) || exit 0

output=$(cd "$project_root" && go build ./... 2>&1)
if [ $? -ne 0 ]; then
  printf 'Build failed after editing %s:\n%s\n' "$file_path" "$output"
  exit 2
fi

exit 0
