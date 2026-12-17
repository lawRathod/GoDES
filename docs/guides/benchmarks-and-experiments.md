---
title: "Benchmarks and experiments"
description: "Every sweep spec on main: kvstore tour and atlases, etcd showcase and T1 ladders, Temporal zombie storm, congestion and multinode cells. The sweep schema, how to run one, and how to read, view, replay and shrink its records."
type: docs
weight: 1
---

An experiment on main is a JSON sweep spec under a bench's `experiments/` directory, run by
`go tool godes sweep`. A spec names the benches, seeds, fault profiles, scheduler policies, pin
files and the shapes (pin and environment sets) to cross. Each cell runs in a new process and
writes its own record.

```sh
go tool godes sweep -spec path/to/spec.json
go tool godes view out/<spec's record root>
go tool godes record check out/<spec's record root>
```

A cell is skipped only when every expected arm is present and its record passes `record check`.
Otherwise it is rerun. The order is fixed — bench, pin set, profile (quiet first), policy (fifo
first), seed ascending — so two sweeps of one spec run the same cells in the same order.

## What is on main

### kvstore

| Spec | What it runs |
|---|---|
| `examples/kvstore/experiments/tour.json` | Each bug's clean and armed cell under `fifo` and `pct:2`, seeds 1–3 |
| `examples/kvstore/experiments/threshold.json` | The no-backoff retry bug's burst-size threshold, seeds 1–3 |
| `examples/kvstore/experiments/queue-threshold.json` | Queue capacity, worker count and client deadline, seeds 1–3 |
| `examples/kvstore/experiments/race-seeds.json` | FIFO over seeds 1–10 with the race pin on and off |

```sh
go tool godes sweep -spec examples/kvstore/experiments/tour.json
go tool godes view out/kvstore-tour
```

### etcd

| Spec | What it runs |
|---|---|
| `bench/etcd/experiments/showcase/metastable-pair.json` | The 3-member showcase's armed/control pair, seed 1 |
| `bench/etcd/experiments/showcase/metastable-threshold.json` | Burst sizes 0, 250, 500, 1,000 and 1,500 × seeds 1–3 |
| `bench/etcd/experiments/metastable/t1-2mib.json` | The 2 MiB T1 ladder: six rate/remedy cells × seeds 1–20 |
| `bench/etcd/experiments/metastable/t1-16mib.json` | The 16 MiB T1 ladder: sixteen cells × seeds 1–20 |
| `bench/etcd/experiments/recovery/storm.json` | The retry-discipline recovery experiment: sync, backoff and jitter |

```sh
go tool godes sweep -spec bench/etcd/experiments/showcase/metastable-pair.json
go tool godes sweep -spec bench/etcd/experiments/metastable/t1-2mib.json
```

The showcase pair takes about three and a half minutes of wall time; the T1 ladders are much
longer (20 seeds × up to sixteen shapes) and are meant for a quiet machine.

### Temporal

| Spec | What it runs |
|---|---|
| `bench/temporal/experiments/zombie/storm.json` | The thesis zombie storm: armed and aware, exponential arrivals and service, seed 1 |
| `bench/temporal/experiments/congestion/world-a.json` | Thesis world A: armed, aware and no-trigger control, seed 1 |
| `bench/temporal/experiments/congestion/world-a-exp-service.json` | World A with exponential service times as well; a finding cell |
| `bench/temporal/experiments/multinode/crash-matching.json` | `crash.process` of matching, restart over the shared store, seeds 1–3 |
| `bench/temporal/experiments/multinode/partition-history-matching.json` | Directed partition history → matching during the storm, seeds 1–3 |
| `bench/temporal/experiments/multinode/reset-history-matching.json` | Connection reset between history and matching, seeds 1–3 |
| `bench/temporal/experiments/multinode/stall-history-matching.json` | History → matching delayed by 20 s, seeds 1–3 |
| `bench/temporal/experiments/multinode/pause-history.json` | Pause the history service for 20 s, seeds 1–3 |
| `bench/temporal/experiments/multinode/pct2.json` | `pct:2` with 100,000 steps on the multi-node default, seeds 1–3 |

```sh
go tool godes sweep -spec bench/temporal/experiments/zombie/storm.json
go tool godes sweep -spec bench/temporal/experiments/congestion/world-a.json
```

A Temporal cell can be a 690 s virtual world; the spec's `budget` and `cell_timeout` are wall
bounds. Build once before a sweep and run one heavy cell at a time.

## Results measured on main

Only these results are stated here, and only where a record or a spec note holds the numbers.

- **etcd showcase, seed 1.** The 1,500-write burst leaves the state outlasting its trigger:
  `state_outlasts_the_trigger` fails, with 1,468 writes acknowledged late, 658 requests abandoned,
  backlog 654, the alarm clear for 0 ms and duty 0.551 over the last 300 s. The no-burst control
  passes: all 1,015 arrivals acknowledged inside the 500 ms deadline and backlog 0. Both rows are
  under `out/showcase/etcd-metastable`.
- **Temporal zombie storm, seed 1.** The armed zombie activity does not drain at the horizon while
  the aware activity does: 154 started, 99 completed and 55 still running after the 20 s drain for
  the zombie, versus 154 of 154 completed for the aware control. The armed row also has 49 activity
  tasks scheduled and not started and matching backlog 48; the control has backlog 0. The pair is
  the comparison, and the spec's note names the world.
