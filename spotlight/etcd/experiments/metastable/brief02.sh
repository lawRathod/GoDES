#!/bin/bash
# brief 02: transient trigger (T1) with a healthy control, three client arms, resumable and guarded-friendly.
#   brief02.sh [N]      N = seeds per cell (default 20)
set -u
N=${1:-20}
cd "$(dirname "$0")/../../../.." || exit 1
CELL=./spotlight/etcd/experiments/metastable/cell2.sh
seeds_have() { # rate arm cap burst -> seed list with a row
  local pat="out/etcd/metastable-$2-r$1-q*-burst*-cap*-s*"
  local pat2="out/etcd/metastable-$2-r$1-q*-cap*-s*"
  for f in $pat/record.json $pat2/record.json; do [ -e "$f" ] || continue; d=$(dirname "$f"); echo "${d##*-s}"; done 2>/dev/null | sort -n | uniq
}
run() { # rate arm cap burst
  local r=$1 arm=$2 cap=$3 burst=$4 tag="cap$3-burst$4"
  local have missing n
  have=$(seeds_have "$r" "$arm" "$cap" "$burst")
  missing=$(comm -23 <(seq 1 "$N") <(echo "$have" | sort -n))
  n=$(echo "$missing" | grep -c . || true)
  echo "B02 r=$r arm=$arm cap=$cap burst=$burst: $(echo "$have" | grep -c . || true) have, $n to run $(date +%H:%M:%S)"
  [ "$n" -gt 0 ] && echo "$missing" | xargs -P 3 -I{} "$CELL" "$r" "$arm" {} "$burst" "$cap"
  echo "B02 r=$r arm=$arm cap=$cap burst=$burst: done $(date +%H:%M:%S)"
}
for r in 10 20 30 36; do
  run "$r" sync 0 5000    # candidate sustaining effect: unbounded queue, sync retries
  run "$r" drop 0 5000    # control: shed on refusal
  run "$r" sync 100 5000  # control: queue bounded below the headroom
  run "$r" sync 0 0        # the no-trigger control at the same rate
done
echo "B02: ALL DONE $(date +%H:%M:%S)"
