#!/usr/bin/env bash
set -uo pipefail
HERE=$(cd "$(dirname "$0")" && pwd)
ROOT=$(cd "$HERE/../../.." && pwd)
NS=faultlab-temporal-deadline-collapse
OUT=$ROOT/out/temporal-k8s
mkdir -p "$OUT"
: >> "$OUT/cells.log"

set_literal() { # key value
  python3 - "$HERE/kustomization.yaml" "$1" "$2" <<'PY'
import re, sys
path, k, v = sys.argv[1], sys.argv[2], sys.argv[3]
s = open(path).read()
new, n = re.subn(r'(- %s=)[^\n]*' % re.escape(k), r'\g<1>%s' % v, s)
if n != 1:
    sys.exit("expected exactly one %s literal in %s, found %d" % (k, path, n))
open(path, "w").write(new)
PY
}

cell() { # s2s_ms outage_s(SECONDS -- the driver multiplies by time.Second)
  local s2s=$1 outage=$2 at=5
  [ "$outage" = 0 ] && at=0
  set_literal S2S_MS "$s2s"
  set_literal OUTAGE_S "$outage"
  set_literal OUTAGE_AT_S "$at"
  kubectl -n "$NS" delete job driver --ignore-not-found --wait=true >/dev/null 2>&1
  kubectl apply -k "$HERE" >/dev/null || { echo "apply failed for s2s=$s2s outage=$outage" >&2; return 1; }
  if ! kubectl -n "$NS" wait --for=condition=complete job/driver --timeout=300s >/dev/null 2>&1; then
    echo "== s2s=$s2s outage=$outage: job did not complete" | tee -a "$OUT/cells.log"
    kubectl -n "$NS" logs job/driver --tail=20 2>&1 | tail -5
    return 1
  fi
  local line
  line=$(kubectl -n "$NS" logs job/driver 2>/dev/null | grep '^S2S_RESULT' | tail -1)
  local slots
  slots=$(grep -oE 'ACTIVITY_SLOTS=[0-9]+' "$HERE/kustomization.yaml" | cut -d= -f2)
  # The capacity belongs in the cell's identity: without it a mu-ladder cell is identifiable only by its
  # inflight_max after the fact.
  echo "== s2s=$s2s outage=$outage slots=$slots" | tee -a "$OUT/cells.log"
  echo "$line" | tee -a "$OUT/cells.log"
}

if [ $# -ge 2 ]; then
  cell "$1" "$2"
  exit $?
fi

# The two outage lengths of the bench study, the deadline sweep, and the no-outage control.
for outage in 15 5; do
  for s2s in 1000 2000 5000 10000 20000 0; do cell "$s2s" "$outage"; done
done
for s2s in 1000 0; do cell "$s2s" 0; done
