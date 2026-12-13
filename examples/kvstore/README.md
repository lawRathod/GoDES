# kvstore: the GoDES tour

A three-node replicated key-value store over TCP, with a lease-elected leader, a
write-ahead log on each node's mounted simulated disk, and an open-loop client
with retries. It uses only the Go standard library and runs in seconds.

The example is a template: copy the shape, replace the system, keep the checks.

## Run it

From the repository root:

```sh
go tool godes bench kvstore -seed 1
go tool godes bench kvstore -seed 1 -record out/kvstore/clean
go tool godes test ./examples/kvstore -run '^TestGodes$'
go test ./examples/kvstore
```

The first command is the clean control. The last command is the ordinary unit
test: it runs the checks' failing controls and needs no overlay. The bench and
the `godes.Run` variant are behind `dstseam` and are built by the two commands
above.

## What the system declares

| Declaration | Where | Why it matters |
| --- | --- | --- |
| Three named nodes | `config.go`, `Bench.NodeNames` | `crash.host`, `machine.clock` and link faults can target a node. |
| A mounted disk per node | `System` / `Build` calls `Env.Mount` | `crash.host` cuts the disk and transport; the log's fsync and directory entry are what survive. |
| `Bench.NodeControl` | `bench_test.go` | A scheduled crash calls `Stop`; its restart calls `Start` over the same mount and address. |
| `Bench.Env` | `KVSTORE_FAULT` | The host selector is captured and restored by replay; the bench never reads the environment directly. |
| `Bench.Story` | `offered`, `goodput`, `backlog`, `retries`, `queue_depth`, `queue_wait_p99_ms`, `expired_work`, `applied`, `p99_ms`, `leader` | `godes view` draws the story panel, the queue lanes, the work-done lane and the leader lane. |
| `Bench.Phases` / `PushWindow` | the burst window | The viewer shades the trigger and labels the post-window state `stuck` or `recovered`. |
| Five checks | `checks.go` | Each has a failing control in `checks_test.go`; NA means there was no evidence. |

The store is deliberately small: one JSON request per connection, a replicated
log with a leader lease, and a bounded FIFO apply queue drained by a fixed
worker pool. The client sets each request's absolute deadline on the wire. The
leader's workers drop a job whose deadline has passed before applying it; the
queue bug keeps it instead and makes the queue effectively unbounded, so a
burst's stale work has somewhere to wait. The default world runs 30 virtual
seconds: a long baseline to 8 s, a 2 s burst, and a 20 s after phase. The
sampler starts at t=0 and every lane covers the full run. `config.go` has the
whole world and every pin; the other files are the system, the workload, the
checks and the two entry points.

## The five bugs

Every bug is off by default, so an unpinned run is the control. Each pin is the
whole switch; the fault or burst in the command is the scenario that makes the
bug observable. The named check is the one that fails, and the same command with
the bug pin removed passes.

### Missing directory fsync: `acked_writes_survive`

`Log.AppendList` fsyncs the file, but on a fresh log the fixed code also fsyncs
the directory entry. `bug_dir_fsync=true` skips that one `d.Sync()`, so a
`crash.host` can leave the log's data on disk with no durable name.

```sh
go tool godes bench kvstore -seed 1 \
  -pin bug_dir_fsync=true -pin fault=crash -run '^TestBench$'
```

Dedicated entry point:

```sh
go tool godes bench kvstore -seed 1 -run '^TestBenchCrash$'
```

### Lease trusts the wall clock: `single_leader`

The fixed lease is a monotonic deadline. `bug_lease_clock=true` stores the
deadline in wall-clock milliseconds. `fault=clock` steps n2 forward 600ms while
n1 still holds its lease; n1 ignores the higher-term vote while its lease is
valid, but the buggy n2 can then serve before n1 stops, so two leadership
intervals overlap.

```sh
go tool godes bench kvstore -seed 1 \
  -pin bug_lease_clock=true -pin fault=clock -run '^TestBench$'
```

Dedicated entry point:

```sh
go tool godes bench kvstore -seed 1 -run '^TestBenchClock$'
```

### Retries without backoff: `goodput_recovers`

The fixed client doubles its retry delay with seeded jitter. With
`bug_retry_backoff=true` the delay is zero and the bug's flood presents stale
writes at one per millisecond; the burst size scales it (60 stale writes per
burst request by default). The bounded apply queue stays full after the burst
ends, so useful completions do not return. This is the metastable cell: the
viewer labels the post-burst window `stuck`.