- **Temporal congestion, world A.** With Poisson arrivals and fixed service times, the armed arm has
  the highest backlog at the 690 s load stop on seeds 1–3 (109/37/48 versus aware 77/33/37 and
  control 50/0/14). Over the last 300 s under load, only seed 1 rises, and all three arms rise at
  nearly the same rate. A 600 s drain diagnostic reaches backlog 0: armed at 766 s, aware at 751 s
  and control at 731 s, with every check passing. **World A is slower to recover, not metastable**;
  the 20 s drain is kept for comparability with the thesis. The spec note holds the full numbers.
- **etcd `member/` fsync.** The bootstrap crash cells show a single member losing the directory
  entry, refusing to restart and losing every acknowledged key, and a three-member cluster
  recovering through quorum. This is **unverified on a real filesystem** and is not a confirmed etcd
  bug; see [the etcd page](../examples/etcd.md#the-member-fsync-observation).

The thesis manifest's full etcd (77 cells) and Temporal (112 cells) sets are not ported to sweep
specs; only the specs above exist on main. [THESIS.md](https://github.com/lawRathod/GoDES/blob/main/THESIS.md)
states the exact reproduction tag and the remaining work.

## The sweep spec

A spec is one JSON object. Unknown fields are refused, and trailing JSON after the object is an
error.

```json
{
  "note": "what this sweep is for",
  "record": "out/my-sweep",
  "benches": ["kvstore"],
  "profiles": ["quiet"],
  "policies": ["fifo", "pct:2"],
  "pct_steps": 2000000,
  "seeds": "1-3",
  "pinfile": ["examples/kvstore/pins/tour.pins"],
  "pins": ["rate=20"],
  "shapes": [
    {"name": "clean", "pins": []},
    {"name": "armed", "pins": ["bug_race=true"], "env": {"MY_KNOB": "1"}}
  ],
  "env": {"GODES_EXPERIMENT": "my-experiment"},
  "run": "^TestBench$",
  "budget": "60s",
  "cell_timeout": "15m"
}
```

| Field | Meaning |
|---|---|
| `record` | Record root. Each run lands at `<record>/<bench>/<exp>/<stamp>-s<seed>/record.json`. |
| `benches` | Registered names or package directories. |
| `profiles` | Fault profiles. `quiet` is added when a fault is named. |
| `policies` | Scheduler policies. `pct:d` needs `pct_steps`. A spec naming `pct:K` without `pct_steps` is refused; `pct:K` is the old spelling and is now `randprio:K`. |
| `pct_steps` | pct:d's k-step budget. |
| `seeds` | `1`, `1-20` or `1,7,42`. |
| `pinfile` | Named worlds, applied in order. |
| `pins` | Pins applied to every cell; a shape's pins are applied on top. |
| `shapes` | Named pin/env sets. The cross product is the cells. |
| `env` | Environment for every cell. A declared name is captured and restored by replay. |
| `run` | `go test -run` selection; default `^TestBench$`. |
| `budget` | Per-run wall budget (`DSTBUDGET`). |
| `cell_timeout` | Kill a cell after this wall time; default 15m. |

The same axes can be named on the command line:

```sh
go tool godes sweep -bench kvstore -seeds 1-3 -profiles quiet -record out/kv
go tool godes sweep -bench kvstore -seeds 1-3 -policies fifo,pct:2 -pct-steps 2000000 -record out/kv
```

## Read, view, replay, shrink

```sh
go tool godes record check out/my-sweep
go tool godes view out/my-sweep
```

`view` on a sweep root writes `atlas.html` and `atlas.json`: one axis (the strongest varying
trigger-like world key or pin, or `-axis NAME`) against seed, each cell coloured recovered, late,
stuck or failed check, and each linking to its run's page.

A failing armed record can be replayed and shrunk:

```sh
rec=$(find out/my-sweep -name record.json -print -quit)
go tool godes replay "$rec"
go tool godes shrink "$rec"
go tool godes replay "$(dirname "$rec")/shrunk/record.json"
```

Replay reruns the recorded command once and compares the fingerprint and trace digest. Shrink
changes only the resolved fault schedule, accepting a candidate only when it fails the same checks.
The workload and seed never change.

`godes bench determinism` runs one cell in N separate processes and compares the canonical record
digest, the `SEAMTRACE` event streams and `timeline.ndjson` bytes:

```sh
go tool godes bench determinism kvstore -n 3 -seeds 1,2,3 -run '^TestBenchClean$' -budget 40s -record out/det
```

## Other experiment drivers

A few etcd drivers are tests selected by `GODES_EXPERIMENT`, not sweep specs: `churn`, `cluster`,
`disk`, `lease`, `lifecycle`, `metrics`, `peerdown`, `quota`, `recovery-bench`,
`metastable-bench`, `metastable-cluster` and `crash-bootstrap`. They print or assert their own
measurements. Run one through the registered bench:

```sh
GODES_EXPERIMENT=quota go tool godes bench etcd -record out/quota -- -run '^TestQuota$' -timeout 15m
```

## Next

- [etcd](../examples/etcd.md) and [Temporal](../examples/temporal.md): the systems and their findings.
- [CLI reference](../reference/cli.md): `sweep`, `view`, `replay`, `shrink` and `record check` in full.
- [The kvstore tour](../examples/bench.md): the five bugs and the atlases.
