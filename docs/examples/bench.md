---
title: "Example: the kvstore tour"
linkTitle: "The kvstore tour"
description: "The kvstore example: run the 3-node replicated store, read its record and timeline, view a run, arm a planted bug, sweep an atlas, shrink and replay a failure. The detailed tour, commands and checks live in examples/kvstore/README.md."
type: docs
weight: 1
---

`examples/kvstore` is the showcase. It is a three-node replicated key-value store over TCP, with a
lease-elected leader, a write-ahead log on each node's mounted simulated disk, and an open-loop
client with retries. It uses only the Go standard library and runs in under a second once built.

The example is a template: copy the shape, replace the system, keep the checks. The full tour,
including every bug's mechanism, command and check, is
[`examples/kvstore/README.md`](https://github.com/lawRathod/GoDES/blob/main/examples/kvstore/README.md).
This page is the short path through it.

## Run it

```sh
go tool godes bench kvstore -seed 1
```

```text
BENCH kvstore@seed1 arm=quiet profile=quiet checks=pass:2 fail:0 na:5 nodes=3 rate=20/s offer=20000ms horizon=30000ms burst=0@8000ms/2000ms service=10ms queue=16/1w slo=100ms ttl=2000ms retry=500ms bugs=off fault=none
CHECK kvstore@seed1 acked_writes_survive NA this arm had no crash or restart, so there is no durability boundary to judge
```

The clean world has three named nodes, 20 arrivals/s for 20 s, a 30 s horizon and a 10 ms service
time. The arm passes `single_leader` and `requests_resolved`; the durability, expiry, recovery, dose
and pct checks recuse with `NA`.

The same system also has a plain `godes.Run` entry point:

```sh
go tool godes test ./examples/kvstore -run '^TestGodes$' -seed 1
```

and an ordinary unit test that runs the checks' failing controls with no overlay:

```sh
go test ./examples/kvstore
```

## The five bugs

Every bug is off by default, so an unpinned run is the control. Each pin is the whole switch; the
scenario makes it observable, and its named check fails. The clean control for each cell passes.
The queue bug has two intended failures: its work bound and its recovery check.

| Pin | What it breaks | Check |
|---|---|---|
| `bug_dir_fsync=true` | skips the directory fsync on a fresh log, so `crash.host` can leave the data with no durable name | `acked_writes_survive` |
| `bug_lease_clock=true` | stores the lease deadline in wall-clock milliseconds; a clock step lets two leadership intervals overlap | `single_leader` |
| `bug_retry_backoff=true` | retries with no delay, so the apply queue stays full after the burst ends | `goodput_recovers` |
| `bug_queue_zombie=true` | workers keep expired work and the admission queue becomes unbounded | `expired_work_bounded`, `goodput_recovers` |
| `bug_race=true` | writes a terminal outcome without the lock that serialises check-and-act | `requests_resolved` |

Arm one from the command line:

```sh
go tool godes bench kvstore -seed 1 \
  -pin bug_retry_backoff=true -pin burst_requests=100 -run '^TestBench$'
```

This cell has no fault schedule (the bug and burst are pins), so it is a quiet arm: the failing
check also fails the Go test and the command exits 1. That is the finding.

Dedicated entry points exist for each cell (`^TestBenchCrash$`, `^TestBenchClock$`,
`^TestBenchQueue$`, `^TestBenchStorm$`, `^TestBenchQueueStorm$`, `^TestBenchRace$`). The exact
commands and the measured behaviour of each cell are in
[the example README](https://github.com/lawRathod/GoDES/blob/main/examples/kvstore/README.md#the-five-bugs).

## Read the record

[What a run produces](../learn/what-a-run-produces.md) explains every file and block a run leaves.

```sh
go tool godes bench kvstore -seed 1 -record out/kvstore
f=$(find out/kvstore -name record.json | head -1)
jq -r '"verdicts: \([.checks[] | "\(.state) \(.name)"] | join(", "))",
       "series: \(.series | map(.name) | join(" "))",
       "nodes: \(.nodes | map(.name) | join(" "))",
       "trace: \(.inputs.trace.events) events"' "$f"
```

```text
verdicts: NA acked_writes_survive, PASS single_leader, PASS requests_resolved, NA expired_work_bounded, NA goodput_recovers, NA fault_delivered_the_dose, NA pct_change_points_reached
series: applied backlog expired_work goodput leader offered p99_ms queue_depth queue_wait_p99_ms retries
nodes: n1 n2 n3
trace: 136324 events
```

The row also says what the seed drew (`world`), the scheduler and process count (`sched`), the
per-node identity (`nodes`), the simulated disk's account (`vfs`), the CPU ledger (`cpu`), and the
`inputs` block replay reads: target, working directory, pins, environment, scheduler, fault
schedule, node declarations, build identity and trace digest.

Beside `record.json`:

- `timeline.ndjson` has a meta line and one sample per node per 100 ms of virtual time. A sample
  carries `cpu_busy_ms`, transport `messages`/`bytes`/`drops` (and `links` detail), `dials`,
  `resets`, `fsyncs`, `runnable`, `blocked` by wait reason, and `timers_fired`. Event lines carry
  fault windows, crashes, restarts, pauses and phase boundaries.
- `trace.events` keeps the schedule trace that replay compares.

`go tool godes record check out/kvstore` validates the rows: checks, fingerprint, series or a stated
`"samples": "n/a: <reason>"`, and a unit per series measure.

## View it

```sh
go tool godes view "$f"
```

`view` writes a self-contained `view.html` beside the record. The page draws:

- per-node swimlanes from `timeline.ndjson`, with fault, crash, pause and phase shading;
- a Details lane per node that stacks `blocked` by wait reason and draws the `runnable` maximum and
  timers fired;
- every record series with its unit, and a quiet control faintly underneath when `-control` names
  one;
- a compact story panel (offered, goodput, backlog, retries, p99, and the bench's own lanes), with
  rate lanes as 5 s means;
- a phase portrait when the record has `offered` and `goodput`, clipped to the before/after branch
  range by default.

The story panel labels the post-window state `stuck` when goodput is zero and `degraded` otherwise,
using the declared phase name.

For screenshots of these views from the kvstore cells, each with the command that rebuilds it, see
[What a run looks like](kvstore-views.md).

## Sweep an atlas

A sweep spec is seeds × fault profiles × pin sets × scheduler policies. Every cell is one process
and one record; a cell is skipped only when every expected arm is present and passes
`record check`.

```sh
go tool godes sweep -spec examples/kvstore/experiments/race-seeds.json
go tool godes view out/kvstore-race-seeds
```

`view` on a sweep root writes `atlas.html` and `atlas.json`: one axis (the strongest varying
trigger-like world key or pin, or `-axis`) against seed, each cell coloured recovered, late, stuck
or failed check, and each linking to that run's page.

The race cell is the seed-exploration demo, not a PCT demo. The `race-seeds` spec runs FIFO over
seeds 1–10 with the race pin on and off; seed 5 doubles an outcome and every other race seed and
every control passes. `pct:2` with a 2,000,000-step budget did not find it in 100 seeds: its one
change point was 937,922 while the run made 89,136 scheduling decisions, so the point fell beyond
the run. That is a tuning note about PCT's guarantee, not a claim that PCT finds races.

The other kvstore specs are `tour.json` (each bug's clean and armed cell under `fifo` and `pct:2`),
`threshold.json` (the retry bug's burst-size threshold) and `queue-threshold.json` (queue capacity,
workers and client deadline). They all write under `out/`; see
[the example README](https://github.com/lawRathod/GoDES/blob/main/examples/kvstore/README.md#the-tour).

## Shrink and replay a failure

Use a failing record, not the clean control. The clock cell has the smallest schedule (one node
clock step):

```sh
go tool godes bench kvstore -seed 1 -run '^TestBenchClock$' -record out/kvstore/clock
rec=$(find out/kvstore/clock -name record.json | head -1)
go tool godes shrink "$rec"
go tool godes replay "$(dirname "$rec")/shrunk/record.json"
```

`shrink` keeps the record's command, seed, pins, environment and scheduler, and changes only the
resolved fault schedule. It drops faults, clears targets, lowers rates, counts, scales, offsets,
jitter and bandwidth, moves windows earlier and narrows them to the millisecond. A candidate is
accepted only when a full rerun has the same outcome and the same `FAIL` check names. The search
order is fixed, so two shrinks of one record agree. A schedule cannot shrink to zero faults: an
empty schedule is the quiet control, a different cell.

The accepted record, `shrink.json` and its timeline land in `<record dir>/shrunk` (or `-o`), and
`godes replay` reruns the smaller schedule.

## Determinism

`make check-kvstore` runs the clean and armed cells in three processes for each of seeds 1, 2 and 3,
plus the clean world under the `explatency` profile. It compares the canonical record digest, the
trace and the timeline. The armed cells are finding cells, so a check failure is expected; the
comparison is what must pass.

```sh
make check-kvstore
```

## Next

- [The example README](https://github.com/lawRathod/GoDES/blob/main/examples/kvstore/README.md): the whole tour.
- [Run your Go service](../get-started/bench.md): the test API on your own module.
- [Writing good benches](../learn/writing-benches.md): the bench contract.
