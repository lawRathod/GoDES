# Experiments in the thesis — reproduction catalogue

This file is the index the thesis reproduction appendix can point at. It lists every experiment
needed for the case studies (Temporal, etcd, raft) and the further findings (Tasqueue), the exact
`go tool godes bench` command for one cell, the world knobs, and the number the thesis reports for that
cell. Results of the actual re-runs are in [`REPRODUCTION-REPORT.md`](REPRODUCTION-REPORT.md).

The cluster (Kubernetes) cells are in [`k8s/THESIS.md`](k8s/THESIS.md). They are not runnable in
this checkout and are catalogued separately.

## Rules this catalogue follows

- One command is **one cell**: one bench, one world, one seed. A thesis row with `n = 9` is the same
  command run for seeds `1..9`; a row with a matched control is the same command with the trigger
  removed. No wrapper script is needed.
- A world knob is either a **pin** (`-pin name=value`, or a file passed with `-pinfile`) or a
  bench-specific variable: `TEMPORAL_PINS` for Temporal, `TQ_PINS` for the Tasqueue finding arm,
  and the `LB_*`, `LD_*`, `SC_*` and `SL_*` variables of the raft tests. The bench refuses an
  unknown or malformed pin.
- The run record is a directory, not a file: `-record out/thesis/<system>` writes
  `out/thesis/<system>/<bench>/<exp>/<stamp>-s<seed>/record.json`.
- `go tool godes bench` supplies the build tags, the generated runtime overlay, `GOMAXPROCS=1` and
  `GODEBUG=asyncpreemptoff=1`. Never replace it with a bare `go test` for a cell in this file.
- **The drain is per cell, not a constant.** The matching `record.json` carries
  `deadlines.drain`: the latch/evaluation campaign used `5 000` ms, the growth and 690 s campaigns
  used `20 000` ms. Read the record for the cell, and never change `TEMPORAL_DRAIN_MS` as a block
  across experiments.

## Prerequisites

```sh
# once on go1.27.3: the runtime overlay is generated from the installed GOROOT
go tool godes overlay gen

# what the CLI knows
go tool godes bench list
go tool godes profiles
go tool godes overlay verify
```

### Run one cell at a time, inside a memory cgroup

Several Temporal cells allocate more than 2 GB. On this WSL host, running three Temporal cells
in parallel, or one 690 s cell without a ceiling, has twice taken the VM down. The bench is not
wrong; the shape of the run was. Use a cgroup so the kernel kills the cell instead of the VM:

```sh
systemd-run --user --scope --collect \
  -p MemoryMax=3G -p MemorySwapMax=1G -p MemoryHigh=2500M \
  -- env GOMEMLIMIT=2GiB TMPDIR=/var/tmp/godes \
  TEMPORAL_RUN_MS=195000 TEMPORAL_DRAIN_MS=5000 \
  TEMPORAL_PINS="workload=downstream,every_ms=833,act_conc=16,stc_ms=10400,ds_c=14,ds_l0_ms=8000,ds_slow_at_ms=30000,ds_slow_ms=15000" \
  go tool godes bench temporal -seed 1 -record out/thesis/temporal/latch-z060 \
  -- -run '^TestBenchZombie$' -timeout 10m
```

Rules that follow from the two crashes:

- **One Temporal cell at a time.** A shell `for` loop is fine; `xargs -P`, `&`, or two agent
  sessions are not.
- **3 GiB is enough for the 195 s worlds; the 690 s worlds did not finish within the wall budget
  on this host.** World A (twice) and the lighter world B (once) were still in `phase=drive`
  after 10–15 minutes, even with `TEMPORAL_SAMPLE_MS=1000`, and were stopped by their budget.
  Run them on a host with more CPU headroom, not on a 9 GiB WSL VM alongside an editor.
- **`TMPDIR` on a real disk.** `/tmp` here is a 4.9 GB tmpfs; a killed cell leaves its bbolt
  store behind (`/var/tmp/godes/Test*`).
- **The etcd runs need the same treatment**; they write real bbolt files and a killed cell leaves
  them behind. A cgroup is stronger than an RSS/load wrapper: it makes the kernel enforce the
  limit instead of polling for it.

Every bench resolves from its module in a clean clone; no sibling checkouts are needed.

| bench | module |
|---|---|
| `etcd` | `go.etcd.io/etcd` v3.7.2 |
| `tasqueue` | `github.com/kalbhor/tasqueue/v2` |
| `temporal` | `go.temporal.io/server` v1.32 |
| `raft` | `github.com/hashicorp/raft` v1.8.0 |

The etcd rows in `REPRODUCTION-REPORT.md` §3 are the cells below, run with
`go tool godes bench etcd`.

---

# 1. Temporal — the downstream worlds

Source: `thesis/writing/first-draft/chapters/07_temporal.tex` §Temporal; bench detail:
`docs/examples/temporal.md`.

The test is `TestBenchZombie`. It requires `TEMPORAL_PINS`; without it the arm skips rather than
run a different world. The base world is `s = 16`, `c = 14`, `L0 = 8000 ms`, `StC = 10400 ms`,
trigger `×3` for `15 s` at `30 s`, `L(s) = 11941 ms`, and a horizon of `195 s`.

Common environment for one cell:

```sh
TEMPORAL_RUN_MS=195000 TEMPORAL_DRAIN_MS=5000 \
TEMPORAL_PINS="workload=downstream,every_ms=<E>,act_conc=16,stc_ms=10400,ds_c=14,ds_l0_ms=8000" \
  go tool godes bench temporal -seed 1 -record out/thesis/temporal/<cell> \
  -- -run '^TestBenchZombie$' -timeout 10m
```

