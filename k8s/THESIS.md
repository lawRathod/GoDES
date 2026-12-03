# Kubernetes experiments in the thesis

The thesis's cluster cells are reality checks, not replays: there is no seed and no fingerprint, so
a cell reports `n` repetitions, never a deterministic digest. This page is the map from each thesis
cluster claim to the scenario that runs it. The bench side is [`../EXPERIMENTS.md`](../EXPERIMENTS.md).

The lab contract, conventions and teardown rules are in [`README.md`](README.md). Every scenario is
applied with `kubectl apply -k <dir>` (or `make <name>` from `k8s/`) and every cell is a **fresh
apply**; a repetition after a previous run needs the Job or namespace deleted first.

## Index

| thesis | scenario | evidence class | thesis numbers |
|---|---|---|---|
| ch. 7 Temporal, Table `tab:TemporalDownstreamVenues` | `scenarios/temporal-zombie` | realistic | timeout loop 0.077 of λ; congestion backlog 103→153; kill switch recovers |
| ch. 9 §ff-sts (schedule-to-start deletion) | `scenarios/temporal-deadline-collapse` | realistic | D=5 s 11.4 % lost; D=15 s 18.9 %; 5× slots 0 % |
| ch. 6 §6.2 etcd, world K | `scenarios/etcd-registry-story` | realistic | 93 w/s, 20 000-write burst, 31 min, λ* 62/s, queue 45 000 |
| ch. 7 etcd, C3 (3 members) | `scenarios/etcd-c3` | realistic | 18 w/s, 600-write burst, 300 s; 5 alarm rises; 1 276 accepted |
| ch. raft, Table `tab:RaftVenues` | `scenarios/raft-lease-boundary` | realistic | 250 ms 3/5 full; 260 ms mixed; 516 ms one-way 5/5 no service |
| ch. 9 §ff-tasqueue | `scenarios/tasqueue-unknown-task` | realistic | 6 submitted, 5 terminal, 1 vanished, status `queued` |
| ch. 9 Tasqueue retry overlap (load amplification) | `scenarios/tasqueue-retry-overlap` | realistic | 4 concurrent executions of one job, 0 completions |

Not a thesis cell but the same instrument: `scenarios/raft-replayed-timeoutnow` (a replayed
`TimeoutNow`) and `systems/etcd`'s `demo.sh` (the two quota findings end to end). They are kept
because they exercise the same systems.

## Common prerequisites

From the repo root, `make setup-cluster` does the non-optional parts of this list against the
current kubectl context: the namespace conventions, the `temporal` and `tasqueue` systems, the
worktree images below, and the waits that make them ready. `make setup-cluster OBS=1` also applies
the observability stack. It leaves a `godes-setup` ConfigMap in `faultlab-observability`; that is
the marker `go tool godes repro` checks before running a cluster cell. Without it, those cells are
skipped with a hint to run `make setup-cluster`. The etcd-c3, registry-story and raft cells declare
their own members under `scenarios/`; the arrival-law cells apply `systems/etcd` themselves and
reset it per run.

```sh
cd k8s
make up                 # the namespace/label conventions
make list               # what is applyable, derived from the tree
make obs                # optional: Prometheus + Grafana + kube-state-metrics
```

A scenario is a client of a **system**. Apply the system first, and do not delete it between cells
unless the cell needs a reset:

```sh
make temporal           # systems/temporal (prod images)
make raft               # systems/raft (Consul 1.20.2)
```

Images for `raft`, `tasqueue` and `temporal-zombie` are built from this worktree because the library
under test is the one this repository pins. Each build script bumps an ordinal tag; a reused
`:dev`/`:latest` has been measured serving the old binary (contract item 8).

## Temporal — downstream states

See [`scenarios/temporal-zombie/README.md`](scenarios/temporal-zombie/README.md). One cell:

```sh
cd k8s
kubectl apply -k systems/temporal
kubectl apply -k scenarios/temporal-zombie
cd scenarios/temporal-zombie
./cell.sh C-S1-r1 5 TASK_QUEUE=c-s1-r1 RUN_S=400 RATE_PER_SEC=1.00 ACTIVITY_SLOTS=16 \
  STC_MS=10400 DOWNSTREAM_URL=http://downstream-base:8080 VARIANT=zombie DRAIN_S=60 \
  TRIGGER_AT_S=30 TRIGGER_S=15
```

The matrix (C-S1/C-S1-ctl/C-S2/C-S2-ctl/S2b/C-K) and the expected numbers are in that README.
`cell.sh` is the existing per-cell entry point.

## Temporal — schedule-to-start deletion

See [`scenarios/temporal-deadline-collapse/README.md`](scenarios/temporal-deadline-collapse/README.md).

```sh
cd k8s
make temporal
cd scenarios/temporal-deadline-collapse
./build.sh
./sweep.sh 1000 15          # S2S_MS=1000, OUTAGE_S=15 (seconds); one cell per apply
./sweep.sh                  # the matrix
```

The cell is the ConfigMap literals in `kustomization.yaml` (`S2S_MS`, `OUTAGE_AT_S`, `OUTAGE_S`,
`ACTIVITY_SLOTS`, `RATE_PER_SEC`). `sweep.sh` deletes the Job first because a Job's pod template is
immutable. The thesis's cluster numbers: 0 % loss with no outage, 11.4 % at D=5 s, 18.9 % at
D=15 s, 0 % with five times the slots. The bench's D=15/S=1 cell is 45.2 %, so the cluster is
direction-only there.

## etcd — the registry story (world K)

