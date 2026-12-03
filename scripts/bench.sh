#!/usr/bin/env bash
set -euo pipefail
ROOT=$(cd "$(dirname "$0")/.." && pwd)
cd "$ROOT"

case "${1:-}" in
  --list)     exec go tool godes bench list --json ;;
  --profiles) shift; exec go tool godes profiles "$@" ;;
  "")         exec go tool godes bench list ;;
  -h|--help|help) exec go tool godes help ;;
  *)          exec go tool godes bench run "$@" ;;
esac
