#!/usr/bin/env bash
# .env を読み込んで、投稿せずに（DRY_RUN）ログインとフォロー一覧の取得を試す。
set -euo pipefail
cd "$(dirname "$0")"

if [ ! -f .env ]; then
  echo ".env がありません。次の形式で作成してください:" >&2
  echo "  KADOCOMI_EMAIL=you@example.com" >&2
  echo "  KADOCOMI_PASSWORD=..." >&2
  exit 1
fi
set -a; . ./.env; set +a

# Go が PATH に無ければ、作業用に入れた Go を使う
if ! command -v go >/dev/null 2>&1; then
  SP=/tmp/claude-1000/-home-kz-wk-mixi2/cddb5a81-5df4-4b9e-be05-3b0d8de495c2/scratchpad
  export PATH="$SP/go/bin:$PATH" GOPATH="$SP/gopath" GOCACHE="$SP/gocache"
fi

# 本番の state.json に触れないよう一時ファイルを使う
export STATE_FILE="$(mktemp -u)"
DRY_RUN=1 go run .