Add the trigger for an armed cell:

```
,ds_slow_at_ms=30000,ds_slow_ms=15000
```

`<E>` is the nominal arrival gap: `E = 1000 / (load × s/L0) = 1000 / (load × 2.00)`. For the base
world:

| load (thesis) | λ (/s) | `every_ms` |
|---|---|---|
| 0.20 | 0.40 | 2500 |
| 0.25 | 0.50 | 2000 |
| 0.28 | 0.56 | 1786 |
| 0.30 | 0.60 | 1667 |
| 0.33 | 0.66 | 1515 |
| 0.35 | 0.70 | 1429 |
| 0.45 | 0.90 | 1111 |
| 0.55 | 1.10 | 909 |
| 0.60 | 1.20 | 833 |
| 0.65 | 1.30 | 769 |
| 0.70 | 1.40 | 714 |

## T-01 — Where the timeout loop begins (latch map)

**Thesis:** Table `tab:TemporalLatchMap` (ch. 6, §6.1, §TemporalTimeoutLatch). Nine seeds per cell,
195 s horizon, matched controls at the same loads. The 0.20, 0.33 and 0.70 entries are from the
first campaign.

| cell | pins in addition to the common block | thesis (stuck / runs) |
|---|---|---|
| `latch-z020` | `ds_variant=zombie,every_ms=2500,+trigger` | 0/9 |
| `latch-z025` | `ds_variant=zombie,every_ms=2000,+trigger` | 3/9 |
| `latch-z028` | `ds_variant=zombie,every_ms=1786,+trigger` | 8/9 |
| `latch-z030` | `ds_variant=zombie,every_ms=1667,+trigger` | 8/9 |
| `latch-z033` | `ds_variant=zombie,every_ms=1515,+trigger` | 9/9 |
| `latch-z035` | `ds_variant=zombie,every_ms=1429,+trigger` | 9/9 |
| `latch-z045` | `ds_variant=zombie,every_ms=1111,+trigger` | 9/9 |
| `latch-z060` | `ds_variant=zombie,every_ms=833,+trigger` | 9/9 |
| `latch-z070` | `ds_variant=zombie,every_ms=714,+trigger` | 12/12 |
| `latch-a020` | `ds_variant=aware,every_ms=2500,+trigger` | 0/9 |
| `latch-a025` | `ds_variant=aware,every_ms=2000,+trigger` | 0/9 |
| `latch-a028` | `ds_variant=aware,every_ms=1786,+trigger` | 0/9 |
| `latch-a030` | `ds_variant=aware,every_ms=1667,+trigger` | 0/9 |
| `latch-a033` | `ds_variant=aware,every_ms=1515,+trigger` | 0/9 |
| `latch-a035` | `ds_variant=aware,every_ms=1429,+trigger` | 0/9 |
| `latch-a045` | `ds_variant=aware,every_ms=1111,+trigger` | 9/9 |
| `latch-a060` | `ds_variant=aware,every_ms=833,+trigger` | 9/9 |
| `latch-a070` | `ds_variant=aware,every_ms=714,+trigger` | 9/9 |
| `ctrl-base020` | `every_ms=2500` (no trigger) | all healthy |
| `ctrl-base025` | `every_ms=2000` (no trigger) | all healthy |
| `ctrl-base028` | `every_ms=1786` (no trigger) | all healthy |
| `ctrl-base030` | `every_ms=1667` (no trigger) | all healthy |
| `ctrl-base033` | `every_ms=1515` (no trigger) | all healthy |
| `ctrl-base035` | `every_ms=1429` (no trigger) | all healthy |
| `ctrl-base045` | `every_ms=1111` (no trigger) | all healthy |
| `ctrl-base060` | `every_ms=833` (no trigger) | all healthy |
| `ctrl-base070` | `every_ms=714` (no trigger) | all healthy |

The untriggered evaluation cells are separate: 0 of 9 fell at 0.60 and 0.70, 4 of 9 at 0.75 and
9 of 9 at 0.80; a run fell when all 16 slots filled and waiting work was still piling up at the
end.

A run is **stuck** when it serves at most one fifth of what arrives. `downstream.goodput` and
`arrivals.count` in `record.json` are the two numbers; the last 100 s is the thesis's scoring
window. `downstream.max_attempts=1` is the one-attempt remedy below, not this row.

The latch arms above were recorded with a **5 s** drain. The untriggered controls used for the
`temporal-no-trigger` evaluation (`base060`, `base070`, `base075`, `base080`) were recorded with a
**20 s** drain; use the value in the matching `record.json` rather than copying the latch command.

Nine seeds:

```sh
for s in $(seq 1 9); do
  TEMPORAL_RUN_MS=195000 TEMPORAL_DRAIN_MS=5000 \
  TEMPORAL_PINS="workload=downstream,every_ms=833,act_conc=16,stc_ms=10400,ds_c=14,ds_l0_ms=8000,ds_slow_at_ms=30000,ds_slow_ms=15000" \
  TEMPORAL_ZOMBIE_EXP=latch-z060 \
    go tool godes bench temporal -seed "$s" -record out/thesis/temporal/latch-z060 \
    -- -run '^TestBenchZombie$' -timeout 10m
done
```

## T-02 — The worlds (W1, W2, W3, W4, A, B, N)

