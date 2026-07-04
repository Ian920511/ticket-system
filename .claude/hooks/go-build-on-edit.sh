#!/usr/bin/env bash
set -euo pipefail

input=$(cat)
file_path=$(printf '%s' "$input" | jq -r '.tool_input.file_path // empty' 2>/dev/null) || file_path=""

# 只針對 .go 檔
[[ "$file_path" != *.go ]] && exit 0

# 找 git root（即專案根目錄）
project_root=$(git -C "$(dirname "$file_path")" rev-parse --show-toplevel 2>/dev/null) || exit 0

# 注意：不可寫成 output=$(...) 後再檢查 $?——set -e 會在賦值失敗當下終止腳本，
# exit 2 與錯誤訊息永遠不會執行（本 hook 曾因此完全失效）。
if ! output=$(cd "$project_root" && go build ./... 2>&1); then
  printf 'Build failed after editing %s:\n%s\n' "$file_path" "$output" >&2
  exit 2
fi

exit 0
