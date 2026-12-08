---
description: "The Temporal example bench: the real Temporal server and Go SDK on a virtual clock. Command, measured time and memory, how to read the record, and an armed run against its control."
---

# Example: the Temporal bench

The Temporal bench hosts a real Temporal server (`go.temporal.io/server` v1.32.0) and the Go SDK
(`go.temporal.io/sdk` v1.44.0) in one process inside a `synctest` bubble on a virtual clock and
simulated network. A worker offers workflows to the server; each workflow runs one activity against a
downstream service whose latency grows with the number of in-flight calls, and the record carries
what the server and the client saw.

**What you will learn from this page**

- how a real Temporal server, SDK and worker are hosted;
- how a cell is pinned with `TEMPORAL_PINS`;
- how to read the checks and the record a run writes;
- how to compare an armed run against its control.

## Before you run

Go **1.27.3** and the generated runtime overlay are required; a stock clone has neither. Run
`go tool godes overlay gen` once and check it with `go tool godes overlay verify`; the full setup is
in [Install and check](../get-started/install.md).

This host exposes 16 vCPUs but is capped at 4 CPUs, with 9.7 GiB of RAM and an 8 GiB memory cgroup.
The cold first run took **25:52.67**, almost all of it compiling and linking Temporal; later runs
reuse the cache. A warm run took **37.54 s** for the whole command and **12.32 s** in the test, and
peaked at **2,223,840 KB** RSS. Reserve 4 GB and run one Temporal cell at a time.

`TEMPORAL_PINS` must be set or `TestBenchZombie` skips. `TEMPORAL_RUN_MS` and `TEMPORAL_DRAIN_MS`
bound the offering and drain windows, `TEMPORAL_BUDGET_MS` bounds the wall clock, and
`TEMPORAL_ZOMBIE_EXP` names the record directory.

## Run the armed cell

The cell offers one workflow every 2 s: with an 8 s base service time and 16 activity slots, the load
is `8000 / (2000 × 16) = 0.25`. Each workflow calls a downstream with 14 slots. From 30 s to 45 s its
service time is tripled, and above 14 in-flight calls it also grows with the queue. StartToClose is
10.4 s, below the slowed service time, so an attempt that overlaps the trigger times out while its
call keeps the downstream slot.

```sh
TEMPORAL_RUN_MS=195000 TEMPORAL_DRAIN_MS=20000 TEMPORAL_BUDGET_MS=600000 \
TEMPORAL_PINS="workload=downstream,every_ms=2000,act_conc=16,stc_ms=10400,ds_c=14,ds_l0_ms=8000,ds_slow_at_ms=30000,ds_slow_ms=15000" \
TEMPORAL_ZOMBIE_EXP=latch-z025 \
  go tool godes bench temporal -seed 1 -record out/temporal/latch-z025 \
  -- -run '^TestBenchZombie$' -timeout 10m
```

Output, trimmed of the `pinned=` and per-deadline fields:

```text
BENCH temporal@seed1 arm=quiet profile=quiet checks=pass:7 fail:3 na:4 workload=downstream every_ms=2000 activity_ms=8000 ops=2 vocabulary=all ds=zombie/c14/l0_8000ms/growth_3.0/slow_at_30000ms_for_15000ms_x3.0 ... act_conc=16 wft_conc=0 pollers=0 history_shards=4 sticky_s2s_ms=0 stc_ms=10400 worker_up transport=sim started=101 completed=21 failed=0 unfinished=80 rejected=0 max_op_ms=9839
```

The command exits 1: the cell ran and wrote its record, then three checks failed because the work did
not drain. That is the finding, not a broken bench. `TEMPORAL_DRAIN_MS=20000` is longer than the 5 s
default: the last arrival is at 194.1 s with an 8 s activity, so a 5 s drain would end before it
finishes and even the control would fail `all_runs_finished`.

## Read the result

The record is at `out/temporal/latch-z025/temporal/latch-z025/<stamp>-s1/record.json`. Fourteen checks run; three fail, four are `NA`, and `downstream_trigger_engaged` passes: the trigger delayed 10 requests over `[30000 ms, 45000 ms)`.

```sh
f=$(find out/temporal/latch-z025 -name record.json)
jq -r '.checks[] | select(.state!="PASS") | "\(.state) \(.name)"' "$f"
```

```text
FAIL all_runs_finished
FAIL system_drained
NA no_duplicate_charge
NA no_duplicate_attempt
FAIL no_execution_left_open
NA no_overlapping_executions
NA fault_delivered_the_dose
```

The `details` fields that matter are the downstream's counters and the end state:

```sh
jq -r '(.details.downstream | [.attempts,.goodput,.discarded,.retries,.requests,.peak_in_flight]), ([.details.started,.details.completed,.details.unfinished,.details.backlog_at_end]) | @tsv' "$f"
```

```text
249	21	212	157	249	16
101	21	80	61
```

249 attempts produced 21 accepted results and 212 discards: the loop retries work that cannot finish. The last 100 s of the offering window completed nothing:

