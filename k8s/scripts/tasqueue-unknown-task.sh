#!/usr/bin/env bash
set -uo pipefail
HERE=$(cd "$(dirname "$0")" && pwd)
K8S=$(cd "$HERE/.." && pwd)
SYS=systems/tasqueue
SCN=scenarios/tasqueue-unknown-task
NS_SYS=tasqueue
NS_SCN=faultlab-tasqueue-unknown-task
JOB=tasqueue-unknown-task-driver

KEEP=0
BUILD=1
case "${1:-}" in
  --clean)
    kubectl delete ns "$NS_SCN" "$NS_SYS" --wait=true
    exit 0 ;;
  --keep)     KEEP=1 ;;
  --no-build) BUILD=0 ;;
  "")         ;;
  *) echo "unknown flag: $1" >&2; exit 2 ;;
esac

say() { printf '\n== %s\n' "$*"; }

say "context: $(kubectl config current-context)"

if "$K8S/$SYS/build.sh" --check >/dev/null 2>&1; then
  say "image present: $("$K8S/$SYS/build.sh" --check)"
elif [ "$BUILD" = 1 ]; then
  say "image for the manifests' tag missing: building from this worktree"
  "$K8S/$SYS/build.sh" || { echo "build failed" >&2; exit 1; }
else
  "$K8S/$SYS/build.sh" --check >&2 || true
  echo "and --no-build was given" >&2
  exit 1
fi

# 2. system
say "applying the system ($NS_SYS)"
kubectl apply -k "$K8S/$SYS" >/dev/null || exit 1
kubectl -n "$NS_SYS" rollout status deploy/redis --timeout=120s || exit 1
kubectl -n "$NS_SYS" rollout status deploy/tasqueue-worker --timeout=120s || exit 1

# 3. reset the shared state the counts are computed over
say "flushing redis (the counts must belong to this attempt)"
REDIS_POD=$(kubectl -n "$NS_SYS" get pod -l app.kubernetes.io/name=redis -o jsonpath='{.items[0].metadata.name}')
kubectl -n "$NS_SYS" exec "$REDIS_POD" -- redis-cli FLUSHALL >/dev/null || exit 1

# 4. scenario
say "applying the scenario ($NS_SCN)"
kubectl delete job -n "$NS_SCN" "$JOB" --ignore-not-found >/dev/null 2>&1
kubectl apply -k "$K8S/$SCN" >/dev/null || exit 1

# 5. the verdict
say "waiting for the driver (it asserts: non-zero exit means the finding did NOT reproduce)"
if ! kubectl -n "$NS_SCN" wait --for=condition=complete "job/$JOB" --timeout=180s >/dev/null 2>&1; then
  echo "-- driver did not complete; its log follows --" >&2
  kubectl -n "$NS_SCN" logs "job/$JOB" >&2 || true
  kubectl -n "$NS_SCN" get pod -l "job-name=$JOB" >&2 || true
  exit 1
fi
VERDICT=$(kubectl -n "$NS_SCN" logs "job/$JOB")
printf '%s\n' "$VERDICT"

say "the worker's only trace of it (the library logs, and nothing else reports)"
kubectl -n "$NS_SYS" logs deploy/tasqueue-worker --tail=200 | grep -E 'handler not found|level=ERROR' || \
  echo "(no error line in the last 200 lines: the worker may have rotated it away)"

# 6. the dashboard's view of the same gap
say "observer /metrics (what the dashboard plots)"
OBS_POD=$(kubectl -n "$NS_SCN" get pod -l app.kubernetes.io/name=tasqueue-observer -o jsonpath='{.items[0].metadata.name}' 2>/dev/null)
if [ -n "${OBS_POD:-}" ]; then
  kubectl -n "$NS_SCN" exec "$OBS_POD" -- wget -qO- http://127.0.0.1:2112/metrics | grep -v '^#' || true
else
  echo "(observer pod not ready yet: give it a moment and re-read)"
fi

say "dashboard: Grafana -> 'tasqueue — the unregistered-task drop' (uid tasqueue-unknown-task)"
echo "   make tunnel    # then http://localhost:3000"

if [ "$KEEP" = 1 ]; then
  say "keeping the scenario up (--keep): the observer keeps feeding the dashboard. Clean with: $0 --clean"
else
  # Lab contract item 6: one scenario at a time, torn down after. The SYSTEM stays (it is not a scenario) so
  # the next attempt starts against the same worker; --clean removes it too.
  say "tearing the scenario namespace down (contract item 6); the system stays. Use --keep to keep it fed"
  kubectl delete ns "$NS_SCN" --wait=false >/dev/null 2>&1 || true
fi
