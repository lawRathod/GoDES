# Thesis experiments in `spotlight/` — start here

The thesis's case studies and further findings are bench arms, not separate tools. This page is the
map from a thesis claim to the arm that measures it. The full command catalogue, with one command
per cell and the expected number, is [`../EXPERIMENTS.md`](../EXPERIMENTS.md); the re-run results are
[`../REPRODUCTION-REPORT.md`](../REPRODUCTION-REPORT.md).

> **Run one Temporal cell at a time, in a cgroup.** A Temporal cell can exceed 2 GB; three in
> parallel have restarted this WSL VM. The exact `systemd-run --user --scope -p MemoryMax=3G`
> command is in `EXPERIMENTS.md` "Run one cell at a time".

## Temporal

| thesis | arm | test | pin |
|---|---|---|---|
| downstream timeout loop / congestion | `spotlight/temporal` | `TestBenchZombie` | `TEMPORAL_PINS=workload=downstream,...` |
| schedule-to-start deletion | `spotlight/temporal` | `TestBenchDeadlineCollapse` | `TEMPORAL_PINS=workload=charge,...,restart=...,s2s_ms=...` |
| impatient caller (evaluation) | `spotlight/temporal` | `TestBenchImpatientCaller` | `TEMPORAL_PINS=...,caller_timeout_ms=...`, `TEMPORAL_R5_EXPECT=...` |
| heartbeat bystander | `spotlight/temporal` | `TestBenchBystander` | `GODES_EXPERIMENT=bystander`, `TEMPORAL_RUN_MS=16000`, `TEMPORAL_DRAIN_MS=60000` |

One armed downstream cell:

```sh
TEMPORAL_RUN_MS=195000 TEMPORAL_DRAIN_MS=5000 \
TEMPORAL_PINS="workload=downstream,every_ms=833,act_conc=16,stc_ms=10400,ds_c=14,ds_l0_ms=8000,ds_slow_at_ms=30000,ds_slow_ms=15000" \
  go tool godes bench temporal -seed 1 -record out/thesis/temporal/latch-z060 \
  -- -run '^TestBenchZombie$' -timeout 10m
```

The thesis load table (load → `every_ms`) and every world (W1–W4, A, B, N) are in
`EXPERIMENTS.md` §1. The case-study register with the derived condition and the pre-registered
worlds is `docs/case-studies/temporal.md`.

## etcd

| thesis | arm | test | pins |
|---|---|---|---|
| cost per write, plateau, t_latch | `spotlight/etcd` | `TestChurn` (`GODES_EXPERIMENT=churn`) | `pins/thesis-churn-g.pins` + `quota_bytes`, `every_ms`, `arrival` |
| latch and renewed refusal | `spotlight/etcd` | `TestLifecycle` (`GODES_EXPERIMENT=lifecycle-bench`) | `pins/thesis-lifecycle-l-2mib.pins` |
| exit order / gauges | `spotlight/etcd` | `TestQuota`, `TestMetrics` | `order`, `quota_bytes`, `keys`, `value_bytes`, `over` |
| the cycle | `spotlight/etcd` | `TestMetastable` (`GODES_EXPERIMENT=metastable-bench`) | `pins/metastable-l13.pins` + `rate`, `burst_writes`, `horizon_ms` |
| duty under automated recovery | `spotlight/etcd` | `TestMetastable` | `pins/thesis-duty.pins` + `rate` |
| three members | `spotlight/etcd` | `TestMetastableCluster` (`GODES_EXPERIMENT=metastable-cluster`) | `pins/thesis-c3.pins` + `rate`, `burst_writes` |



## raft

| thesis | arm | test | env |
|---|---|---|---|
| boundary at default timings | `spotlight/raft` | `TestLeaseBoundary` | `LB_LEASE=500 LB_HB=1000 LB_EL=1000 LB_DELAY=256 LB_CELL=...` |
| boundary at other leases | same | same | `LB_LEASE=25|75`, matching `LB_HB/LB_EL` |
| tipping grid / heartbeat / direction | same | same | `LB_DELAY`, `LB_HB`, `LB_DIR`, `LB_PEER_DELAY` |
| recovery after the heal | same | same | `LB_HEAL_MS`, `LB_PEER_DELAY=100`, `LB_RETRY` |

Every delay cell **also** needs the profile override, because the current `slowlink` profile
delays only one write in five:

```sh
DSTDOSE=0.512 DSTRATE=1000 DSTANCHOR=drive DSTWINDOW=1,0 \
LB_CELL=DEF-d256 LB_DELAY=256 LB_HB=1000 LB_EL=1000 LB_CM=10 LB_LEASE=500 LB_NODES=3 LB_CMDS=50 \
  go tool godes bench raft -faults slowlink -seed 1 -budget 200s \
  -record out/thesis/raft/def-d256 -- -run '^TestLeaseBoundary$' -timeout 260s
```

`DSTDOSE = delay_ms / 500` and `DSTRATE=1000 DSTANCHOR=drive DSTWINDOW=1,0` make it a constant
delay on every write for the whole run. Without them the cell is a different fault.

## Tasqueue

| thesis | arm | test | pins |
|---|---|---|---|
| unroutable job is destroyed | `spotlight/tasqueue` | `TestBenchFinding` | `TQ_PINS=unroutable=1,timeout_ms=0,drain_ms=2000` |
| panic kills the process | `spotlight/tasqueue` | `TestHandlerPanicKillsTheProcess` | — (subprocess arm) |

The `unroutable_task_resolved` check is expected to fail; that red is the finding. The arm's
README (`spotlight/tasqueue/README.md`) lists all arms and the one-pin difference between each
pair.

## Adding a thesis cell

A thesis cell must be a `runner.Run` declaration (or a pinned arm built from one), never a new
shell driver:

1. Put the cell's world in the bench's config (a field, so it is pinnable) or in a `pins/*.pins`
   file when it is a named world.
2. Name the arm with `Exp` so the record path says which cell it was.
3. Put every number a table or figure needs in `Samples` with a unit; put the bench's own evidence
   in `Details`.
4. Run it through `go tool godes bench` with the tags, overlay and seed flags; a bare `go test` is not
   the same build.
