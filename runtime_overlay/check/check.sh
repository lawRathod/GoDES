#!/usr/bin/env bash
# Thin entry point: the checks themselves live in Go (contracts, determinism,
# leak scoreboard) and in mutation_gate.py. Kept so existing documentation and
# habits that call check.sh still work.
set -euo pipefail
ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd)"
exec make -C "$ROOT" check-overlay