```sh
jq -r '[.details.downstream.windows[] | select(.start_ms>=95000 and .start_ms<195000)] | "goodput=\(map(.goodput)|add) throughput=\(map(.throughput)|add) max_in_flight=\(map(.in_flight_max)|max)"' "$f"
```

```text
goodput=0 throughput=136 max_in_flight=16
```

`series` has 14 named series with 1,910 points each; plot `goodput`, `throughput`, `backlog`, `downstream_inflight` and `zombie_slots`, and filter by `at_ms` (the last point is at 196.1 s).

## Vary it

These `TEMPORAL_PINS` keys change this cell; each is parsed by `PinsFromEnv` in `spotlight/temporal/config.go` and listed in [Reference](../reference/cli.md):

| key | meaning | here | why |
|---|---|---|---|
| `every_ms` | arrival gap; load = `ds_l0_ms` / (`every_ms` × `act_conc`) | 2000 (0.25) | the load this cell runs at |
| `ds_slow_at_ms`, `ds_slow_ms` | trigger start and length | 30000, 15000 | remove both for the control |
| `act_conc` | activity slots | 16 | more slots than the downstream's 14, so calls queue |
| `stc_ms` | activity StartToClose | 10400 | below the slowed service time, so attempts time out |

The verified variation is the control: the same command with the trigger removed.

```sh
TEMPORAL_RUN_MS=195000 TEMPORAL_DRAIN_MS=20000 TEMPORAL_BUDGET_MS=600000 \
TEMPORAL_PINS="workload=downstream,every_ms=2000,act_conc=16,stc_ms=10400,ds_c=14,ds_l0_ms=8000" \
TEMPORAL_ZOMBIE_EXP=ctrl-base025 \
  go tool godes bench temporal -seed 1 -record out/temporal/ctrl-base025 \
  -- -run '^TestBenchZombie$' -timeout 10m
```

The two records side by side:

```sh
for c in ctrl-base025 latch-z025; do f=$(find out/temporal/$c -name record.json); jq -r --arg c "$c" '[$c,.details.started,.details.completed,.details.unfinished,.details.backlog_at_end,([.checks[].state]|"FAIL=\(map(select(.=="FAIL"))|length) NA=\(map(select(.=="NA"))|length) PASS=\(map(select(.=="PASS"))|length)")]|@tsv' "$f"; done
```

```text
ctrl-base025	101	101	0	0	FAIL=0 NA=5 PASS=9
latch-z025	101	21	80	61	FAIL=3 NA=4 PASS=7
```

## What this run shows

- The slowdown triples the downstream's 8 s service time; with 16 activity slots and a 10.4 s StartToClose, attempts that overlap it time out and are retried.
- The timed-out activity keeps its downstream slot until the call returns, so the retry loop outlives the 15 s trigger.
- The armed run served 21 of 101 workflows and left 80 unfinished, 61 queued at the end; the control served 101 of 101 and left none.
- The downstream saw 249 attempts for 21 accepted results, 212 discards and a peak of 16 calls in flight; from 95 s to 195 s its goodput was 0.
- A 20 s drain still ended with work in flight, so the run's checks report the backlog instead of calling it drained.

## Adapting this to your system

- **Build** starts the server, the worker, the caller and the downstream in one process. In your bench, this is the code that starts your service and returns the handle `Drive` and `Checks` use.
- **Drive** offers arrivals for the run window and then drains. In your bench, this is the workload you offer and the trigger you want to observe.
- **Checks** compare the client's view with the server's and look for duplicates, open executions and an undrained queue. In your bench, these are the invariants you can state after `Drive`.
- **World/pins** (`TEMPORAL_PINS`) holds `every_ms`, `act_conc`, `stc_ms` and the downstream's `ds_*` fields. In your bench, this is the struct a seed draws and your pin parser fills.

[Write a bench](../get-started/bench.md) builds the same four pieces in a module of your own;
[the bench standard](../learn/writing-benches.md) states the contract each one must meet.

## Gotchas

- **`TEMPORAL_PINS` unset skips the test.** `TestBenchZombie` needs the pins above; without them it skips rather than running a different cell.
- **A failing cell exits 1.** `all_runs_finished`, `system_drained` and `no_execution_left_open` fail because 80 workflows are still queued. The record is written and the run is valid; do not add `|| true` and call it a pass.
- **`arm=quiet` does not mean no trigger.** The arm is quiet because no fault schedule is armed; the downstream slowdown is a world pin. `downstream_trigger_engaged` is the check that proves the trigger fired.
- **The drain-end backlog moves between runs.** It was 58 on the cold run and 61 on the warm one, while started/completed/unfinished stayed 101/21/80. Read it as a sample, not a fingerprint.

For the vocabulary (world, arm, record, check) see [How GoDES works](../learn/how-it-works.md); the
driver table and `DST_*` defaults are in [Reference](../reference/cli.md); what a run does not claim
is in [Limits](../learn/limits.md).
