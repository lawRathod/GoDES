---
title: "Example: the Temporal bench"
linkTitle: "Temporal bench"
description: "The Temporal bench: the real Temporal server and Go SDK on a virtual clock. The single-node and six-node layouts, the zombie storm measured against its aware control, congestion world A (slower recovery, not metastable), the multinode fault cells and the shared SQLite limit."
type: docs
weight: 4
---

The Temporal bench hosts a real Temporal server (`go.temporal.io/server` v1.32.0) and the Go SDK
(`go.temporal.io/sdk` v1.44.0) in one process inside a `synctest` bubble, on our virtual clock and
simulated network. A worker offers workflows to the server; each workflow runs activities against a
downstream service whose latency grows with the number of in-flight calls.

The bench is its own module and needs the `integration` build tag, which the registered `temporal`
entry supplies. The cold first build takes 14 to 26 minutes; a warm cell takes seconds to minutes
depending on the virtual horizon. Reserve memory: a 690 s world at 1 s sampling used about 6 GB and
was OOM-killed on a 7 GB machine; use `TEMPORAL_SAMPLE_MS` to bound it.

## The two layouts

**Single node (default).** All four Temporal services — frontend, history, matching and the internal
worker service — run in one `temporal.NewServer` on the `temporal-server` node. The SDK worker is on
`temporal-worker`. The embedded SQLite database lives in the harness process. Two simulated nodes.

**Multi node.** `TEMPORAL_PINS=layout=multi` starts one server per service over Temporal's static
host map, each on its own simulated node:

| Node | Service |
|---|---|
| `temporal-frontend` | Frontend |
| `temporal-history` | History |
| `temporal-matching` | Matching |
| `temporal-internal-worker` | Internal worker service |
| `temporal-worker` | SDK worker |
| `temporal-downstream` | Downstream activity service |

