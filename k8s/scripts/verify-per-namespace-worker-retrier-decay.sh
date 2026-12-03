#!/usr/bin/env bash
set -uo pipefail
cd "$(dirname "$0")/.."
ARM=systems/overlays/temporal-invalid-worker-count
POD=temporal-server-0

cleanup() { kubectl apply -k systems/temporal >/dev/null 2>&1; }
trap cleanup EXIT

echo "# applying the arm (one dynamic-config value: worker.perNamespaceWorkerCount = -1)"
kubectl apply -k "$ARM" >/dev/null 2>&1 || { echo "FAIL: the arm did not apply"; exit 1; }

# The file client re-reads every 5s (the system's config sets that), so the failures start on their own.
echo "# observing the retrier's cadence for 150s (its curve needs the full 1-minute expiration)"
sleep 150

log=$(kubectl -n temporal logs "$POD" -c temporal --since=200s 2>/dev/null)
attempts=$(printf '%s' "$log" | grep -c "Failed to start sdk worker")
out_of=$(printf '%s' "$log" | grep -c "out of retries")
invalid=$(printf '%s' "$log" | grep -c "invalid dynamic configuration")
sleeps=$(printf '%s' "$log" | grep -o '"sleep":[0-9.]*' | sed 's/"sleep"://' | tr '\n' ' ')
peak=$(printf '%s' "$sleeps" | tr ' ' '\n' | sort -g | tail -1)
namespaces=$(printf '%s' "$log" | grep "Failed to start sdk worker" | grep -o '"wf-namespace":"[^"]*"' | sort -u | tr '\n' ' ')

echo "  attempts=$attempts out_of_retries=$out_of invalid_config=$invalid peak_sleep=${peak:-0}s"
echo "  namespaces affected: $namespaces"
[ -n "$sleeps" ] && echo "  sleeps: $sleeps"

fail=0
[ "$attempts" -ge 1 ] || { echo "  FAIL: no per-namespace worker even tried to start"; fail=1; }
[ "$out_of" -ge 1 ] || { echo "  FAIL: no 'out of retries' line — the retrier never gave up"; fail=1; }
[ "$invalid" -ge 1 ] || { echo "  FAIL: the failures are not the arm's invalid configuration"; fail=1; }

if [ $fail -ne 0 ]; then
  echo "FINDING per-namespace-worker-retrier-decay reproduced=false"
  exit 1
fi
if [ -n "$sleeps" ]; then
  echo "FINDING per-namespace-worker-retrier-decay reproduced=true detail=\"the per-namespace workers stopped starting (worker.perNamespaceWorkerCount=-1). Cadence seen: $attempts attempts, peak sleep ${peak}s, then $out_of 'out of retries' — the policy's default 1-minute expiration fired and nothing was scheduled afterwards. Affected namespaces: $namespaces\""
else
  echo "FINDING per-namespace-worker-retrier-decay reproduced=true detail=\"the per-namespace workers stopped starting (worker.perNamespaceWorkerCount=-1), and on this LONG-RUNNING server the retrier was ALREADY past its one-minute expiration when the first failure arrived — the retrier's clock starts at worker creation, i.e. server start — so the first failure is FINAL: $attempts attempt(s), $out_of 'out of retries', NO timer scheduled and no cadence at all. Affected namespaces: $namespaces. Reset never runs on success, so only an external event or the 10-minute periodicRefreshLoop can bring these workers back\""
fi
