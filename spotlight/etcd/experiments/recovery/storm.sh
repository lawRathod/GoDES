#!/usr/bin/env bash
set -uo pipefail
HERE=$(cd "$(dirname "$0")" && pwd)

run_arm() {
  local policy=$1 workers=$2 queue=$3
  echo
  echo "=================== arm: retry=$policy workers=$workers queue=$queue"
  ( cd "$HERE" && go run ./cmd/recoverystorm \
      --retry "$policy" --workers "$workers" --queue "$queue" "$@" 2>&1 | grep -E '^(STORM|ARM|PHASE)' ) || true
}

for policy in sync backoff jitter; do
  run_arm "$policy" 8 2000 "${1:-}"
done