Six simulated nodes. The servers still share the harness process and **one embedded SQLite
database**: SQLite has no network form, and a per-node mount cannot be shared. A crash or pause of a
service node stops and restarts that service's goroutines over the same store; it does not roll back
or freeze the database. This is a stated limit, not a hidden one; see
[Limits](../learn/limits.md#multi-node-temporal).

```sh
TEMPORAL_PINS=layout=multi go tool godes bench temporal -seed 1 \
  -- -run '^TestBenchMultiNode$' -timeout 15m
```

## Run the zombie storm

The showcase is a 195 s cell with exponential arrivals (Poisson) and exponential service times. The
armed activity ignores cancellation and keeps its downstream slot after its attempt times out; the
aware activity stops at its deadline. The pair is the comparison.

```sh
go tool godes sweep -spec bench/temporal/experiments/zombie/storm.json
go tool godes view out/showcase/temporal-zombie-storm
```

Measured on seed 1 (2026-12-14), the pair separates:

| Arm | Result |
|---|---|
| zombie (armed) | 154 started, 99 completed, **55 still running after the 20 s drain**; 49 activity tasks scheduled and not started; matching backlog 48 at the last sample |
| aware (control) | 154 started, **154 completed**, 0 still running; matching backlog 0 |

The armed cell fails `all_runs_finished`, `system_drained` and `no_execution_left_open`. The
`all_runs_finished` detail also says the drain hit its ceiling, so read the scheduled-activity and
backlog evidence, not only the count: the aware control in the same world finishes every workflow.
The test `no_wedge` passes for both: the goroutines left after the body returned are teardown leaks
of the dependency, not a live stall.

The sweep reports both cells as valid records. The armed shape carries no fault schedule, so it is
a quiet arm: its `FAIL` fails the test and the cell exits 1. It is a finding cell.

## Congestion world A

World A is the thesis congestion world: Poisson arrivals, fixed service times, StartToClose doubled
to 20.8 s at load 0.70 (`every_ms=714`), 690 s of offering, open loop. Armed is the zombie activity
with a 15 s slowdown at 30 s; aware stops at its deadline; control is the zombie world with no
trigger.

```sh
go tool godes sweep -spec bench/temporal/experiments/congestion/world-a.json
go tool godes view out/thesis/temporal-congestion-world-a
```

**Measured on seeds 1–3, world A is slower to recover, not metastable:**

- Backlog at the 690 s load stop: armed 109/37/48, aware 77/33/37, control 50/0/14. The armed arm is
  highest on every seed.
- Over the last 300 s under load, the linear fit is armed +0.04/−0.08/−0.02, aware
  +0.04/−0.08/−0.03 and control +0.04/−0.06/+0.00 backlog/s. Only seed 1 rises, and all three arms
  rise at nearly the same rate there.
- The 20 s drain leaves armed 69, aware 53 and control 21 and settles none of them.
- A 600 s drain diagnostic (seed 1, 5 s sampling) reaches backlog 0 at 766 s (armed, 76 s after the
  load stops), 751 s (aware, 61 s) and 731 s (control, 41 s), with every check passing.

The 20 s drain is kept for comparability with the thesis; the under-load backlog and its slope are
the evidence, and the 600 s diagnostic states the end state. The spec note holds the same numbers.

`world-a-exp-service.json` adds exponential service times. It is a finding cell, not the thesis
claim: with mean service 8 s and StartToClose 20.8 s, about 7.4% of calls exceed the deadline, so
server timeouts and zombie retries can start a loop with no trigger at all.

## The multinode cells

Each spec runs the six-node layout for seeds 1–3 and asks whether every acknowledged workflow
finishes, no activity side effect runs twice, and no execution is left open.

| Spec | Fault |
|---|---|
| `multinode/crash-matching.json` | `crash.process` of matching at drive+2 s, restart at drive+5 s over the shared store |
| `multinode/partition-history-matching.json` | History's writes to matching dropped for 15 s during the storm |
| `multinode/reset-history-matching.json` | Established history ↔ matching links reset at 40 s |
| `multinode/stall-history-matching.json` | History → matching delayed by 20 s from 40 s to 55 s |
| `multinode/pause-history.json` | History paused for 20 s, ten times its pinned `acquireShardInterval` |
| `multinode/pct2.json` | `pct:2` with 100,000 steps on the multi-node default |

```sh
go tool godes sweep -spec bench/temporal/experiments/multinode/crash-matching.json
```

The partition, reset and stall specs use `store=disk` because the in-memory shared-cache database
plus four services' metric captures exceeded the 8 GiB orb at that length; the state samples are 1 s
apart for the same reason. The store is still one database in the harness.

The evaluation found no invariant violation in these cells. Pausing history refuses new starts,
which is an expected outage. A partition (seed 3) and a stall (seed 1) left one workflow unfinished
at the 240 s drain; both finish with a 600 s drain. All 24 evaluation records replayed on the first
attempt.

## Pins and windows

`TEMPORAL_PINS` is a comma-separated key list. The keys used by the specs above include:

| Key | Meaning |
|---|---|
| `layout` | `single` (default) or `multi`. |
| `workload` | `downstream` for the zombie activities, or `charge` for the multinode cells. |
| `every_ms` | Mean inter-arrival gap; the load axis. |
| `arrivals` | `poisson` for exponential gaps. |
| `act_conc`, `stc_ms` | Activity concurrency and StartToClose timeout. |
| `ds_c`, `ds_l0_ms`, `ds_growth` | Downstream slots, base service time and queue growth. |
| `ds_slow_at_ms`, `ds_slow_ms`, `ds_slow_factor` | The trigger window and slowdown. |
| `ds_variant` | `zombie` (ignores cancellation) or `aware` (stops at the deadline). |
| `ds_service` | `exp` for exponential service times. |
| `store` | `disk` for the file-backed store. |
| `vocabulary`, `ops` | The charge workload's operation set and count. |
| `dc_history.acquireShardInterval` | A dynamic-config override, used by the pause cell. |

`TEMPORAL_RUN_MS` and `TEMPORAL_DRAIN_MS` bound the offering and drain windows;
`TEMPORAL_BUDGET_MS` is the wall budget; `TEMPORAL_SAMPLE_MS` is the state sample interval;
`TEMPORAL_ZOMBIE_EXP` names the record's experiment directory. These are declared in the bench's
`Env`, captured outside the bubble, recorded and restored by replay.

`-pin` and `-pinfile` do not reach Temporal; use `TEMPORAL_PINS`.

## What this run does not claim

- The clock and network are simulated. A latency or timeout is the declared world.
- The SQLite store is shared in the harness; a service crash is not a database crash.
- A 690 s world can take many minutes of wall time and gigabytes of memory.
- The storm's armed/aware pair is one seed unless the spec names more; read the record for the arm
  you quote.
- `NA` is not a pass. A check with no evidence says so.

## Next

- [Benchmarks and experiments](../guides/benchmarks-and-experiments.md): every spec and how to run it.
- [The etcd bench](etcd.md): the other real-system example.
- [Limits](../learn/limits.md): the shared store and the other known limits.