**Thesis:** Table `tab:TemporalDownstreamWorlds`; the intervening subsections. All are the same
command with one pin changed; each was run at load 0.60 or 0.70 as the chapter states.

| world | change | armed cells | expected |
|---|---|---|---|
| W1 | `ds_c=15` | load 0.60 | no latch (L(s) = 9709 ms < StC) |
| W2 | `stc_ms=12500` | load 0.60 | no latch (L(s) = 11941 ms < StC) |
| W3 | `stc_ms=9000` | load 0.60 | latch |
| W4 | `ds_c=13` | load 0.60 | latch |
| A | `stc_ms=20800` | load 0.70, 690 s horizon | **congestion**, not timeout loop: backlog grows, goodput ≈ 0.93–0.96 of control |
| B | `act_conc=14` | load 0.70, 690 s horizon | no latch, backlog 0 at end |
| N | `ds_l0_ms=7000,stc_ms=20800` | λ 1.438 and 1.613, 690 s | recover at 1.438; backlog 86–100 at 1.613 |

Example W1 armed:

```sh
TEMPORAL_RUN_MS=195000 TEMPORAL_DRAIN_MS=5000 \
TEMPORAL_PINS="workload=downstream,every_ms=833,act_conc=16,stc_ms=10400,ds_c=15,ds_l0_ms=8000,ds_slow_at_ms=30000,ds_slow_ms=15000" \
  go tool godes bench temporal -seed 1 -record out/thesis/temporal/w1 \
  -- -run '^TestBenchZombie$' -timeout 10m
```

A 690 s cell is the one that does not fit a 9 GiB WSL VM under a 3 GiB cgroup; give it a larger
`MemoryMax` or a quieter host (see the safe-run rules above). `TEMPORAL_SAMPLE_MS=1000` cuts the
sampling work (the default 100 ms clones the whole metric capture per sample) and is an instrument
setting, not a world axis; it did not make the cell finish on this VM, but it is the first knob to
try on a slower host. World A congestion needs the long horizon:

```sh
TEMPORAL_RUN_MS=690000 TEMPORAL_DRAIN_MS=20000 TEMPORAL_BUDGET_MS=600000 \
TEMPORAL_PINS="workload=downstream,every_ms=714,act_conc=16,stc_ms=20800,ds_c=14,ds_l0_ms=8000,ds_slow_at_ms=30000,ds_slow_ms=15000" \
  go tool godes bench temporal -seed 1 -record out/thesis/temporal/world-a-congestion \
  -- -run '^TestBenchZombie$' -timeout 20m
```

World N at λ 1.438 (`every_ms=695`) and 1.613 (`every_ms=620`):

```sh
TEMPORAL_RUN_MS=690000 TEMPORAL_DRAIN_MS=20000 TEMPORAL_BUDGET_MS=600000 \
TEMPORAL_PINS="workload=downstream,every_ms=620,act_conc=16,stc_ms=20800,ds_c=14,ds_l0_ms=7000,ds_slow_at_ms=30000,ds_slow_ms=15000" \
  go tool godes bench temporal -seed 1 -record out/thesis/temporal/world-n-1613 \
  -- -run '^TestBenchZombie$' -timeout 20m
```

## T-03 — Interventions (one term changed per row)

**Thesis:** Table `tab:TemporalInterventions`; ch. 6 §6.1 §TemporalInterventions.

| intervention | pins | expected |
|---|---|---|
| deadline doubled | `stc_ms=20800` (world A), load 0.70 | no timeout loop; congestion remains when λ > µ_sat |
| slots at the knee | `act_conc=14` (world B), load 0.70 | neither state; backlog 0 at end |
| one attempt, stops at deadline | `act_max_attempts=1,ds_variant=aware`, loads 0.46/0.61/0.71 | recovers at all three |
| one attempt, ignores cancellation | `act_max_attempts=1,ds_variant=zombie`, load 0.61 and 0.71 | recovers at 0.46, not at 0.71; at 0.61 clears slowly and loses most requests |
| kill switch | `ds_kill_at_ms=120000`, base world, load 0.70 | recovers; backlog drains 10–50 s after 120 s |

Two cells Table `tab:TemporalDownstreamRemedies` marks “not tested” have a 195 s diagnostic:
one attempt and repair against congestion. The 195 s commands are in
`REPRODUCTION-REPORT.md` “Remedy-matrix gaps”; the 690 s thesis rows remain unrun.

One-attempt zombie at load 0.71 (`every_ms=704`):

```sh
TEMPORAL_RUN_MS=195000 TEMPORAL_DRAIN_MS=5000 \
TEMPORAL_PINS="workload=downstream,every_ms=704,act_conc=16,stc_ms=10400,ds_c=14,ds_l0_ms=8000,ds_slow_at_ms=30000,ds_slow_ms=15000,act_max_attempts=1,ds_variant=zombie" \
  go tool godes bench temporal -seed 1 -record out/thesis/temporal/one-attempt-z071 \
  -- -run '^TestBenchZombie$' -timeout 10m
```

## T-04 — Sustaining condition: load ladder in world A

**Thesis:** §TemporalOutOfSample: at 1.277/s the backlog clears, 1.313/s is still clearing (scored
as a miss of the wording), 1.354/s holds 39–53 tasks. World A (`stc_ms=20800`), 690 s.

| λ (/s) | `every_ms` | expected |
|---|---|---|
| 1.277 | 783 | clears |
| 1.313 | 762 | still draining at the horizon |
| 1.354 | 738 | holds 39–53 tasks, serves 1.314/s |

## T-05 — Arrival process (exponential gaps)

