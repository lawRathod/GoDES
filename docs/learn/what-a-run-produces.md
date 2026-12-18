---
title: "What a run produces"
type: docs
weight: 2
---

Every run with `-record <root>` leaves one folder with three files. `godes view` adds a fourth:

```text
<root>/<bench>/<exp>/<stamp>-s<seed>/
  record.json       what ran, what was measured, and the verdict
  timeline.ndjson   per-node activity every 100 ms of virtual time, plus events
  trace.events      the schedule trace replay compares
  view.html         written by `go tool godes view`
```

`<exp>` is the bench's experiment name, or the fault profile when it declares none. A second run
never overwrites the first, because the stamp differs.

The examples below come from `go tool godes bench kvstore -seed 1 -record out`. The field-by-field
list is in the [CLI reference](../reference/cli.md#4-the-record-and-the-run-line).

## Did it pass?

`checks` holds each check's name, state and a one-line reason. A state is `PASS`, `FAIL` or `NA`.
`NA` means the check had no evidence, and it is not a pass. `outcome` says whether the run finished
(`ran`) or stopped early (`setup-failed`, `run-failed`, `wedged`, `budget-aborted` and others).
`fingerprint` digests the check names, their states and the bench's `envelope`, so two runs with the
same fingerprint reached the same verdict.

```text
outcome:     ran
fingerprint: 6d1c1b746c58ed4d
checks:      NA   acked_writes_survive
             PASS single_leader
             PASS requests_resolved
             NA   expired_work_bounded
             NA   goodput_recovers
             ...
```

`regime` is the regime channel's verdict: which metrics moved away from their baseline, whether
they came back, and how long recovery took.

## What world ran?

| Field | What it tells you |
|---|---|
| `seed`, `arm`, `profile` | Which cell this is. |
| `world`, `describe` | The knobs the seed drew, and a one-line summary such as `nodes=3 rate=20/s service=10ms queue=16/1w`. |
| `pinned` | Knobs you forced with `-pin`. |
| `nodes` | Each simulated node's identity: hostname, pid, uid/gid, NumCPU, memory, time zone. |
| `sched` | The scheduler policy (`fifo`, `seeded`, `lifo`, `priority`, `pct`), the P count and async preemption. |
| `faults` | Faults declared, reached and fired, per plane and per targeted fault. A fault that never fired shows up here. |

## What happened over time?

`series` holds the bench's own measurements, each with a unit and a point every sample step. The
kvstore bench records `offered`, `goodput`, `backlog`, `retries`, `p99_ms`, `queue_depth` and five
more. `phases` marks named windows such as `burst`, and `story` picks the lanes `godes view` shows
first. `details` is any extra measurement the bench chose to keep.

`timeline.ndjson` comes from GoDES itself, so every bench has one, even a bench that records no
series. It starts with a `meta` line, then has one `sample` line per node per 100 ms:

```json
{"type": "sample", "at_ms": 3700, "node": "n1",
 "cpu_busy_ms": 0.394, "messages": 4, "bytes": 280, "dials": 4,
 "links": [{"link": "client-to-127.0.0.1:7102 -> server-127.0.0.1:7102",
            "messages": 2, "bytes": 140}, ...],
 "runnable": 2, "blocked": {"chan": 1, "select": 4}, "timers_fired": 31}
```

(The file has one object per line. This one is wrapped and trimmed to fit.)

A sample can also carry `drops`, `resets` and `fsyncs`. `blocked` counts parked goroutines by what
they wait on: `chan`, `select`, `mutex`, `net`, `timer` or `other`. `runnable` is the highest count
during the step. `event` lines mark fault windows, crashes, restarts, pauses and phase boundaries:

```json
{"type": "event", "at_ms": 2000, "kind": "crash",
 "name": "fault/node/crash.host", "site": "node",
 "fault": "crash.host", "end_ms": 2400}
```

The timeline stops at the run's end or at 200 s of virtual time, whichever comes first.

## What did the machine look like?

- `cpu` is a cost model, not a measurement. It counts dispatches, syscalls, bytes and messages per
  node and turns them into busy time, idle time and `util_pct`, with a 100 ms series.
- `network` has per-link message and byte counts, a 100 ms traffic series, and `bypasses`, the
  number of addresses that escaped the simulated network. It must be zero for the run to mean
  anything.
- `vfs` lists the nodes with a mounted simulated disk, path calls that reached the host disk
  (`vfs_bypass`), and `/proc/self` reads that were refused.
- `syscalls` counts raw syscalls the seam did not virtualise. `-strict` fails the run when any
  appear.
- `clocks` shows each node's clock offset, steps and drift. It is present only when a clock fault
  targets a node.

## Did it get stuck?

`wedge` is present only when the run stopped making progress. Either every goroutine was blocked
with no timer pending (`deadlock`), or the wall budget ran out (`budget`). For each node, it lists
the stuck goroutines: what each waits on, where it is parked, since when in virtual time, and the
`go` statement that started it. `teardown_leaks` uses the same format for goroutines still parked
after the test body returned. Those don't fail the run.

## Can it be reproduced?

`commit`, `dirty`, `toolchain`, `tags`, `overlay` and `xsys` identify the build. `inputs` records
everything a rerun needs: the command, package, seed, pins, declared environment, scheduler,
resolved fault schedule, node declarations and trace digest. `go tool godes replay record.json`
reruns it in a fresh process and checks that the fingerprint and trace digest match. A different
build is refused before anything runs. If they don't match, replay names the first event where the
two runs diverged, using `trace.events`. `go tool godes shrink` uses the same inputs to shrink a
failing run's fault schedule.

## What the fingerprint ignores

The fingerprint and the trace digest decide whether two runs agree. `timeline.ndjson`, the `cpu`
block, wall-clock times (`at`, `wall_ms`) and the address-space part of `syscalls` are left out of
both. They are evidence for a reader, not part of the run's identity.
