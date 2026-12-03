#!/bin/bash
set -u
r=$1; arm=$2; seed=$3
cd "$(dirname "$0")/../../../.." || exit 1
BASE_TMP=${TMPDIR_BASE:-/var/tmp/godes}
mkdir -p "$BASE_TMP/logs"
export TMPDIR="$BASE_TMP/cell.$$"
mkdir -p "$TMPDIR"
trap 'rm -rf "$TMPDIR"' EXIT
pins=(-pinfile spotlight/etcd/pins/metastable-t1-2mib.pins -pin rate="$r" -pin arm="$arm")
[ -n "${DST_QUOTA:-}" ] && pins+=(-pin quota_bytes="$DST_QUOTA")
[ -n "${DST_OPERATOR_DELAY_MS:-}" ] && pins+=(-pin operator_delay_ms="$DST_OPERATOR_DELAY_MS")
[ -n "${DST_HORIZON_MS:-}" ] && pins+=(-pin horizon_ms="$DST_HORIZON_MS")
[ -n "${DST_BURST_WRITES:-}" ] && pins+=(-pin burst_writes="$DST_BURST_WRITES")
GODES_EXPERIMENT=metastable-bench DST_RETRY=$arm DST_WORKERS=${DST_WORKERS:-8} \
  DST_AUTOCOMPACT=${DST_AUTOCOMPACT:-2s} DST_KILL_AT_MID=${DST_KILL_AT_MID:-0} \
  timeout ${CELL_TIMEOUT:-700} ./scripts/bench.sh etcd -seed "$seed" "${pins[@]}" -record out \
    -- -run '^TestMetastable$' -timeout ${CELL_TIMEOUT:-650}s \
  >"$BASE_TMP/logs/meta-$r-$arm-$seed.log" 2>&1