See [`scenarios/etcd-registry-story/README.md`](scenarios/etcd-registry-story/README.md).
The figure behind the 31-minute run is `out/thesis/etcd/story/etcd-story.tex`; its data are
`out/thesis/etcd/story/story-1-93w-20000b.csv` and `control-1-93w-0b.csv` (x axis ends at
1 860 s). The bounded-queue arm (cell `world-k-r93-queue3000-burst`) is the same 93 writes/s and
20 000-write burst with `-queue-cap 3000`; its two runs are in
`out/thesis/etcd/rerun-3.7.2/story-driver.log`.

```sh
cd k8s
kubectl apply -k scenarios/etcd-registry-story
kubectl kustomize scenarios/etcd-registry-story \
  | sed 's#--auto-compaction-retention=RETENTION#--auto-compaction-retention=5s#' \
  | kubectl apply -f -
kubectl -n etcd-story port-forward svc/etcd 23791:2379 &
go run ./spotlight/etcd/cmd/storyclient -endpoints http://127.0.0.1:23791 \
  -keys 6600 -value 4096 -rate 93 -horizon 32m \
  -burst-at 30s -burst-writes 20000 -burst-window 30s \
  -workers 64 -retry 250ms -queue-cap 0 -label story -out out/etcd/story/story.csv
```

Control: `-burst-writes 0` on a fresh member (the volume is `emptyDir`; delete the pod to reset).
The `etcd-defrag` CronJob runs every minute and must keep `--etcd-storage-quota-bytes=67108864`
in step with the member's quota or its rule silently never fires. `systems/etcd/demo.sh` is a
smaller, separate two-finding demo (8 MiB), useful as a smoke test.

## etcd — the three-member cycle (C3)

See [`scenarios/etcd-c3/README.md`](scenarios/etcd-c3/README.md).

```sh
cd k8s
kubectl apply -k scenarios/etcd-c3
kubectl -n faultlab-etcd-c3 wait --for=condition=ready pod/etcd-0 pod/etcd-1 pod/etcd-2 --timeout=240s
```

Three members, 2.2 MB quota, 200 keys of 4 KiB, 200 ms compaction, `etcd-defrag` every
minute. Load: 18 writes/s, 600-write burst over 2 s at 30 s, queue cap 4 096, 300 s. Measured:
**1 276 accepted, 8 340 refused, 620 dropped, queue 4 096, alarm duty 0.887, 5 alarm rises**.
Control: **5 400 accepted, 0 refused, alarm 0/299 s**.

The C3 bench at a **60 s** poll gives 1 212 accepted and duty 0.899, so the cluster reproduces
the bench's 60 s cell within 1.2 pp. The thesis's C3 row uses a **10 s** poll (duty 0.831, 14
episodes), which a Kubernetes CronJob cannot schedule; those numbers are bench-only.

## raft — the leader-lease boundary

See [`scenarios/raft-lease-boundary/README.md`](scenarios/raft-lease-boundary/README.md).

```sh
cd k8s
kubectl apply -k scenarios/raft-lease-boundary
kubectl -n faultlab-raft-lease-boundary rollout status sts/raft-node --timeout=290s
for p in raft-node-0 raft-node-1 raft-node-2; do
  kubectl -n faultlab-raft-lease-boundary exec "$p" -- \
    wget -qO- --post-data=1 http://127.0.0.1:2112/delay?ms=260 >/dev/null
done
kubectl -n faultlab-raft-lease-boundary exec raft-node-0 -- faultlab-raftnode -mode=load \
  -load-nodes=raft-node-0.raft-node:2112,raft-node-1.raft-node:2112,raft-node-2.raft-node:2112 \
  -load-every=200ms -load-dur=8s
```

Expected `LOAD` at 260 ms: `offered=15 ok=15 changes=0` (the class crossing); at 516 ms one-way:
`ok=0`; at 250 ms: full service in 3 of 5 repetitions. Lease-25 cells change the StatefulSet args
to `-hb=50 -el=250 -lease=25` and use 12/14/16 ms.

## Tasqueue — two further findings

See [`scenarios/tasqueue-unknown-task/README.md`](scenarios/tasqueue-unknown-task/README.md) and
[`scenarios/tasqueue-retry-overlap/README.md`](scenarios/tasqueue-retry-overlap/README.md).

```sh
cd k8s
make tasqueue                                   # systems/tasqueue (Redis + worker)
./scripts/tasqueue-unknown-task.sh              # build if needed, apply, print verdict, tear down
./scripts/tasqueue-retry-overlap.sh             # the overlap arm
```

The scripts are thin wrappers over `kubectl apply -k` + wait + logs; the READMEs give the by-hand
commands for both. Expected: `submitted=6 terminal=5 pending=0 vanished=1` and
`max_inflight_per_job=4 attempts_this_run=80 success=0`.

## What is not in the repository

| thesis claim | cluster status |
|---|---|
| Temporal knee cap (world N, 14 slots) | not run on the cluster; bench only (672/672 parity) |
| Temporal timeout loop / congestion controls beyond the cells above | `scenarios/temporal-zombie` has the cells; the thesis's 35-cell campaign also used a first-round matrix |
| etcd world L on the cluster | bench and cluster numbers exist in the case-study register; the scenarios in this tree are world K and C3 |
| raft 1 000 ms lease | not run on the cluster |
| Tasqueue panic | process-local; no cluster leg |

A cluster cell with no scenario above is catalogued as **not reproducible from this tree** rather
than given a command that would invent a different world.
