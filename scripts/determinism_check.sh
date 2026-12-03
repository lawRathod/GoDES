#!/usr/bin/env bash
set -uo pipefail
cd "$(dirname "$0")/.." || exit 2

bench=${1:?usage: determinism_check.sh <bench> [n]}
n=${2:-10}
root=out/determinism/$bench
rm -rf "$root"; mkdir -p "$root"

for i in $(seq 1 "$n"); do
  ./scripts/bench.sh "$bench" -seed 1 -budget 300s -record "$root" -- -timeout 400s \
    >"$root/run-$i.log" 2>&1
done

python3 "$(dirname "$0")/determinism_check.py" "$bench" "$n" "$root"
