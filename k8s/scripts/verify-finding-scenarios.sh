#!/usr/bin/env bash
set -uo pipefail
cd "$(dirname "$0")/.."   # k8s/

BASE=systems/temporal
ARM_LONG_ACK=systems/overlays/temporal-long-ack-interval
ARM_FAIRNESS=systems/overlays/temporal-fairness-single-partition
ARM_SECONDARY=systems/overlays/temporal-secondary-visibility
POD=temporal-server-0
# Set by the arm loop; empty means "no arm selected yet", which resolves to the dynamic-config file.
ARM_CURRENT=""

SCENARIOS=(
  "temporal-priority-tracker-unbounded-keys||priority-tracker-unbounded-keys|true"
  "temporal-enhanced-describe-invented-build-ids||enhanced-describe-invented-build-ids|true"
  "temporal-batch-admission-no-lifetime-bound||batch-admission-no-lifetime-bound|na"
  "temporal-dispatch-rate-last-poller-wins||dispatch-rate-last-poller-wins|true"
  "temporal-backlog-age-gate-refuses-forwards||backlog-age-gate-refuses-forwards|na"
  "temporal-fairness-lru-forgets-limits|$ARM_FAIRNESS|fairness-lru-forgets-limits|true"
  "temporal-fair-reader-detector-absent|$ARM_FAIRNESS|fair-reader-detector-absent|true"
  "temporal-reschedule-pins-visibility-row|$ARM_LONG_ACK|reschedule-pins-visibility-row|true"
  "temporal-secondary-visibility-fails-soft|$ARM_SECONDARY|secondary-visibility-fails-soft|true"
)

wait_for_server() {
  kubectl -n temporal rollout status statefulset/temporal-server --timeout=240s >/dev/null 2>&1 || {
    echo "   ! the server did not become ready within 240s" >&2
    return 1
  }
}

arm_file() {
  case "$1" in
  *) echo "/etc/temporal/config/dynamicconfig/dynamic.yaml" ;;
  esac
}

wait_for_arm() {
  local marker=$1 want=$2
  local file
  file=$(arm_file "$ARM_CURRENT")
  for _ in $(seq 1 60); do
    n=$(kubectl -n temporal exec "$POD" -c temporal -- \
        cat "$file" 2>/dev/null | grep -c "$marker")
    [ "${n:-0}" = "$want" ] && return 0
    sleep 5
  done
  echo "   ! arm marker '$marker' did not reach $want within 300s (last: ${n:-0})" >&2
  return 1
}

run_scenario() {
  local dir=$1 ns=$2 id=$3 want=$4
  kubectl -n "$ns" delete job verdict --ignore-not-found >/dev/null 2>&1
  kubectl apply -k "scenarios/$dir" >/dev/null 2>&1 || { echo "   ! apply failed"; return 1; }
  for _ in $(seq 1 60); do
    st=$(kubectl -n "$ns" get job verdict -o jsonpath='{.status.succeeded}{.status.failed}' 2>/dev/null)
    [ -n "$st" ] && break
    sleep 5
  done
  line=$(kubectl -n "$ns" logs job/verdict 2>/dev/null | grep "^FINDING" | head -1)
  if [ -z "$line" ]; then
    printf '  FAIL %-8s no FINDING line (job status %s)\n' "$id" "${st:-absent}"
    return 1
  fi
  got=$(printf '%s' "$line" | grep -oE 'reproduced=(true|false|n/a)' | head -1 | cut -d= -f2)
  # `n/a` from the probe is written as `n/a`; treat `na` and `n/a` alike.
  [ "$got" = "n/a" ] && got=na
  if [ "$got" != "$want" ]; then
    printf '  FAIL %-8s reproduced=%s, want %s\n' "$id" "${got:-absent}" "$want"
    kubectl delete namespace "$ns" --wait=false >/dev/null 2>&1
    return 1
  fi
  printf '  ok   %-8s %s\n' "$id" "$(printf '%s' "$line" | cut -c1-150)"
  kubectl delete namespace "$ns" --wait=false >/dev/null 2>&1
  return 0
}

