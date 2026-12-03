# Thesis experiment index

This is the index the reproduction appendix points at. Each section is one experiment of the
thesis: the claim, the cells and seeds behind it, the one command that runs them, and where the
recorded re-run lives. The commands are executed by `go tool godes repro <name>`; the full
per-cell catalogue, including every sweep rung, is [`EXPERIMENTS.md`](EXPERIMENTS.md). The
executable form of this index is `cmd/godes/repro_cells.json`, embedded in
`cmd/godes/repro.go`, and `go test ./cmd/godes` checks that every heading here has an entry,
that every cell in the manifest is named here, and that the names match the appendix.

Each manifest cell carries `Source` (the table, figure or prose statement it backs) and `Derived`
(true when the report states an aggregate but not the exact command). Exact worlds and per-cell
drains can be checked against the matching `record.json`; the records referenced here are copied under `out/thesis/`.

The latest re-run of every entry is in [`REPRODUCTION-REPORT.md`](REPRODUCTION-REPORT.md); the
records are under `out/thesis/`.

A run is fixed by four things: the release it was built from (`v0.1.0-thesis`), the runtime
overlay, the cell, and the seed. The overlay is generated from the installed Go with
`go tool godes overlay gen`; the seam is on by default with seed 42, and `DSTSEED=0` switches it
off.

```sh
go tool godes repro list                 # the experiments below
go tool godes repro list etcd-remedies   # one experiment's cells, seeds and cluster/skip marks
go tool godes repro temporal-loop        # every listed cell and seed
go tool godes repro temporal-loop -quick # first seed only, for a smoke run
go tool godes repro temporal-loop -dry-run
go tool godes repro etcd-remedies -cells 'drop-c1-*' -seeds 1 # selected cells only
```

A cell is one bench, one world and one seed. `repro` runs the armed cell and its control, then
reads each `record.json` and prints the outcome and check counts beside the thesis value. Records
go to `out/repro/<experiment>/<cell>/`; they never overwrite an earlier run.

## Index

