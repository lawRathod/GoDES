#!/usr/bin/env bash
set -uo pipefail
NS=etcd
POD=etcd-0
QUOTA=${QUOTA:-8388608}  # overrides --quota-backend-bytes in etcd.yaml when set
VAL=4096               # value size, bytes
HERE=$(cd "$(dirname "$0")" && pwd)

case "${1:-}" in
  --clean)    kubectl delete ns "$NS" --wait=true; exit 0 ;;
  --keep)     KEEP=1; RESET=1 ;;
  --no-reset) KEEP=1; RESET=0 ;;
  *)          KEEP=0; RESET=1 ;;
esac

# errc: run a command in the pod and COMBINE stderr so a failure is visible in the output line.
ec() { kubectl -n "$NS" exec "$POD" -- "$@" 2>&1; }

txn_puts() {
  local n=$1 prefix=$2 bytes=$3 v script
  v=$(printf '%*s' "$bytes" '' | tr ' ' 'v')
  script=$(awk -v n="$n" -v p="$prefix" -v val="$v" 'BEGIN{
    print "value(\"__batch_sentinel\") != \"zzz\""; print ""
    for (i = 1; i <= n; i++) printf "put %s%04d %s\n", p, i, val
    print ""; print ""
  }')
  { printf '%s\n\n\n' "$script"; } | kubectl -n "$NS" exec -i "$POD" -- /usr/local/bin/etcdctl \
    --endpoints=http://127.0.0.1:2379 txn
}

# one key the batch comparison can point at
ensure_sentinel() {
  ec /usr/local/bin/etcdctl --endpoints=http://127.0.0.1:2379 put __batch_sentinel keep >/dev/null 2>&1 || true
}

