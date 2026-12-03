# temporal-zombie — the cluster leg of the downstream case study

**Evidence class:** `realistic`. The trigger is a downstream service that slows by 3× for 15 s; a
slow dependency is an ordinary event. The only thing unusual is that it is shaped so its latency
follows the bench's model.

**System under test:** `k8s/systems/temporal` (production images `temporalio/server:1.32.1`,
`postgres:16.4`). This scenario supplies the downstream service and the driver. It is the cluster
counterpart of `spotlight/temporal`'s `TestBenchZombie` (ch. 7 §Temporal, Table
`tab:TemporalDownstreamVenues`).

## What is claimed

An activity that ignores its cancelled context keeps its worker slot after the server timed the
attempt out. Sixteen such attempts fill the worker, the downstream service is above its knee, and
the state survives the slowdown:

| cell | rate | StC | world | expected |
|---|---|---|---|---|
| `C-S1` | 1.00/s | 10 400 ms | base (`L0=8000`, `c=14`, growth 3) | timeout loop: served ≈ 0.077 of λ, stuck |
| `C-S1-ctl` | 1.00/s | 10 400 ms | base, no trigger | served 1.000 |
| `C-S2` | 1.68/s | 20 800 ms | N (`L0=7000`) | congestion: backlog grows, busy ≥ 15.7/16 |
| `C-S2-ctl` | 1.68/s | 20 800 ms | N, no trigger | backlog 0 |
| `S2b` | 1.84/s | 20 800 ms | N | congestion, the thesis's quoted rate |
| `C-K` | 1.68/s | 20 800 ms | N, service repaired at 120 s | recovers; 673/673 starts accepted |

## Images

The Dockerfile packages **host-built** binaries (the repository's Go is a patched toolchain, so a
`golang:` builder would compile different code than the bench):

```sh
cd /path/to/godes
CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -trimpath \
  -o k8s/scenarios/temporal-zombie/faultlab-temporal-downstream ./cmd/faultlab-temporal-downstream
CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -trimpath \
  -o k8s/scenarios/temporal-zombie/faultlab-temporal-zombie ./cmd/faultlab-temporal-zombie
docker build -t faultlab-temporal-zombie:5 k8s/scenarios/temporal-zombie
```

The tag is the one in `kustomization.yaml` and in `cell.sh`. A rebuilt `:latest` is not evidence:
containerd keeps the old image under a reused tag (measured; see `k8s/README.md` item 8).

## Run one cell

```sh
# the system, once
cd k8s
kubectl apply -k systems/temporal
kubectl -n temporal rollout status deploy/temporal-frontend --timeout=300s

# the scenario: namespace + both downstream deployments
kubectl apply -k scenarios/temporal-zombie
kubectl -n faultlab-temporal-zombie rollout status deploy/downstream-n --timeout=120s

# one armed cell (the trigger is TRIGGER_AT_S=30 TRIGGER_S=15)
cd scenarios/temporal-zombie
./cell.sh C-S1-r1 5 \
  TASK_QUEUE=c-s1-r1 RUN_S=400 RATE_PER_SEC=1.00 ACTIVITY_SLOTS=16 \
  STC_MS=10400 DOWNSTREAM_URL=http://downstream-base:8080 VARIANT=zombie DRAIN_S=60 \
  TRIGGER_AT_S=30 TRIGGER_S=15
```

The control is the same command without `TRIGGER_AT_S`/`TRIGGER_S`. The driver prints one
`ZOMBIE_RESULT` line (offered, accepted, discarded, attempts, retries, busy/in-flight, backlog) and
a `SERIES` line per second. `cell.sh` prints the result lines and leaves the Job in place; delete
it with `kubectl -n faultlab-temporal-zombie delete job driver-<name>`.

## Reading the result

| field in `ZOMBIE_RESULT` | meaning |
|---|---|
| `offered` | requests offered by the driver |
| `accepted` | activity completions the server accepted (goodput) |
| `discarded` | attempts that returned after their deadline; the server threw them away |
| `attempts` / `retries` | executions and retries at the downstream |
| `busy_slots` / `inflight` | worker slots and downstream requests in flight at the sample |
| `backlog` | offered − accepted |

The cluster has no seed and no fingerprint: a cell is a repetition (`n = 3` in the thesis), never a
deterministic replay. The bench's exact numbers are in
[`../../../EXPERIMENTS.md`](../../../EXPERIMENTS.md) §1.

## Teardown

```sh
kubectl delete namespace faultlab-temporal-zombie
kubectl delete namespace temporal          # the system; Postgres data goes with it
```
