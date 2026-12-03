#!/usr/bin/env bash
# cell.sh <name> <tag> <k=v ...> — render one driver Job from the template, run it, print its log.
# The cell is the env: one apply is one cell (the same contract the deadline-collapse scenario uses).
set -euo pipefail
HERE=$(cd "$(dirname "$0")" && pwd)
raw=$1; shift
tag=$1; shift
# THE CELL's name is the prompt's (C-S2-ctl); the JOB's name must be an RFC 1123 subdomain, so it is lowercased.
name=$(printf '%s' "$raw" | tr 'A-Z' 'a-z')
NS=faultlab-temporal-zombie
JOB=$HERE/driver-$name.yaml
{
cat <<YAML
apiVersion: batch/v1
kind: Job
metadata:
  name: driver-$name
  namespace: $NS
spec:
  backoffLimit: 0
  activeDeadlineSeconds: 900
  template:
    spec:
      restartPolicy: Never
      terminationGracePeriodSeconds: 5
      containers:
        - name: driver
          image: faultlab-temporal-zombie:$tag
          imagePullPolicy: IfNotPresent
          command: ["/usr/local/bin/faultlab-temporal-zombie"]
          env:
            - {name: TEMPORAL_HOSTPORT, value: "temporal-frontend.temporal.svc.cluster.local:7233"}
YAML
for kv in "$@"; do
  k=${kv%%=*}; v=${kv#*=}
  echo "            - {name: $k, value: \"$v\"}"
done
cat <<YAML
          resources: {requests: {cpu: 250m, memory: 128Mi}, limits: {memory: 768Mi}}
YAML
} > "$JOB"
kubectl -n $NS delete job driver-$name --ignore-not-found >/dev/null
kubectl apply -f "$JOB" >/dev/null
echo "--- cell $name (tag :$tag) ---"
for i in $(seq 1 120); do
  if kubectl -n $NS logs job/driver-$name 2>/dev/null | grep -q ZOMBIE_RESULT; then break; fi
  bad=$(kubectl -n $NS get pod -l job-name=driver-$name -o jsonpath='{.items[0].status.phase}' 2>/dev/null || true)
  if [ "$bad" = "Failed" ]; then break; fi
  sleep 5
done
kubectl -n $NS logs job/driver-$name --tail=400 2>&1 | grep -E 'ZOMBIE_|SERIES' | tail -40
echo "--- job state: $(kubectl -n $NS get job driver-$name -o jsonpath='{.status.conditions[0].type}' 2>/dev/null) ---"