want=${1:-}
fail=0

echo "# arm-free scenarios (the system at its shipped settings)"
kubectl apply -k "$BASE" >/dev/null 2>&1
wait_for_server || true
wait_for_arm "AckInterval" 0 || true
for row in "${SCENARIOS[@]}"; do
  IFS='|' read -r dir arm id expect <<<"$row"
  [ -n "$arm" ] && continue
  [ -n "$want" ] && [ "$dir" != "$want" ] && continue
  run_scenario "$dir" "faultlab-$dir" "$id" "$expect" || fail=1
done

arm_marker() {
  case "$1" in
  "$ARM_LONG_ACK") echo "AckInterval" ;;
  "$ARM_FAIRNESS") echo "enableFairness" ;;
  "$ARM_SECONDARY") echo "enableReadFromSecondaryVisibility" ;;
  *) echo "" ;;
  esac
}
arm_want() {
  case "$1" in
  "$ARM_LONG_ACK") echo 2 ;;
  "$ARM_FAIRNESS") echo 1 ;;
  "$ARM_SECONDARY") echo 1 ;;
  *) echo 0 ;;
  esac
}

seen_arms=""
for row in "${SCENARIOS[@]}"; do
  IFS='|' read -r dir arm id expect <<<"$row"
  [ -z "$arm" ] && continue
  case " $seen_arms " in *" $arm "*) continue ;; esac
  seen_arms="$seen_arms $arm"

  if [ -n "$want" ]; then
    arm_selected=0
    for row3 in "${SCENARIOS[@]}"; do
      IFS='|' read -r dir3 arm3 _id3 _e3 <<<"$row3"
      [ "$arm3" = "$arm" ] && [ "$dir3" = "$want" ] && arm_selected=1
    done
    [ "$arm_selected" = 1 ] || continue
  fi
  echo "# arm: $arm"
  ARM_CURRENT=$arm
  kubectl apply -k "$BASE" >/dev/null 2>&1
  wait_for_arm "$(arm_marker "$arm")" 0 || true
  kubectl apply -k "$arm" >/dev/null 2>&1
  wait_for_server || fail=1
  if ! wait_for_arm "$(arm_marker "$arm")" "$(arm_want "$arm")"; then
    fail=1
    continue
  fi
  for row2 in "${SCENARIOS[@]}"; do
    IFS='|' read -r dir2 arm2 id2 expect2 <<<"$row2"
    [ "$arm2" = "$arm" ] || continue
    [ -n "$want" ] && [ "$dir2" != "$want" ] && continue
    run_scenario "$dir2" "faultlab-$dir2" "$id2" "$expect2" || fail=1
  done

  # Revert and WAIT: the next arm's scenarios would otherwise run against this one.
  #
  kubectl apply -k "$BASE" >/dev/null 2>&1
  wait_for_server || fail=1
  wait_for_arm "$(arm_marker "$arm")" 0 || fail=1
done

if [ -z "$want" ] || [ "$want" = "temporal-per-namespace-worker-retrier-decay" ]; then
  echo "# host-checked scenario: temporal-per-namespace-worker-retrier-decay (no verdict Job; the observable is a server log line)"
  if bash scripts/verify-per-namespace-worker-retrier-decay.sh 2>&1 | grep -q "FINDING per-namespace-worker-retrier-decay reproduced=true"; then
    printf '  ok   %-8s %s\n' "per-namespace-worker-retrier-decay" "FINDING per-namespace-worker-retrier-decay reproduced=true (cadence read from the server log)"
  else
    printf '  FAIL %-8s %s\n' "per-namespace-worker-retrier-decay" "the cadence check did not reproduce"
    fail=1
  fi
fi


if [ $fail -ne 0 ]; then
  echo "FAILED: at least one scenario produced no verdict line"
  exit 1
fi
echo "every selected scenario produced its FINDING line"