| experiment | section | what it shows |
|---|---|---|
| [`temporal-loop`](#temporal-loop) | ch. 6, §6.1, §TemporalTimeoutLatch | where the timeout loop begins |
| [`temporal-congestion`](#temporal-congestion) | ch. 6, §6.1, §TemporalCongestion | congestion in world A |
| [`temporal-interventions`](#temporal-interventions) | ch. 6, §6.1, §TemporalInterventions | one term of the condition changed at a time |
| [`temporal-worlds`](#temporal-worlds) | ch. 6, §6.1, §TemporalDownstreamWorlds | W1 to W4 on both sides of the deadline |
| [`temporal-exponent`](#temporal-exponent) | ch. 6, §6.1, §TemporalMechanism | exponents 2, 3 and 4 |
| [`temporal-validation`](#temporal-validation) | ch. 6, §6.1, §TemporalOutOfSample | world N, the world A step, and the cluster |
| [`temporal-arrivals`](#temporal-arrivals) | ch. 6, §6.1, §TemporalArrival | exponential gaps |
| [`temporal-remedies`](#temporal-remedies) | ch. 6, §6.1, §TemporalRemedies | the remedies |
| [`etcd-first-refusal`](#etcd-first-refusal) | ch. 6, §6.2, §EtcdTlatch | the cost per write and the law of the first refusal |
| [`etcd-latch`](#etcd-latch) | ch. 6, §6.2, §EtcdLatch | the latch, the repair order and the renewed refusal |
| [`etcd-queue-capacity`](#etcd-queue-capacity) | ch. 6, §6.2, §EtcdLatch | the room a repair leaves and the queue that re-crosses it |
| [`etcd-cycle`](#etcd-cycle) | ch. 6, §6.2, §EtcdMeta | the cycle in world C1 |
| [`etcd-interventions`](#etcd-interventions) | ch. 6, §6.2, §EtcdInterventions | the halved and doubled poll interval |
| [`etcd-replication`](#etcd-replication) | ch. 6, §6.2, §EtcdCluster | three members, world C3 |
| [`etcd-cluster`](#etcd-cluster) | ch. 6, §6.2, §EtcdCluster | world K and the law on the cluster |
| [`etcd-c3-cluster`](#etcd-c3-cluster) | ch. 6, §6.2, §EtcdCluster | world C3 on the cluster at a 60 s repair interval |
| [`etcd-arrivals`](#etcd-arrivals) | ch. 6, §6.2, §EtcdArrival | exponential gaps and the burst table |
| [`etcd-remedies`](#etcd-remedies) | ch. 6, §6.2, §EtcdRemedies | the remedies |
| [`raft-lease`](#raft-lease) | ch. 6, §6.3, §ff-raft | the leader lease under delay |
| [`temporal-deletion`](#temporal-deletion) | ch. 6, §6.3, §ff-sts | work deleted by the schedule-to-start deadline |
| [`temporal-bystander`](#temporal-bystander) | ch. 6, §6.3, §ff-bystander | failure spreading to unrelated workflows |
| [`tasqueue-lost-job`](#tasqueue-lost-job) | ch. 6, §6.3, §ff-tasqueue | a job lost without a trace |
| [`temporal-no-trigger`](#temporal-no-trigger) | ch. 7, §syn-seed | runs that fell with no trigger |
| [`godes-determinism`](#godes-determinism) | ch. 7, §eval-determinism | the determinism tests |
| [`godes-cost`](#godes-cost) | ch. 7, §eval-cost | the cost of a run |

## Temporal

### temporal-loop

**Claim.** The timeout loop begins between load 0.25 and 0.28 and is certain at 0.33.

**Thesis.** Ignores cancellation: 0/9 at 0.20, 3/9 at 0.25, 8/9 at 0.28, 8/9 at 0.30, 9/9 at 0.33, 0.35, 0.45 and 0.60, and 12/12 at 0.70. Stops at deadline: 0/9 up to 0.35, 9/9 at 0.45, 0.60 and 0.70. Controls were healthy at the same loads. The 0.20, 0.33 and 0.70 entries are from the first campaign.

**Cells.** 40 reported cells: `ctrl-base020`, `ctrl-base025`, `ctrl-base028`, `ctrl-base030`, `ctrl-base033`, `ctrl-base035`, `ctrl-base045`, `ctrl-base060`, `ctrl-base061`, `ctrl-base070`, `latch-a020`, `latch-a025`, `latch-a028`, `latch-a030`, `latch-a033`, `latch-a035`, `latch-a045`, `latch-a060`, `latch-a070`, `latch-z020`, `latch-z025`, `latch-z028`, `latch-z030`, `latch-z033`, `latch-z035`, `latch-z045`, `latch-z060`, `latch-z070`, `trigger-t02-z061`, `trigger-t04-z061`, `trigger-t05-z061`, `trigger-t06-z061`, `trigger-t07-z061`, `trigger-t08-z061`, `trigger-t09-z061`, `trigger-t10-z061`, `trigger-t11-z061`, `trigger-t12-z061`, `trigger-t13-z061`, `trigger-t14-z061`

**Trigger-duration sweep.** At a load of 0.61 (`every_ms=820`), every slowdown from 4 s to 14 s
stuck the worker in 9 of 9 runs, and a 2 s slowdown did so in 1 of 9. The pre-registered boundary
of 10-14 s was wrong: it lies between 2 and 4 s. Cells `trigger-t02-z061` through
`trigger-t14-z061`, with the matched control `ctrl-base061`.

**Command.** `go tool godes repro temporal-loop`

**Detail.** [`EXPERIMENTS.md`](EXPERIMENTS.md) T-01 and T-07.

### temporal-congestion

**Claim.** World A congests rather than latching when the deadline is above `L(s)`.

**Thesis.** The backlog grows and goodput is 0.93–0.96 of control.

**Cells.** 6 reported cells: `world-a-armed`, `world-a-aware`, `world-a-control`, `world-a-l1277`, `world-a-l1313`, `world-a-l1354`

**Command.** `go tool godes repro temporal-congestion`

**Detail.** [`EXPERIMENTS.md`](EXPERIMENTS.md) T-02 and T-04.

### temporal-interventions

**Claim.** Each intervention is judged by whether the same world still latches.

**Thesis.** One attempt with a zombie downstream recovers at 0.46 but not 0.71; an aware one
recovers at both.

**Cells.** 9 reported cells: `one-attempt-aware-z046`, `one-attempt-aware-z061`, `one-attempt-aware-z071`, `one-attempt-zombie-z046`, `one-attempt-zombie-z061`, `one-attempt-zombie-z071`, `repair-z070`, `world-a-armed`, `world-b-cap`

**Command.** `go tool godes repro temporal-interventions`

**Detail.** [`EXPERIMENTS.md`](EXPERIMENTS.md) T-03.

### temporal-worlds

**Claim.** W1 and W2 do not latch; W3 and W4 do, all at load 0.60.

**Thesis.** W1/W2 healthy; W3/W4 latch.

**Cells.** 8 reported cells: `w1`, `w1-ctl`, `w2`, `w2-ctl`, `w3`, `w3-ctl`, `w4`, `w4-ctl`

**Command.** `go tool godes repro temporal-worlds`

**Detail.** [`EXPERIMENTS.md`](EXPERIMENTS.md) T-02.

### temporal-exponent

**Claim.** The downstream exponent 2, 3 or 4 does not move the loop.

**Thesis.** At load 0.61 all 9/9 are stuck; at 0.20 all recover.

**Cells.** 6 reported cells: `exp2-z020`, `exp2-z061`, `exp3-z020`, `exp3-z061`, `exp4-z020`, `exp4-z061`

**Command.** `go tool godes repro temporal-exponent`

**Detail.** [`EXPERIMENTS.md`](EXPERIMENTS.md) T-06.

### temporal-validation

**Claim.** World N returns to its control's state at the lower rate and keeps a growing backlog above it; the cluster repeats the bench.

**Thesis.** At 1.438/s world N returns to its control's state; at 1.613/s the backlog grows at the horizon; the saturated rate is within 0.7% of predicted mu_sat. World A step sweep: the backlog clears below mu_sat and not above; one miss at 1.313/s (2% below mu_sat) is still draining at 690 s. Cluster: N's latency matched (10.4 s with 15 others in flight in N, 11.9 s in base); the timeout loop at 1.00/s served 7.4% on the bench and 7.5-7.7% on the cluster (3 runs each); congestion in N at 1.68/s (12-17 unserved 60 s after the last arrival, 6 runs) and 1.84/s (98 unserved at 195 s, 164 at 400 s, 3 runs); repairing the downstream ended the state in 9 bench and 3 cluster runs.

**Cells.** 13 reported cells: `base-1000`, `cluster-base-1000`, `cluster-n-168`, `cluster-n-168-ctl`, `cluster-n-184`, `cluster-repair-168`, `world-a-l1277`, `world-a-l1313`, `world-a-l1354`, `world-n-1438`, `world-n-1438-ctl`, `world-n-1613`, `world-n-1613-ctl`

**Command.** `go tool godes repro temporal-validation`

**Detail.** [`EXPERIMENTS.md`](EXPERIMENTS.md) T-11.

### temporal-arrivals

**Claim.** The latch survives exponential gaps of the same mean.

**Thesis.** Armed 8/9, 9/9, 9/9 stuck at 0.35/0.45/0.60; controls 0/9, 2/9, 8/9.

**Cells.** 7 reported cells: `poisson-control-z035`, `poisson-control-z045`, `poisson-control-z060`, `poisson-n-1613`, `poisson-z035`, `poisson-z045`, `poisson-z060`

**Command.** `go tool godes repro temporal-arrivals`

**Detail.** [`EXPERIMENTS.md`](EXPERIMENTS.md) T-05.

### temporal-remedies

**Claim.** The remedies are judged one at a time against the base world.

**Thesis.** Deadline above L(s): the timeout loop is removed and congestion remains above mu_sat. Slots at the knee: both are removed; 1.75/s is served with 14 slots. One attempt: the loop is removed below 16/h_sat, congestion remains, and timed-out requests are lost. Activity stops at the deadline: the loop begins at 0.45 instead of 0.28 and congestion remains. Downstream repaired: both are removed. The congestion rows for one attempt and the repair rest on one run each; the others on at least nine.

**Cells.** 9 reported cells: `one-attempt-aware-z046`, `one-attempt-aware-z061`, `one-attempt-aware-z071`, `one-attempt-zombie-z046`, `one-attempt-zombie-z061`, `one-attempt-zombie-z071`, `repair-z070`, `world-a-armed`, `world-b-cap`

**Command.** `go tool godes repro temporal-remedies`

**Detail.** [`EXPERIMENTS.md`](EXPERIMENTS.md) T-08.

## etcd

### etcd-first-refusal

**Claim.** The cost per write and the empty-file size predict the first refusal.

**Thesis.** 384 B per write at 256 B values; 4 120 B at 2 KiB values measured (the record's db_size / 40 000 writes); 4 116 B is the fitted coefficient used by the appendix table; a 3.06 MB file holding 52 kB live.

**Cells.** 15 reported cells: `arrival-law-cluster-256mib`, `arrival-law-cluster-64mib`, `capacity-512k-v1024`, `capacity-512k-v256`, `capacity-512k-v4096`, `capacity-512k-v64`, `churn-g`, `churn-g-2kib`, `tlatch-q1048576`, `tlatch-q131072`, `tlatch-q2097152`, `tlatch-q24576`, `tlatch-q262144`, `tlatch-q524288`, `tlatch-q65536`

**Command.** `go tool godes repro etcd-first-refusal`

**Detail.** [`EXPERIMENTS.md`](EXPERIMENTS.md) E-01.

### etcd-latch

**Claim.** After compact, defrag and disarm, the released queue re-crosses the quota.

**Thesis.** Writes are accepted for 375–379 ms; a 3 s hold refused about 1 200 writes.

**Cells.** 6 reported cells: `lifecycle-2mib`, `lifecycle-2mib-disk4ms`, `lifecycle-8mib`, `lifecycle-8mib-disk4ms`, `metrics-512k`, `quota-disarm-first`

**Command.** `go tool godes repro etcd-latch`

**Detail.** [`EXPERIMENTS.md`](EXPERIMENTS.md) E-04.

### etcd-queue-capacity

**Claim.** At etcd's default snapshot count, a repair leaves room for about 395 writes; a queue of 350 brought the refusal back in one of twenty runs, a queue of 400 in four of five, and 450 in all five.

**Thesis.** At the default snapshot count (10 000) the repair admits about 394 writes; at snapshot 1 000 it admits about 397 (five seeds per row). Queue 350 brought the refusal back in 0 of 20 runs; queue 400 did in 3 of 5 at snapshot 1 000 and 4 of 5 at 10 000; queue 450 did in 5 of 5 at both. The tick and election were 50 or 100 / 2 000 ms, so only the snapshot count is etcd's default.

**Cells.** 5 reported cells: `queue-350-snap10000`, `queue-400-snap1000`, `queue-400-snap10000`, `queue-450-snap1000`, `queue-450-snap10000`

**Command.** `go tool godes repro etcd-queue-capacity`

**Detail.** [`EXPERIMENTS.md`](EXPERIMENTS.md) E-06.

### etcd-cycle

**Claim.** A burst leaves the member cycling at 9 and 12 writes/s but not at 6.

**Thesis.** Recovered at 6; cycling at 9 and 12; backlog about 85 and 120.

**Cells.** 6 reported cells: `c1-r12-burst`, `c1-r12-control`, `c1-r6-burst`, `c1-r6-control`, `c1-r9-burst`, `c1-r9-control`

**Command.** `go tool godes repro etcd-cycle`

**Detail.** [`EXPERIMENTS.md`](EXPERIMENTS.md) E-07.

### etcd-interventions

**Claim.** Halving the poll P ends the cycle at 12 writes/s, but not at 20/s; doubling P leaves 6/s persistent.

**Thesis.** P/2: 12/s recovers; 20/s stays in the cycle in all three runs (193 repairs vs 96 at the original interval), with healthy controls. 2P: 6/s is persistent. Three runs each. Predicted boundaries with b_eff about 7 kB are 18.2/s at P/2 and 4.5/s at 2P.

**Cells.** 5 reported cells: `poll-20s-r6`, `poll-5s-r12`, `poll-5s-r12-control`, `poll-5s-r20`, `poll-5s-r20-control`

**Command.** `go tool godes repro etcd-interventions`

**Detail.** [`EXPERIMENTS.md`](EXPERIMENTS.md) E-08.

### etcd-replication

**Claim.** Three members cycle under the same arrival law.

**Thesis.** Boundary 13.5/s; at 18/s the burst leaves C3 cycling 3/3; the cluster accepted about 14.8 writes per second, and the backlog reached more than 1 100 within the 180 s run.

**Cells.** 2 reported cells: `c3-r18-const-burst`, `c3-r18-const-control`

**Command.** `go tool godes repro etcd-replication`

**Detail.** [`EXPERIMENTS.md`](EXPERIMENTS.md) E-10.

### etcd-cluster

**Claim.** World K shows the cycle on one production-shaped member.

**Thesis.** 93 writes/s, a 20 000-write burst, 31 min, boundary 62/s, queue 45 000.

**Cells.** 4 reported cells: `world-k-r37-burst`, `world-k-r93-burst`, `world-k-r93-control`, `world-k-r93-queue3000-burst`

**Command.** `go tool godes repro etcd-cluster`

**Detail.** [`k8s/THESIS.md`](k8s/THESIS.md) §etcd. Figure data: `out/thesis/etcd/story/etcd-story.tex`; CSV: `out/thesis/etcd/story/story-1-93w-20000b.csv` and `control-1-93w-0b.csv` (figure xmax = 1 860 s = 31 min).

### etcd-c3-cluster

**Claim.** World C3 repeats on three Kubernetes members at the cluster's 60 s repair interval.

**Thesis.** 1 276 accepted, 8 340 refused, duty 0.887; matched bench at 60 s: 1 212 accepted,
duty 0.899.

**Cells.** 3 reported cells: `c3-bench-p60-burst`, `c3-bench-p60-control`, `c3-cluster`

**Command.** `go tool godes repro etcd-c3-cluster`

**Detail.** [`k8s/THESIS.md`](k8s/THESIS.md) §etcd, world C3.

### etcd-arrivals

**Claim.** The refusal law holds under exponential gaps, and a burst leaves C3 cycling above the boundary.

**Thesis.** Arrival law: twenty seeds per quota, within 10% at 128 KiB and 1% at 2 MiB. Burst table (world C3 on the bench, 600 writes over 2 s at 30 s, exponential arrivals, 3 seeds with and 3 without, 180 s horizon, 300 s at 9/s): 9/s recovered (backlog 0); 18, 40 and 90/s persistent (backlogs 1 111-1 185, 4 349-4 436, 11 616-11 878); at 168/s the control cycles too (one seed each). At 9/s in C3, 629 kB vs 947 kB.

**Cells.** 21 reported cells: `c1-exp-r12-drop`, `c1-exp-r12-retry`, `c1-exp-r9-drop`, `c1-exp-r9-retry`, `c3-exp-r168-burst`, `c3-exp-r168-control`, `c3-exp-r18-burst`, `c3-exp-r18-control`, `c3-exp-r40-burst`, `c3-exp-r40-control`, `c3-exp-r9-burst`, `c3-exp-r9-control`, `c3-exp-r90-burst`, `c3-exp-r90-control`, `exp-q128kib`, `exp-q1mib`, `exp-q256kib`, `exp-q2mib`, `exp-q32kib`, `exp-q512kib`, `exp-q64kib`

**Command.** `go tool godes repro etcd-arrivals`

**Detail.** [`EXPERIMENTS.md`](EXPERIMENTS.md) E-03.

### etcd-remedies

**Claim.** Only bounding the released queue below the headroom prevents the renewed refusal; shedding or changing the retry policy does not.

**Thesis.** Five client arms in world L: sync, bounded, jitter and backoff (the four retry policies) and drop (shedding, not retrying); the refusal returned under each. Bench only. Queue bounded to about 100 in world L: no renewed refusal, every write accepted, 3 runs. Refused writes dropped in world L: refusal returned, most of the queue lost, 100 runs. Five retry policies (fixed 10 ms to backoff capped at 1 s) in world L: refusal returned under each, 89-100 runs. Give up after five attempts in world C1 at 9 and 12 writes/s: recovered, a few hundred writes lost, 3 runs each (6 total). Drop every refused write in world C1: recovered, 6 runs. World L releases a queue of 1 500 writes after one repair.

**Cells.** 10 reported cells: `bounded-queue-100`, `drop-1500`, `drop-c1-r12`, `drop-c1-r9`, `give-up-5-c1-r12`, `give-up-5-c1-r9`, `retry-backoff-l`, `retry-bounded-l`, `retry-jitter-l`, `retry-sync-l`

**Command.** `go tool godes repro etcd-remedies`

**Detail.** [`EXPERIMENTS.md`](EXPERIMENTS.md) E-11.

## raft

### raft-lease

**Claim.** Up to 254 ms one-way delay all 50 commands commit in every run; from 256 ms only the first commits.

**Thesis.** 254 ms serves 50/50 in every run; from 256 ms only the first command is applied. Lease 500 ms, election and heartbeat 1 000 ms, 50 commands.

**Cells.** 13 reported cells: `CLUSTER-250`, `CLUSTER-260`, `CLUSTER-516`, `CLUSTER-HEAL-520`, `DEF-d248`, `DEF-d250`, `DEF-d252`, `DEF-d254`, `DEF-d256`, `DEF-d258`, `DEF-d260`, `DEF-d262`, `control-quiet`

**Command.** `go tool godes repro raft-lease`

**Detail.** [`EXPERIMENTS.md`](EXPERIMENTS.md) R-01.

## Further findings

### temporal-deletion

**Claim.** The schedule-to-start deadline deletes admitted work during a worker outage, and the loss is predicted from backlog and capacity.

**Thesis.** Loss predicted from backlog size and worker capacity within six percentage points in all six configurations (3 to 8 slots); one configuration predicted 60% vs 62% measured. While 37 to 47% of the requests were deleted, the survivors' median wait stayed between 3 and 365 ms. Cluster: starting capacity lost about 60%; five times the capacity brought loss to zero. Nine seeds per configuration and for each latency setting, a cluster confirmation at three capacity levels.

**Cells.** 10 reported cells: `k8s-cap-10`, `k8s-cap-2`, `latency-p2`, `latency-p8`, `law-3-s1000`, `law-3-s2000`, `law-5-s1500`, `law-5-s3000`, `law-8-s1000`, `law-8-s2000`

**Capacity sweep evidence.** The six cells at 3/5/8 slots and S = 1 000/2 000/1 500/3 000/1 000/2 000 ms
were re-run with nine seeds each on the current release (commit `c9c5245`, channel-backed transport).
The prediction is the pre-registered calculation in `out/thesis/temporal/law-test/OUTCOME.md`
(the released backlog replayed through k FIFO slots), fed with the service time measured on the
current transport, 205–206 ms per slot. All six land within 2.2 points; cell (3, 1 000) predicts
59.9 % and measures 62.1 %. The original records (`out/thesis/temporal/law-test/`, commit `8817f3d`)
ran on kernel loopback TCP, before the channel-backed transport existed, and predicted 56.9 %
against 58.5 % for the same cell; the thesis prints the fresh numbers.
Survivor wait is `started_at_ms − max(arrived_at_ms, scheduled_at_ms)` over applied items, joined
from `items.jsonl` and `burst.jsonl`; `latency-p2` and `latency-p8`, nine seeds each, give
loss 36.8–46.8 % and survivor medians 3–365 ms. The cluster capacity
ladder is `out/thesis/temporal-k8s/SUMMARY.md` and `cells.log`: 2 slots 59.5 % (n = 2),
5 slots 30.9 % (n = 10), 10 slots 0.0 % (n = 2), not three repetitions at every level.
The `k8s-cap-2` and `k8s-cap-10` cells each carry three repetitions; two exist at those
lines, and `go tool godes repro temporal-deletion -dry-run` prints the exact third command.

**Command.** `go tool godes repro temporal-deletion`

**Detail.** [`EXPERIMENTS.md`](EXPERIMENTS.md) T-09.

### temporal-bystander

**Claim.** A heartbeat blackout in two workflows deletes work in the unrelated simple cohort.

**Thesis.** 2/2 heartbeat recovered; simple lost 4/6 in seeds 1, 2, 6, 7, 8 and 3/6 in seeds
3, 4, 5; the control completed 8/8 in every seed.

**Cells.** 2 reported cells: `armed`, `control`

**Command.** `go tool godes repro temporal-bystander`

**Detail.** [`EXPERIMENTS.md`](EXPERIMENTS.md) T-10.

### tasqueue-lost-job

**Claim.** A job for an unregistered task is destroyed without a trace.

**Thesis.** Cluster scenario: six jobs, five complete, the sixth dispatched with no handler; the status stays `queued`; the failure, drop and queue counters stay zero, and the stored status stays `queued`. The in-process 50-job bench arm reproduces the same mechanism and its original record exactly (fingerprint `fe0c180725477cdf`).

**Cells.** 2 reported cells: `k8s-unknown-task`, `unroutable`

**Command.** `k8s/scripts/tasqueue-unknown-task.sh` (cluster); `go tool godes repro tasqueue-lost-job -cells unroutable` (bench)

**Detail.** [`EXPERIMENTS.md`](EXPERIMENTS.md) Q-01.

## Evaluation

### temporal-no-trigger

**Claim.** Untriggered runs stay healthy at the base load and fall only above it.

**Thesis.** At 0.60 and 0.70, 0 of 9 runs fell; at 0.75, 4 of 9; at 0.80, 9 of 9. A run fell when all 16 slots filled and waiting work was still piling up at the end. Base world, bounded jitter, ignores cancellation, 195 s.

**Cells.** 4 reported cells: `base060`, `base070`, `base075`, `base080`

**Command.** `go tool godes repro temporal-no-trigger`

**Detail.** [`EXPERIMENTS.md`](EXPERIMENTS.md) T-01.

### godes-determinism

**Claim.** The same seed repeats its verdicts, at the level each bench claims.

**Thesis.** Verdicts are identical; the event evidence is identical for the benches that claim
it; Temporal event counts stay within 1 %.

**Cells.** 3 reported cells: `etcd-10`, `raft-10`, `temporal-10`

**Command.** `go tool godes repro godes-determinism`

**Detail.** [`EXPERIMENTS.md`](EXPERIMENTS.md) and `scripts/determinism_check.sh`.

### godes-cost

**Claim.** A run costs what it computes, not the simulated time it spans.

**Thesis.** A 1 000 s etcd cell finishes in under a minute; a 195 s Temporal cell in tens of
seconds; a 690 s cell in a few minutes.

**Cells.** 1 reported cell: `wall-time`

**Command.** `go tool godes repro godes-cost`

**Detail.** [`EXPERIMENTS.md`](EXPERIMENTS.md) "What is deliberately absent".

## Records and limits

Each cell writes one JSON object at
`out/repro/<experiment>/<cell>/<bench>/<exp>/<stamp>-s<seed>/record.json`. The record names the
build, the world, the check verdicts, the faults that fired and the bench's measurements; the
schema is in [`spotlight/runner/record.go`](spotlight/runner/record.go).

Two kinds of result cannot be repeated exactly on a laptop. A cluster cell has no seed, so it is
repeated and compared by outcome; those cells are catalogued in [`k8s/THESIS.md`](k8s/THESIS.md)
and run under `go tool godes repro` once `kubectl` is connected to a cluster and
`make setup-cluster` has prepared it. Without that marker they are skipped with a hint to run it.
The 690 s Temporal worlds need a host with more memory and processor time than the 9 GiB WSL host
used for the thesis runs.