**Thesis:** Table `tab:TemporalArrival`. Add `arrivals=poisson`; same mean. With the trigger at
loads 0.35/0.45/0.60: 8/9, 9/9, 9/9 stuck. Without the trigger at the same loads: 0/9, 2/9, 8/9.

```sh
TEMPORAL_RUN_MS=195000 TEMPORAL_DRAIN_MS=5000 \
TEMPORAL_PINS="workload=downstream,every_ms=833,arrivals=poisson,act_conc=16,stc_ms=10400,ds_c=14,ds_l0_ms=8000,ds_slow_at_ms=30000,ds_slow_ms=15000" \
  go tool godes bench temporal -seed 1 -record out/thesis/temporal/poisson-z060 \
  -- -run '^TestBenchZombie$' -timeout 10m
```

## T-06 — Exponent sweep

**Thesis:** §TemporalMechanism: exponents 2, 3, 4 in the base world; at load 0.61 all 9/9 stuck; at
0.20 all recovered. `ds_growth=<2|3|4>`.

The recorded exponent cells use `TEMPORAL_DRAIN_MS=20000`.

## T-07 — Trigger duration sweep

**Thesis:** §TemporalTimeoutLatch: at load 0.61 (`every_ms=820`), `ds_slow_ms` of 4–14 s stuck
9/9 each; 2 s stuck 1/9. Prediction (10–14 s) was falsified; measured boundary is between 2 and 4 s.
The cells are `trigger-t02-z061` … `trigger-t14-z061`, nine seeds each, with the matched control
`ctrl-base061`; they are part of the `temporal-loop` entry.

## T-08 — Remedies

**Thesis:** Table `tab:TemporalDownstreamRemedies`.

| remedy | timeout loop | congestion | cost |
|---|---|---|---|
| deadline above L(s) | removed | remains above mu_sat | none measured |
| slots at the knee | removed | removed | none, 1.75/s served with 14 slots |
| one attempt | removed below 16/h_sat | remains | timed-out requests lost |
| activity stops at the deadline | begins at 0.45 instead of 0.28 | remains | none |
| downstream service repaired | removed | removed | needs an operator |

The congestion rows for one attempt and the repair rest on one run each; the others on at least nine.

## T-09 — Further finding: schedule-to-start deletion

Source: ch. 6 §6.3 §ff-sts; bench: `TestBenchDeadlineCollapse` in `spotlight/temporal/bench_test.go`.
One whole-worker outage, then release. The loss is `details.work.never_applied` over arrivals.

```sh
TEMPORAL_RUN_MS=20000 TEMPORAL_DRAIN_MS=25000 TEMPORAL_BUDGET_MS=300000 \
TEMPORAL_PINS="workload=charge,every_ms=100,activity_ms=200,act_conc=3,wft_timeout_ms=10000,restart=5000/15000,s2s_ms=1000" \
  go tool godes bench temporal -seed 1 -record out/thesis/temporal/law-3-s1000 \
  -- -run '^TestBenchDeadlineCollapse$' -timeout 7m
```

`restart=5000/15000` is the 15 s outage. The reported cells are the six capacity cells and the latency-p2/p8 sweep; the D = 5 s / 15 s cells were removed.

The capacity sweep is the six cells of `out/thesis/temporal/law-test/OUTCOME.md`
and `out/thesis/temporal/law-test/` (54 records, nine seeds each):

| slots | S (ms) | predicted % | measured % |
|---|---|---|---|
| 3 | 1 000 | 56.9 | 58.5 |
| 3 | 2 000 | 51.0 | 52.4 |
| 5 | 1 500 | 40.6 | 37.1 |
| 5 | 3 000 | 27.2 | 23.0 |
| 8 | 1 000 | 29.2 | 32.9 |
| 8 | 2 000 | 13.4 | 19.3 |

The latency inversion (survivor p50 673 ms at 27.6 % loss to 142 ms at 45.7 %, three seeds) is in
`out/thesis/temporal/remedy/`. The cluster capacity ladder is `out/thesis/temporal-k8s/SUMMARY.md` and
`cells.log`: 2 slots 59.5 % (n = 2), 5 slots 30.9 % (n = 10), 10 slots 0.0 % (n = 2); there is no
three-repetition record at the 2- and 10-slot levels.

The cluster cells `k8s-cap-2` and `k8s-cap-10` carry three repetitions. The first two at each
level are in `out/thesis/temporal-k8s/cells.log` (2 slots: lines 69 and 71; 10 slots: lines 85
and 87). The exact command for the missing third repetition is the cell's `Command`:

```sh
# k8s-cap-2: third repetition
cd k8s/scenarios/temporal-deadline-collapse && \
  sed -i 's/- ACTIVITY_SLOTS=.*/- ACTIVITY_SLOTS=2/' kustomization.yaml && \
  ./sweep.sh 1000 15

# k8s-cap-10: third repetition
cd k8s/scenarios/temporal-deadline-collapse && \
  sed -i 's/- ACTIVITY_SLOTS=.*/- ACTIVITY_SLOTS=10/' kustomization.yaml && \
  ./sweep.sh 1000 15
```

## T-10 — Further finding: heartbeat fault in one workflow type (bystander)

Source: ch. 6 §6.3 §ff-bystander; arm: `TestBenchBystander` in
[`spotlight/temporal/bench_test.go`](spotlight/temporal/bench_test.go).

