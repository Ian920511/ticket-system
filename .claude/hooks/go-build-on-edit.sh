#!/usr/bin/env bash
set -euo pipefail

input=$(cat)
file_path=$(printf '%s' "$input" | jq -r '.tool_input.file_path // empty' 2>/dev/null) || file_path=""

# 只針對 .go 檔
[[ "$file_path" != *.go ]] && exit 0

# 找 git root（即專案根目錄）
project_root=$(git -C "$(dirname "$file_path")" rev-parse --show-toplevel 2>/dev/null) || exit 0

# 注意：不可寫成 output=$(...) 後再檢查 $?——set -e 會在賦值失敗當下終止腳本，
# 錯誤訊息永遠不會執行（本 hook 曾因此完全失效）。
if ! output=$(cd "$project_root" && go build ./... 2>&1); then
  # 刻意不用 exit 2：多檔重構途中（改完 A、尚未改 B）build 必然失敗，硬擋
  # 只會把一次重構切成一連串被中斷的回合。
  #
  # 但也不能只是 printf 到 stderr 後 exit 0——PostToolUse 在 exit 0 時
  # stderr 直接被忽略、純文字 stdout 只進 debug log，兩者 Claude 都看不到，
  # 等於把守門員換成了瞎子。要「不阻擋但仍然可見」，唯一的管道是 exit 0
  # 搭配 stdout 輸出 hookSpecificOutput.additionalContext，它會以 system
  # reminder 的形式插進 tool result 旁邊。
  #
  # 用 jq -n 組 JSON 而非手寫字串：go build 的輸出含引號、換行與反斜線，
  # 手動插值會產生無效 JSON，而無效 JSON 會被靜默丟棄——又變回瞎子。
  if command -v jq >/dev/null 2>&1; then
    jq -n --arg msg "go build ./... failed after editing ${file_path} (not blocking; fix before finishing):
${output}" \
      '{hookSpecificOutput: {hookEventName: "PostToolUse", additionalContext: $msg}}'
  else
    # 沒有 jq 就退回非零離開碼：不阻擋，但至少讓使用者在 transcript 看到一行。
    printf 'go build failed after editing %s (jq missing, cannot report details)\n' "$file_path" >&2
    exit 1
  fi
fi

exit 0
