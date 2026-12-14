---
description: "How a GoDES run works: seed, world, run and record; why the interleaving replays; scheduler policies; fault targeting and profiles; checks, controls and the record; view, replay and shrink."
---

# How GoDES works

GoDES runs a Go system on a virtual clock and a simulated network, declares faults at narrow seams,
and records what the checks concluded. The same source, overlay, cell and seed give the same checks
and fingerprint, so a rare interleaving becomes a seed you can run again.

## 1. Seed, world, run, record

```mermaid
flowchart LR
  S["seed"] --> W["world"]
  P["fault profile<br/>and node faults"] --> F["fault schedule"]
  S --> F
  W --> A{"arms"}
  F --> A
  A -->|"quiet"| Q["quiet run"]
  A -->|"armed"| AR["armed run"]
  AR --> CO["control run"]
  Q --> R["record.json<br/>timeline.ndjson"]
  AR --> R
  CO --> R
```

**Seed.** `-seed N` (the CLI sets `DSTSEED`) picks the run seed. When set, it replaces the bench's
seed list; otherwise the bench's own seeds run (seed 42 if it declares none). A seed draws the
world, the fault schedule and the seeded scheduler.

**World.** A bench's `World(seed)` function is pure; its JSON is recorded in `world`. A pin
(`-pin name=value`) forces one scalar knob. A test's world is whatever its code builds from the
seed; `godes test` has no pin flag, though a test may read a declared environment variable.

**Run.** One arm: install the schedule, enter a `synctest` bubble, build, drive, read checks,
stop, settle. A quiet profile writes one `quiet` row; an armed profile writes an `armed` row and a
`control` row.