The world is eight workflows on one eight-slot worker: the first two run the heartbeating branch,
the other six a simple activity with a 1 s `ScheduleToStartTimeout`. Workflows arrive one every
2 s (`EveryMs=2000`). `RecordHeartbeat` is suppressed from 0 to 15 s, so the heartbeating cohort
retries while its old attempts still hold slots; the simple cohort waits and is deleted by the
deadline.

Fault cell, seeds 1–8:

```sh
for s in 1 2 3 4 5 6 7 8; do
  GODES_EXPERIMENT=bystander TEMPORAL_RUN_MS=16000 TEMPORAL_DRAIN_MS=60000 \
  TEMPORAL_BUDGET_MS=480000 TEMPORAL_PINS='max_runs=8' \
    go tool godes bench temporal -seed "$s" \
    -record "out/thesis/temporal/bystander-seed$s" \
    -- -run '^TestBenchBystander$' -timeout 8m
done
```

Expected: **2 heartbeat workflows completed in every seed**, with 3–4 attempts each, and
`max_overlap=4` for one workflow. Of the 6 simple workflows, **4 failed in seeds 1, 2, 6, 7 and
8** and **3 failed in seeds 3, 4 and 5**; every failed simple workflow was deleted by a
schedule-to-start timeout without starting. The other simple workflows completed.

The canonical records are `out/thesis/temporal/bystander-seed1` … `bystander-seed8` at
2026-12-01T21:27–21:28Z, all with `MaxRuns=8` pinned. The earlier per-seed records at
2026-12-01T21:25–21:26Z are superseded: seeds 5–8 admitted 9–10 workflows because `MaxRuns` was
not pinned, so they are not the six-simple world.

Control, no heartbeat blackout, seeds 1–8:

```sh
GODES_EXPERIMENT=bystander TEMPORAL_RUN_MS=16000 TEMPORAL_DRAIN_MS=60000 \
TEMPORAL_BUDGET_MS=480000 TEMPORAL_PINS='hb_blackout_ms=0,max_runs=8' \
  go tool godes bench temporal -seed N -record out/thesis/temporal/bystander-ctl \
  -- -run '^TestBenchBystander$' -timeout 8m
```

Every control seed completed 8/8 workflows with 0 failures, one attempt per heartbeat workflow
and `max_overlap=1`; 11 checks pass and 3 recuse. Seed 1 has two control records from
2026-12-01 (21:20:50Z and 21:21:18Z); seeds 2–8 have records from 2026-12-02 17:34–17:35Z under
`out/thesis/temporal/bystander-ctl`.

The arm's default axes (8 slots, 2 heartbeat, 6 simple, 16 s activity, 1 s heartbeat timeout,
15 s blackout, 1 s S2S) are all `TEMPORAL_PINS` overrides.

No record exists for: a 32 s schedule-to-start deadline removing the loss; letting the activity
inherit the workflow's longer deadline; or the failure appearing with no injected fault when the
heartbeat interval exceeds its timeout. Those are not results of this arm. There is no Kubernetes
run for this finding.

## T-11 — Out-of-sample: world N, the world A step and the cluster

**Thesis:** World N returns to its control's state at 1.438/s and keeps a growing backlog at
1.613/s; the saturated rate is within 0.7 % of predicted mu_sat. World A's step sweep clears below
mu_sat and not above; one miss at 1.313/s (2 % below mu_sat) is still draining at 690 s. The
cluster repeats the bench: N's latency matched (10.4 s with 15 others in flight in N, 11.9 s in
base); the timeout loop at 1.00/s served 7.4 % on the bench and 7.5-7.7 % on the cluster (3 runs
each); congestion in N at 1.68/s (12-17 unserved 60 s after the last arrival, 6 runs) and 1.84/s
(98 unserved at 195 s, 164 at 400 s, 3 runs); repairing the downstream ended the state in 9 bench
and 3 cluster runs.

World N's commands are in T-02 (`every_ms=695` and `620`, `ds_l0_ms=7000`, `stc_ms=20800`). The
world A step cells are `world-a-l1277`, `world-a-l1313` and `world-a-l1354`. The cluster cells are
not runnable here; see `k8s/THESIS.md` §Temporal.

---

# 2. etcd — the quota latch

Source: ch. 6 §6.2 §Etcd; bench detail: `docs/examples/etcd.md`.

All etcd commands take `GODES_EXPERIMENT=<driver>`. Most also take `-pin`/`-pinfile`; the `cluster`
driver does not apply pins (`spotlight/etcd/cluster_test.go`), and the two cluster-quorum tests read
their environment directly. Pin names are the world
struct's field names (`rate`, `quota_bytes`, `keys`, `value_bytes`, `over`, `horizon_ms`, ...).

## E-01 — Cost per write, plateau, first refusal (world G)

