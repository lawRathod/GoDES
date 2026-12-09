#!/bin/bash
# brief-02 ladder, resumable: for each (rate, arm), run the seeds that have no row yet, 4-way, under the guard.
#   sweep.sh [N] [TAG]     N = seeds per cell (default 20), TAG = optional marker appended to the log lines
set -u
N=${1:-20}
cd "$(dirname "$0")/../../../.." || exit 1
run() { # rate arm
  local r=$1 arm=$2
  local have missing n
  have=$(for f in out/etcd/metastable-$arm-r$r-q*-burst*-s*/record.json out/etcd/metastable-$arm-r$r-q*-burst*/record.json; do
           [ -e "$f" ] || continue; d=$(dirname "$f"); echo "${d##*-s}"; done 2>/dev/null | sort -n | uniq)
  missing=$(comm -23 <(seq 1 "$N") <(echo "$have" | sort -n))
  n=$(echo "$missing" | grep -c . || true)
  echo "sweep $arm r=$r: $(echo "$have" | grep -c . || true) have, $n to run $(date +%H:%M:%S)"
  [ "$n" -gt 0 ] && echo "$missing" | xargs -P 4 -I{} ./spotlight/etcd/experiments/metastable/cell.sh "$r" "$arm" {}
  echo "sweep $arm r=$r: complete $(date +%H:%M:%S)"
}
for r in 10 20 30 36; do run "$r" sync; done
run 36 drop
run 36 bounded
echo "sweep: ALL DONE $(date +%H:%M:%S)"