**Record.** One JSON per arm at `<root>/<bench>/<exp>/<stamp>-s<seed>/record.json` (`exp` is the
bench's `Exp` or the profile). With a record root set, a refused, failed, wedged or budget-aborted
run still writes a row. Beside it are `timeline.ndjson` and `trace.events`.

## 2. Why the interleaving replays

`testing/synctest` gives the bubble virtual time and quiescence. It does not choose who runs next;
Go randomises the remaining scheduling decisions. The runtime overlay replaces each decision with a
pure function of the seed and the decision's address, and forces one processor and no asynchronous
preemption. `go tool godes test` and `go tool godes bench` build with the overlay and the
`dstseam`/`dstfault` tags.

The seed is the replay because a decision is addressable, not taken from a recorded stream. Replay
does not need two million recorded choices; it reruns the same inputs and verifies the trace digest.

**Scheduler policies.** `-sched` (or `Options.Sched`) selects:

| Policy | Rule |
|---|---|
| `fifo` (default) | Ready order. |
| `seeded` | A seeded choice, stable for a seed and different from FIFO. |
| `lifo` | Newest-ready goroutine first. |
| `priority` | The highest-class node runs first, from `NodePriority`; an unnamed node is class 0. |
| `randprio:K` | The older randomized-priority policy: a seeded class over K levels per goroutine plus one promotion/demotion draw with probability 1/K. |
| `pct:d` | Real PCT (Burckhardt et al., ASPLOS 2010). Each goroutine gets a seeded initial priority; the d−1 change points are drawn from [1, k], and at each point the goroutine the single P is about to run is demoted below every initial priority. `k` comes from `-pct-steps` and is never guessed. |

A pct run's `sched` block records the drawn change points and the actual step count.
`pct_change_points_reached` fails a pct run whose change point lies beyond the run: that point never
fired, so the run did not exercise the policy it named. The old `pct:K` spelling is now
`randprio:K`; a record with the old meaning is refused by replay rather than silently rerun.

## 3. Faults

A fault is a primitive at a site, with an optional window. The schedule reports `declared`,
`reached` and `fired`; an armed fault that fired nothing fails `fault_delivered_the_dose`.

**Targeting.** A fault may name a `Node`; at a link site it may also name a `Peer`. The machine and
disk planes judge the calling goroutine's node, the transport judges the sender's, and an
untargeted fault acts on every node. Declare the names before the world starts (`Bench.NodeNames`,
`godes.Options.NodeNames`); a target the run did not declare is refused at schedule construction.

**Per-node clocks.** `machine.clock` with `Node` is a view on the shared bubble time. `Skew` with
`Offset` is a forward step at the window's start; a step moves the node's wall reading, as
`settimeofday` does, and does not move its monotonic reading. `Delay` with `Scale` is a drift window
in permille: it moves both readings and stretches the node's timers by the rate in force at arming.
The accumulated offset persists after the window closes.

**Transport.** A directed partition is a node/peer-targeted `drop` at `transport.write`; the reverse
direction is unaffected. A targeted `drop` at `transport.dial` drops the SYN and the dial waits out
its context. `transport.conn` carries `reset`, which makes every established connection on the link
return `ECONNRESET` at the window's start. `transport.write` carries `bandwidth` in bytes per second:
writes queue FIFO behind the connection's earlier bytes in virtual time, with the base latency on
top.

**Nodes.** `crash.process` stops a node's process and keeps its unsynced page cache; peers get
`ECONNRESET`. `crash.host` rolls the node's disk back to the durable image and leaves peers silent
(no FIN, no RST) until their own timeouts. `pause` freezes the node's goroutines for the window with
no restart. A crash needs `NodeControl` (`Stop`/`Start`) and a mounted disk; a pause needs neither.

**Disk.** `vfs.disk` carries `drop` on `fsync` or `syncdir`, `torn` on `write` (the first half takes
effect) and `enospc` on `write`. They act only on a mounted disk.

**Profiles.** A profile is a named set of faults. `quiet` declares nothing; `degraded` adds loss,
latency, squeezed timers and a clock leap; `adversarial` adds a partition, dropped scheduling
decisions and collapsed jitter. The full table is in the [CLI reference](../reference/cli.md#3-fault-profiles-planes-and-sites).
A delay's extra latency is uniform over `[0, Jitter]` by default or exponential with mean `Jitter`
under `Dist: exp`; the exponential draw is rounded to whole milliseconds and capped at 20× the mean.
The `explatency` profile puts a 2 ms base plus a 10 ms exponential tail on every link write for the
whole run.

## 4. Checks, controls and the record

A check returns `PASS`, `FAIL` or `NA` (no evidence). `NA` is not a pass. Every check in the
repository has a failing control in the bench's `checks_test.go`; a new check without one fails the
suite.

The record carries the checks and their details, the world, the resolved fault schedule, the
scheduler, the node identities, the CPU ledger, the simulated disk's account, the series, the
phases, the story selection, the build identity and the inputs replay needs.

The **fingerprint** digests the check names, states and the bench's envelope. The **trace digest**
covers the schedule events, so replay verifies the run reproduced. The `site` of a park event is a
caller PC and is diagnostic; it is not part of the trace hash. A byte-identical `trace.events` file is
not claimed.

`timeline.ndjson` is the reader's view: a meta line, one sample per node per 100 ms of virtual time,
and event lines for fault windows, crashes, restarts, pauses and phases. A sample carries CPU busy,
transport messages/bytes/drops, dials, resets, fsyncs, runnable goroutines, blocked goroutines by
wait reason and timers fired. It is filled only from hooks that already run in the bubble, so it
adds no goroutine or timer and is outside the fingerprint.

## 5. View, replay, shrink

`godes view` draws a run: per-node swimlanes, CPU and transport, blocked and runnable goroutines,
fault shading, the story panel and a phase portrait when the series have `offered` and `goodput`.
`-control` draws another run faintly underneath. On a sweep root it writes an atlas: one axis
against seed, each cell coloured by outcome.

`godes replay record.json` reruns the recorded command and verifies the fingerprint and trace
digest. It makes one attempt in a fresh process. A different toolchain, overlay, x/sys version,
commit, dirty tree, binary hash, launch digest or build tag is refused by name; the toolchain,
overlay, x/sys, commit and dirty tree are checked before the bubble, the rest from the rerun's own
record.

`godes shrink record.json` reduces a failing armed record's fault schedule: drop faults, clear
targets, lower rates and magnitudes, move windows earlier and narrow them. A candidate is accepted
only when a full rerun has the same outcome and the same `FAIL` names. The seed, pins, environment,
scheduler and workload do not change. A schedule cannot shrink to zero faults: that would be the
quiet control, a different cell.

## 6. Glossary

| Term | Meaning |
|---|---|
| **arm** | One row: `quiet`, `armed`, `control`, or their `-again` repeats. An armed run and its control are two runs, never one run with a boolean. |
| **cell** | A bench (or test) plus a world, a fault declaration, a scheduler and a seed. |
| **envelope** | The bench's declared, comparison-shaped summary. The fingerprint digests it. |
| **finding cell** | A cell whose check failure is the result. A quiet arm's `FAIL` fails the test; an armed arm's `FAIL` is recorded as the finding. |
| **NA** | The check had no evidence. It is not a pass. |
| **pin** | A forced world knob, `name=value`. |
| **profile** | A named set of faults. |
| **record root** | The `-record` directory; rows land at `<root>/<bench>/<exp>/<run>/`. |
| **wedge** | A run that stopped making progress: every goroutine durably blocked with no timer, or the wall budget expired. A live wedge fails `no_wedge`. |