```sh
go tool godes bench kvstore -seed 1 \
  -pin bug_retry_backoff=true -pin burst_requests=100 -run '^TestBench$'
```

Dedicated entry point:

```sh
go tool godes bench kvstore -seed 1 -run '^TestBenchStorm$'
```

The same burst with the fixed client is the recovery control:

```sh
go tool godes bench kvstore -seed 1 -run '^TestBenchBurst$'
```

### Zombie queue work: `expired_work_bounded`

`bug_queue_zombie=true` does two things in one switch: it makes the apply
workers keep a request after its deadline, and it makes the admission queue
effectively unbounded so the burst's work has somewhere to wait. The workers
spend their service time on the abandoned work while useful work waits.
`applied` stays high while `goodput` falls to zero, and the backlog does not
drain after the burst. The fixed arm uses the same FIFO and worker pool with
the configured bound and the dequeue drop.

```sh
go tool godes bench kvstore -seed 1 \
  -pin bug_queue_zombie=true -pin burst_requests=800 -run '^TestBench$'
```

Dedicated entry points:

```sh
go tool godes bench kvstore -seed 1 -run '^TestBenchQueue$'
# Both bugs, separately and together:
go tool godes bench kvstore -seed 1 -run '^TestBenchStorm$'
go tool godes bench kvstore -seed 1 -run '^TestBenchQueueStorm$'
```

The queue is not a separate node: it is the leader's admission queue and apply
pool. A separate frontend would add a hop and a second failure domain without
making the admission decision clearer.

### Unlocked check-then-act: `requests_resolved`

`bug_race=true` writes a request's terminal outcome without holding the lock
that serializes the check and the act. The bug's workload hedges a second
attempt 5ms behind the first, so two attempts for one request can both finish.
The check verifies that every offered request has exactly one outcome.

```sh
go tool godes bench kvstore -seed 1 \
  -pin bug_race=true -pin hedge_ms=5 -run '^TestBench$'
```

The check is `requests_resolved`; `TestBenchRace` is the dedicated entry point
and `TestBenchRaceClean` is the same workload with the lock.

**This is a seed-exploration demo, not a PCT demo.** The `race-seeds` spec runs
FIFO over seeds 1–10 with the race pin on and off. Seed 5 is the one that
doubles an outcome; every other race seed and every control passes:

```sh
go tool godes sweep -spec examples/kvstore/experiments/race-seeds.json
go tool godes view out/kvstore-race-seeds
rec=$(find out/kvstore-race-seeds -path '*-s5/record.json' -print -quit)
go tool godes replay "$rec"
```

`pct:2` with `-pct-steps 2000000` did not find it in 100 seeds. The PCT record
for one race run used depth 2 and a 2,000,000-step budget; its one change point
was 937,922 while the run executed only 89,136 scheduling decisions, so the
change point fell beyond the run. That is a tuning note about the guarantee,
not a PCT-only claim. The check retains its unit failing control.

## Checks

`checks.go` returns five verdicts, and the queue bug's armed cell now fails both
its work bound and `goodput_recovers`; the fixed burst control passes both.

| Check | PASS evidence | NA when |
| --- | --- | --- |
| `acked_writes_survive` | Every acknowledged key reads back after a crash and restart. | No crash in this arm, or no acknowledged write. |
| `single_leader` | No two leadership intervals from different nodes overlap. | No node reported leadership. |
| `requests_resolved` | Every offered request has exactly one terminal outcome; an attempt in flight at the horizon is not lost. | No request was offered. |
| `expired_work_bounded` | At most 2 requests were applied after their client deadline; `expired_work` counts them. | No burst was declared, so no offered work could expire. |
| `goodput_recovers` | The post-burst goodput is at least half the pre-burst baseline. | No burst was declared, or too few samples. |

NA is not a pass. A clean crash cell cannot prove durability because it has no
crash; a clean no-burst cell cannot prove recovery because it has no burst. The
zombie pattern has two halves by design: `expired_work_bounded` is the work
bound and `goodput_recovers` is the recovery half. The tuned queue cell now
fails both (throughput is high in `applied`, goodput is zero); the retry-only
cell passes the work bound and fails recovery; arming both fails both. NA is
still not a pass.

## The tour

The tour spec runs each bug's clean control and armed cell, under `fifo` and
`pct:2`, for seeds 1, 2 and 3. It writes one record per arm under
`out/kvstore-tour`:

```sh
go tool godes sweep -spec examples/kvstore/experiments/tour.json
go tool godes view out/kvstore-tour
```

`godes view` writes a self-contained `atlas.html` and `atlas.json`: one cell per
world, coloured recovered, late, stuck or failed check, with a link to that run.

The threshold spec is the no-backoff retry bug alone, with
`storm_per_burst=30`. It is monotonic across seeds 1-3: 100 recovers, 200-500
recover too late for the window, and 800+ leave the queue full at the horizon.

```sh
go tool godes sweep -spec examples/kvstore/experiments/threshold.json
go tool godes view out/kvstore-threshold
```

The queue's capacity, worker count and deadline are a separate atlas so they do
not break that monotonic retry axis:

```sh
go tool godes sweep -spec examples/kvstore/experiments/queue-threshold.json
go tool godes view out/kvstore-queue-threshold
```

The race seed sweep is a third atlas: FIFO, seeds 1–10, race pin on and off.
Seed 5 is the failing race cell; replay its record with the command above.

## Shrink and replay

Use a failing record, not the clean control. The clock cell is the smallest
schedule (one node fault), so its record is the clearest shrink:

```sh
go tool godes bench kvstore -seed 1 -run '^TestBenchClock$' \
  -record out/kvstore/clock
rec=$(find out/kvstore/clock -name record.json -print -quit)
go tool godes shrink "$rec"
go tool godes replay "$(dirname "$rec")/shrunk/record.json"
```

`shrink` keeps the record's command, seed, pins, environment and scheduler, and
searches only the resolved fault schedule. It accepts a candidate only when the
same check fails with the same name. The accepted record is the smaller clock
step that still makes two leaders overlap; `replay` reruns it and compares the
fingerprint and trace. A schedule cannot shrink to zero faults: an empty
schedule is the quiet control, a different cell.

## Determinism

The clean and armed cells each run in three separate processes for seeds 1, 2
and 3:

```sh
go tool godes bench determinism kvstore -n 3 -seeds 1,2,3 \
  -run '^TestBenchClean$' -budget 40s -record out/det-clean
go tool godes bench determinism kvstore -n 3 -seeds 1,2,3 \
  -run '^TestBenchCrash$' -budget 40s -record out/det-crash
go tool godes bench determinism kvstore -n 3 -seeds 1,2,3 \
  -run '^TestBenchClock$' -budget 40s -record out/det-clock
go tool godes bench determinism kvstore -n 3 -seeds 1,2,3 \
  -run '^TestBenchQueue$' -budget 40s -record out/det-queue
go tool godes bench determinism kvstore -n 3 -seeds 1,2,3 \
  -run '^TestBenchStorm$' -budget 40s -record out/det-storm
go tool godes bench determinism kvstore -n 3 -seeds 1,2,3 \
  -run '^TestBenchQueueStorm$' -budget 40s -record out/det-queue-storm
go tool godes bench determinism kvstore -n 3 -seeds 1,2,3 \
  -run '^TestBenchRace$' -budget 40s -record out/det-race
```

Each command compares the canonical record digest, the `SEAMTRACE` event
streams and `timeline.ndjson` bytes across the processes. The armed cells are
finding cells: they exit non-zero by design, but their digests must still agree.

## The same system through `godes.Run`

`godes_test.go` builds the identical cluster from a plain `_test.go`:

```sh
go tool godes test ./examples/kvstore -run '^TestGodes$' -seed 1
```

It calls `Build`, `Drive` and the same `Checks`, and turns a FAIL into a test
failure. This is the shortest path from a user's own test to the bench: the
system does not know which entry point built it.

## Layout

| File | Role |
| --- | --- |
| `config.go` | The world, its pins and the five bug switches. |
| `store.go` | The log, the wire RPCs, election, replication and apply. |
| `client.go` | Open-loop arrivals, deadlines, retries, hedging and the storm. |
| `system.go` | Three nodes, mounts, leadership intervals and the snapshot. |
| `checks.go` | The four invariants and their NA evidence rules. |
| `checks_test.go` | A failing control for every check. |
| `bench_test.go` | `runner.Run`, the dedicated cells and the tour cell. |
| `godes_test.go` | The `godes.Run` variant. |
| `experiments/tour.json` | Clean and armed cells under fifo and pct. |
| `experiments/threshold.json` | Burst-size threshold for the retry bug. |