**Thesis:** §EtcdTlatch: 384 B per write at 256 B values; 4 120 B at 2 KiB values measured (the record's `db_size / 40 000` writes); 4 116 B is the fitted coefficient used by the appendix table; a 3.06 MB file holding 52 kB live after 8 000 writes.

```sh
GODES_EXPERIMENT=churn go tool godes bench etcd -seed 1 \
  -pinfile spotlight/etcd/pins/thesis-churn-g.pins \
  -record out/thesis/etcd/churn-g -- -run '^TestChurn$' -timeout 15m
```

## E-02 — The t_latch law, one quota per row

**Thesis:** Table `tab:EtcdArrivalLaw`: quotas 24 576 B → 2 097 152 B, 500 writes/s, 384 B/write,
refusal at 4 / 201 / 501 / 1 201 / 2 601 / 5 301 / 10 902 ms, residuals −6.6 %…+3.1 %.

```sh
for q in 24576 65536 131072 262144 524288 1048576 2097152; do
  GODES_EXPERIMENT=churn go tool godes bench etcd -seed 1 \
    -pinfile spotlight/etcd/pins/thesis-churn-g.pins -pin quota_bytes=$q -pin every_ms=2 \
    -record out/thesis/etcd/tlatch-q$q -- -run '^TestChurn$' -timeout 15m
done
```

## E-03 — The same law under exponential gaps

**Thesis:** §EtcdTlatch and §EtcdArrival. Arrival law: twenty seeds per quota, within 10 % from 128 KiB to 2 MiB. Burst table (world C3 on the bench, 600 writes over 2 s at 30 s, exponential arrivals, 3 seeds with and 3 without, 180 s horizon, 300 s at 9/s): 9/s recovered (backlog 0); 18, 40 and 90/s persistent (backlogs 1 111-1 185, 4 349-4 436, 11 616-11 878); at 168/s the control cycles too (one seed each). One member under exponential arrivals: writes between two polls cost 839 kB vs 651 kB a repair frees; at 9/s in C3, 629 kB vs 947 kB.

Add `-pin arrival=exp` and `-pin every_ms=2`; run seeds 1..20.

## E-04 — The latch and the renewed refusal (world L, 2 MiB)

**Thesis:** §EtcdLatch and Figure `fig:EtcdLifecycle`: after `compact → defrag → disarm`, writes
are accepted for 375 ms (375–379 ms across three seeds) before the released queue re-crosses the
quota. A 3 s hold refused about 1 200 writes, none accepted.

```sh
GODES_EXPERIMENT=lifecycle-bench go tool godes bench etcd -seed 1 \
  -pinfile spotlight/etcd/pins/thesis-lifecycle-l-2mib.pins \
  -record out/thesis/etcd/lifecycle-l-2mib -- -run '^TestLifecycle$' -timeout 15m
```

At 8 MiB the same cell re-latches at 1 250–1 500 ms: `-pin quota_bytes=8388608`.

## E-05 — Exit order and the two gauges

**Thesis:** §EtcdLatch; Figure `fig:EtcdGates`; the 512 KiB gauge inversion (`alloc` ≈ 102 %,
`in_use` 28 %).

```sh
GODES_EXPERIMENT=quota go tool godes bench etcd -pin order=disarm-first \
  -pin quota_bytes=524288 -pin value_bytes=4096 \
  -record out/thesis/etcd/quota-disarm-first -- -run '^TestQuota$' -timeout 15m

GODES_EXPERIMENT=metrics go tool godes bench etcd \
  -pin quota_bytes=524288 -pin keys=200 -pin value_bytes=256 -pin over=10 \
  -record out/thesis/etcd/metrics-512k -- -run '^TestMetrics$' -timeout 15m
```

## E-06 — Renewed refusal by released queue size (world L)

**Thesis:** Table `tab:EtcdQueue`: at a 2 MiB quota and etcd's default snapshot count the repair leaves room for about 395 writes. Queue 350 brought the refusal back in 0 of 20 runs; queue 400 did in 3 of 5 at snapshot 1 000 and 4 of 5 at 10 000; queue 450 did in 5 of 5 at both. The repair admits about 394 writes at snapshot 10 000 and about 397 at 1 000 (five seeds per row). The tick and election were 50 or 100 / 2 000 ms, so only the snapshot count is etcd's default.

`TestRecovery` is the driver; the queue is `DST_QUEUE`, the snapshot count is a `Config` pin
(`snapshot_count`), and the arm is `DST_STORM_RETRY`.

```sh
GODES_EXPERIMENT=recovery-bench DST_QUEUE=350 \
  go tool godes bench etcd -seed 1 -pin snapshot_count=10000 -pin quota_bytes=2097152 \
  -record out/thesis/etcd/queue-350-snap10000 -- -run '^TestRecovery$' -timeout 15m
```

Run seeds 1..20 for queue 350; queues 400 and 450 use five seeds at snapshots 1 000 and 10 000.

## E-07 — The cycle (world C1)

**Thesis:** §EtcdMeta and Figure `fig:EtcdMeta`: without the burst, healthy at 6/9/12 writes/s;
with the burst, recovered at 6 but cycling at 9 and 12. Backlog settles at ≈ 85 (9/s) and 120
(12/s); at 9/s 28.5 of 32 attempts/s are refused.

```sh
GODES_EXPERIMENT=metastable-bench DST_QUEUE_CAP=0 DST_AUTOCOMPACT=1s \
  go tool godes bench etcd -seed 1 \
  -pinfile spotlight/etcd/pins/metastable-l13.pins -pin rate=9 -pin burst_writes=500 \
  -pin horizon_ms=1000000 -record out/thesis/etcd/c1-r9 \
  -- -run '^TestMetastable$' -timeout 25m
```

`DST_QUEUE_CAP=0` is the unbounded retrying client (the default `-1` is open loop, which measures a
different world), and `DST_AUTOCOMPACT=1s` is the world's retention. Without both, the cell still
cycles but the backlog is empty and the repair count is not the thesis's 96.

Control: `-pin burst_writes=0`. The same command at `-pin rate=6` and `-pin rate=12` gives the
other two rows. Run seeds 1..3 (thesis) or 1..9 for a tighter estimate.

## E-08 — Sustaining condition and interventions

**Thesis:** §EtcdCondition: halving P ends the cycle at 12/s, but at 20/s with the halved P the member stays in the cycle in all three runs (193 repairs vs 96 at the original interval); controls are healthy. Doubling P leaves 6/s persistent. Three runs each. With b_eff about 7 kB the predicted boundaries are 18.2/s at P/2 and 4.5/s at 2P.

```sh
# halve the poll interval
GODES_EXPERIMENT=metastable-bench DST_QUEUE_CAP=0 DST_AUTOCOMPACT=1s \
  go tool godes bench etcd -seed 1 \
  -pinfile spotlight/etcd/pins/metastable-l13.pins -pin poll_ms=5000 -pin rate=12 \
  -pin burst_writes=500 -pin horizon_ms=1000000 \
  -record out/thesis/etcd/c1-p5-r12 -- -run '^TestMetastable$' -timeout 25m

# the same halved poll at 20/s
GODES_EXPERIMENT=metastable-bench DST_QUEUE_CAP=0 DST_AUTOCOMPACT=1s \
  go tool godes bench etcd -seed 1 \
  -pinfile spotlight/etcd/pins/metastable-l13.pins -pin poll_ms=5000 -pin rate=20 \
  -pin burst_writes=500 -pin horizon_ms=1000000 \
  -record out/thesis/etcd/c1-p5-r20 -- -run '^TestMetastable$' -timeout 25m

# double it
GODES_EXPERIMENT=metastable-bench DST_QUEUE_CAP=0 DST_AUTOCOMPACT=1s \
  go tool godes bench etcd -seed 1 \
  -pinfile spotlight/etcd/pins/metastable-l13.pins -pin poll_ms=20000 -pin rate=6 \
  -pin burst_writes=500 -pin horizon_ms=1000000 \
  -record out/thesis/etcd/c1-p20-r6 -- -run '^TestMetastable$' -timeout 25m
```

## E-09 — Duty cycle under automated recovery (2 MiB world)

**Thesis:** Table `tab:EtcdCycle`: at 2 MiB, 200 keys, 4 KiB values, one-second operator delay,
rates 5/10/20/30/60/180 writes/s, predicted duty 0.964/0.930/0.870/0.817/0.690/0.426 and measured
0.963/0.912/0.818/0.821/0.678/0.394–0.441.

```sh
GODES_EXPERIMENT=metastable-bench DST_QUEUE_CAP=0 go tool godes bench etcd -seed 1 \
  -pinfile spotlight/etcd/pins/thesis-duty.pins -pin rate=180 -pin horizon_ms=300000 \
  -record out/thesis/etcd/duty-r180 -- -run '^TestMetastable$' -timeout 25m
```

`spotlight/etcd/pins/thesis-duty.pins` is the 2 MiB / 200-key / 4 KiB world with no burst and a
one-second poll plus a one-second operator delay. `DST_QUEUE_CAP=0` is the retrying client (the
duty is accepted work over offered work, `accepted/(rate·horizon)`). The one-second alarm series
under-reports a sub-second quiet window at high rates; use the accepted count, not the alarm
fraction, to compare with Table `tab:EtcdCycle`.

## E-10 — Three members: replication and exponential arrivals (world C3)

**Thesis:** §EtcdCluster/§EtcdArrival: three members, 2.2 MB quota, 200 keys of 4 KiB, retention
200 ms, 10 s poll; boundary 13.5/s (7 % below the one-member 14.5/s); at 18/s the burst leaves C3
cycling 3/3, backlog > 3 300, accepted 15.1–15.2/s. Exponential arrivals: burst 600 over 2 s at
30 s, 180 s horizon; healthy controls at 18/40/90, burst latched at all three; at 9/s the burst
dies out.

```sh
GODES_EXPERIMENT=metastable-cluster go tool godes bench etcd -seed 1 \
  -pinfile spotlight/etcd/pins/thesis-c3.pins -pin rate=18 \
  -pin arrival=exp -pin burst_writes=600 -pin burst_window_ms=2000 \
  -pin horizon_ms=180000 -record out/thesis/etcd/c3-exp-r18 \
  -- -run '^TestMetastableCluster$' -timeout 25m
```

The Kubernetes arm is `k8s/scenarios/etcd-c3`. It uses the real `etcd-defrag` CronJob, whose
minimum interval is one minute, so it is compared with a bench C3 cell at `poll_ms=60000`, not
with the 10 s C3 row above. See `k8s/scenarios/etcd-c3/README.md`.

## E-11 — Remedies

**Thesis:** Table `tab:EtcdRemedies`, bench only.

| client change | world | outcome | runs |
|---|---|---|---|
| queue bounded to about 100 | L | no renewed refusal, every write accepted | 3 |
| refused writes dropped | L | refusal returned, most of the queue lost | 100 |
| five retry policies (fixed 10 ms to backoff capped at 1 s) | L | refusal returned under each | 89-100 |
| give up after five attempts | C1, 9 and 12 writes/s | recovered, a few hundred writes lost | 3 each (6) |
| drop every refused write | C1 | recovered | 6 |

World L releases a queue of 1 500 writes after one repair. The knobs are `queue` and
`DST_STORM_RETRY`; `queue=100` with `sync` is the bounded-queue arm. The halved poll belongs to
E-08, not here.

The world-L recovery bench has five arms: `sync`, `bounded`, `jitter` and `backoff` (the four retry
policies) plus `drop` (shedding, not retrying). The table's "refused writes dropped" row is the
`drop` arm; if "five retry policies" is read literally, only four of the five retry.

The records are copied under `out/thesis/etcd/recovery-{sync,bounded,jitter,backoff,drop}-q1500/`.

## E-12 — Cluster (world K, 64 MiB, etcd-defrag CronJob)

**Thesis:** §EtcdCluster, Figure `fig:EtcdStory`: world K shows the cycle at 93 writes/s and a 20 000-write burst over 30 s; the run lasts 31 minutes, boundary 62/s, queue grows to 45 000 writes, alarm up in 95 % of samples. Not runnable here; see `k8s/THESIS.md` §etcd.

The bounded-queue arm (cell `world-k-r93-queue3000-burst`) is the same 93 writes/s and 20 000-write burst with `-queue-cap 3000`; its two runs are in `out/thesis/etcd/rerun-3.7.2/story-driver.log`.

Figure data: `out/thesis/etcd/story/etcd-story.tex`; CSVs
`out/thesis/etcd/story/story-1-93w-20000b.csv` and
`control-1-93w-0b.csv`. The figure's x axis ends at 1 860 s, i.e. 31 minutes.

---

# 3. raft — leader leases under sustained delay

Source: `thesis/writing/first-draft/chapters/raft_case_study.tex`; bench detail:
`spotlight/raft/README.md`.

The driver is `TestLeaseBoundary`. The world is `LB_*`, the delay is the `slowlink` profile scaled
by `DSTDOSE`, and the profile is overridden to "every write, open-ended, anchored at drive":

```sh
RAFT_LOG=WARN DSTDOSE=0.512 DSTRATE=1000 DSTANCHOR=drive DSTWINDOW=1,0 \
LB_CELL=DEF-d256 LB_DELAY=256 LB_HB=1000 LB_EL=1000 LB_CM=10 LB_LEASE=500 LB_NODES=3 LB_CMDS=50 \
  go tool godes bench raft -faults slowlink -seed 1 -budget 200s \
  -record out/thesis/raft/def-d256 -- -run '^TestLeaseBoundary$' -timeout 260s
```

`RAFT_LOG=WARN` is required for the resignation count and the contact age: without it the
`BOUNDARY` line still reports `applied`/`changes`, but `lease_down=0` and `max_contact_age_ms=0`
because raft's log line is not captured.

Read the `BOUNDARY` line: `applied=/`, `changes=`, `lease_down=`, `stale_term=`,
`max_contact_age_ms=`. The matched control is the same command with `-faults quiet` and no
`DSTDOSE`.

## R-01 — The boundary at the default timings (lease 500)

**Thesis:** §RaftBoundary: 256 ms first gives no service; 254 ms serves all 50 in every run. At
250 ms the sustained 20-process curve still serves only 62–77 of 100, so "absorbed" is not "no
loss".

| cell | `LB_DELAY` | `DSTDOSE` | expected |
|---|---|---|---|
| `DEF-d248` | 248 | 0.496 | 50/50 in every run |
| `DEF-d250` | 250 | 0.500 | 50/50 in every run |
| `DEF-d252` | 252 | 0.504 | 50/50 in every run |
| `DEF-d254` | 254 | 0.508 | 50/50 in every run |
| `DEF-d256` | 256 | 0.512 | 1/50, 8 lease resignations, contact age 510.0 ms |
| `DEF-d258` | 258 | 0.516 | 1/50 |
| `DEF-d260` | 260 | 0.520 | 1/50, 8 lease resignations |
| `DEF-d262` | 262 | 0.524 | 1/50 |

## R-08 — Cluster cells

**Thesis:** Table `tab:RaftVenues`: 250 ms each way full service 3/5, 260 ms full service 3/5,
516 ms one-way no service 5/5, lease 25 at 12/14/16 ms, contact age 500.7–520.5 ms. See
`k8s/THESIS.md` §raft.

---

# 4. Tasqueue — further findings

Source: ch. 6 §6.3 §ff-tasqueue; bench detail: `spotlight/tasqueue/README.md`.

## Q-01 — A job for an unregistered task is destroyed

**Thesis:** §ff-tasqueue and `sec:neg-tasqueue-unroutable`: six jobs, five complete, the sixth is
dispatched, no handler runs, the broker holds nothing, the stored status stays `queued`, and the
failure/drop/queue counters all read zero.

```sh
TQ_PINS=unroutable=1,timeout_ms=0,drain_ms=2000 \
  go tool godes bench tasqueue -seed 42 -record out/thesis/tasqueue/unroutable \
  -- -run '^TestBenchFinding$' -timeout 5m
```

The check `unroutable_task_resolved` is expected to **FAIL** (that is the finding). The detail
carries `dispatched=true handler_entries=0 queued_at_end=false`.

## Q-02 — A panicking handler ends the process

**Thesis:** `sec:neg-tasqueue-panic`: one panic in a handler, no recover, process exit status 2;
the retry policy never sees an attempt.

```sh
go tool godes bench tasqueue -record out/thesis/tasqueue/panic \
  -- -run '^TestHandlerPanicKillsTheProcess$' -timeout 5m
```

The oracle line is `exit=2` and the stack names `execJob()`.

---

# 5. What is deliberately absent

| item | why |
|---|---|
| Temporal cluster congestion/timeout loop | needs a cluster; catalogued in `k8s/THESIS.md` |
| etcd/raft cluster cells | no cluster in this environment; catalogued in `k8s/THESIS.md` |
| 480-run raft tipping grid, 300-run etcd queue grid, 72-run Temporal latch map | the commands reproduce them; running every rung is a campaign, not a cell. The report states which cells were re-run |