# dbSize / dbSizeInUse from the node's own status (identical to the two Prometheus gauges; the demo
# prints the metric names so a dashboard can be pointed at them too).
status_json() { ec /usr/local/bin/etcdctl --endpoints=http://127.0.0.1:2379 endpoint status -w json; }
gauge() {
  local j d u
  j=$(status_json)
  d=$(printf '%s' "$j" | grep -o '"dbSize":[0-9]*' | head -1 | cut -d: -f2)
  u=$(printf '%s' "$j" | grep -o '"dbSizeInUse":[0-9]*' | head -1 | cut -d: -f2)
  awk -v d="${d:-0}" -v u="${u:-0}" -v q="$QUOTA" \
      'BEGIN{printf "dbSize=%d (%.1f%% of quota)  dbSizeInUse=%d (%.1f%% of quota)\n", d, 100*d/q, u, 100*u/q}'
}
alarms() { ec /usr/local/bin/etcdctl --endpoints=http://127.0.0.1:2379 alarm list | sed 's/^/   alarm: /'; }
put() { ec /usr/local/bin/etcdctl --endpoints=http://127.0.0.1:2379 put "$1" "${2:-v}" | head -1; }

probe() {
  local v out
  v=$(printf '%*s' "$VAL" '' | tr ' ' 'v')
  out=$(ec /usr/local/bin/etcdctl --endpoints=http://127.0.0.1:2379 put "$1" "$v")
  if err=$(printf '%s' "$out" | grep -o 'etcdserver: [a-z: ]*' | tail -1) && [ -n "$err" ]; then
    printf '%s\n' "$err"
  elif printf '%s' "$out" | grep -q '^OK'; then
    printf 'accepted\n'
  else
    printf '%s\n' "$(printf '%s' "$out" | head -1)"
  fi
}

if [ "$RESET" = "1" ]; then
  echo "== reset: deleting namespace $NS (the emptyDir goes with it), then applying $HERE fresh"
  kubectl delete ns "$NS" --ignore-not-found --wait=true >/dev/null
  # Rendered with kustomize so the ONE override (the quota) is a visible line rather than an edit in place.
  kubectl kustomize "$HERE" | sed "s#--quota-backend-bytes=[0-9]*#--quota-backend-bytes=$QUOTA#" | kubectl apply -f - >/dev/null
else
  echo "== --no-reset: using what is already deployed in $NS"
fi
echo "   quota=$QUOTA value_bytes=$VAL"
kubectl -n "$NS" wait --for=condition=ready pod/"$POD" --timeout=240s >/dev/null || {
  echo "etcd did not become ready:"; kubectl -n "$NS" describe pod "$POD" | tail -20; exit 1; }

ensure_sentinel

echo
echo "== step 0 — baseline"
ec /usr/local/bin/etcdctl --endpoints=http://127.0.0.1:2379 endpoint status -w table
echo "   $(gauge)"

echo
echo "== step 1 — churn: 1000 writes over 25 keys; the FILE grows, the live data does not"
ec /usr/local/bin/etcdctl --endpoints=http://127.0.0.1:2379 del --prefix k >/dev/null
for round in $(seq 1 40); do
  txn_puts 25 k "$VAL" >/dev/null || { echo "   batch $round failed"; break; }
done
echo "   1000 writes issued (40 batches of 25); live data is 25 keys x $VAL B = $((25*VAL)) B"
echo "   $(gauge)"

echo
echo "== step 2 — fill past the quota: writes start failing"
cur() { status_json | grep -o '"dbSize":[0-9]*' | head -1 | cut -d: -f2; }
while [ "$(cur)" -lt $((QUOTA * 6 / 10)) ]; do
  txn_puts 100 f$round 4096 >/dev/null 2>&1 || break
  round=$((round+1)); [ "$round" -gt 200 ] && break
done
echo "   bulk fill to ~60% of quota: $(gauge)"
single=0
for round in $(seq 1 600); do
  if out=$(txn_puts 1 g$round 4096 2>&1); then single=$((single+1)); else
    echo "   refused at single write $single, $(printf '%s' "$out" | grep -o 'etcdserver: [a-z: ]*' | tail -1)"
    break; fi
done
echo "   $(gauge)"
alarms

echo "== step 3 — compact: history goes, the FILE does not (finding 1)"
rev=$(status_json | grep -o '"revision":[0-9]*' | tail -1 | cut -d: -f2)
ec /usr/local/bin/etcdctl --endpoints=http://127.0.0.1:2379 compact "${rev:-1}" || true
sleep 2
echo "   after compact: $(gauge)"

echo
echo "== step 4 — disarm, then try a write: refused while in-use is far under the quota (finding 1)"
ec /usr/local/bin/etcdctl --endpoints=http://127.0.0.1:2379 alarm disarm >/dev/null 2>&1 || true
sleep 1
echo "   $(gauge)"
echo "   probe write ($VAL B, same as the fill): $(probe after-disarm)"

echo
echo "== step 5 — defrag, then disarm: the order that actually recovers (finding 2)"
ec /usr/local/bin/etcdctl --endpoints=http://127.0.0.1:2379 defrag | tail -1
echo "   after defrag: $(gauge)"
alarms
ec /usr/local/bin/etcdctl --endpoints=http://127.0.0.1:2379 alarm disarm >/dev/null 2>&1 || true
echo "   probe write ($VAL B, same as the fill): $(probe after-defrag)"
echo "   final: $(gauge)"

echo
echo "== step 6 — reproduce the ordering trap on purpose (fresh namespace, or rerun the fill):"
echo "   fill past the quota again, then: alarm disarm  ->  write  ->  alarm list"
echo "   the write re-raises NOSPACE because the FILE is still over quota, so a second disarm is needed."

echo
echo "metric names for dashboards:"
echo "   alert on  etcd_mvcc_db_total_size_in_bytes          (allocation; what the quota compares)"
echo "   context   etcd_mvcc_db_total_size_in_use_in_bytes   (live data; NOT what the quota compares)"
echo
if [ "$KEEP" = "1" ]; then
  echo "left running. Metrics: kubectl -n $NS port-forward svc/etcd 2381:2381"
  echo "rerun against this member with: $0 --no-reset"
else
  echo "== cleanup: kubectl delete ns $NS"
  kubectl delete ns "$NS" --wait=false >/dev/null
  echo "   (the next run applies fresh; nothing is left behind)"
fi
