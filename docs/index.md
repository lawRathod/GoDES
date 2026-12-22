---
title: "GoDES"
description: "GoDES runs unmodified Go services on a virtual clock, a simulated network and a simulated disk, breaks them with seeded faults, and replays every failure from its record. Findings on etcd and Temporal, how it works, and its limits."
layout: hextra-home
toc: false
paper:
  title: "GoDES: Deterministic, Replayable Discrete-Event Simulation for Go"
  subtitle: "Run real Go services on a virtual clock, break them on purpose, and replay every failure from one seed"
  meta: "December 2026 · Prateek Rathod · RPTU Kaiserslautern-Landau"
  links:
    - name: Code
      url: https://github.com/lawRathod/GoDES
    - name: Get started
      url: get-started/install/
    - name: kvstore tour
      url: examples/bench/
    - name: Findings
      url: "#what-it-found"
    - name: Limits
      url: "#limits"
    - name: Cite
      url: "#cite"
---

<div class="godes-abstract">

**Abstract.** A distributed system usually fails in a state its tests never reach: a crash just
after it acknowledged a write, a retry storm that outlives the burst that started it, a lease that
overlaps after a clock step. When production reaches that state, nobody can make it happen again.
GoDES runs unmodified Go services, from a two-node test to etcd and Temporal, in one process on a
virtual clock, a simulated network and a simulated disk per node. A generated runtime overlay makes
the goroutine interleaving a function of one seed. Faults are declared per node and per link, and
every run writes a record that replays to the same fingerprint and trace digest. A shrinker cuts a
failing fault schedule down to a smaller one that fails the same checks. On a three-member etcd
cluster, a 10 s burst of 1,500 writes leaves the cluster in its quota alarm with a growing backlog
until the end of the run, while the same world
without the burst acknowledges all 1,015 writes in time. On Temporal, an activity that ignores
cancellation leaves 55 of 154 workflows unfinished; the cancellation-aware control finishes all 154.

**Index terms.** deterministic simulation testing, metastable failures, fault injection, crash
consistency, discrete-event simulation, Go.

</div>

```sh
git clone https://github.com/lawRathod/GoDES.git && cd GoDES
go tool godes overlay gen
go tool godes bench kvstore -seed 1
```

## Introduction

The failures that hurt most in production are rarely logic bugs a unit test can find. They come
from timing: a crash between a write and its fsync, a burst that pushes a queue past the point
where retries alone keep it full, two nodes that both believe they hold a lease. Tests almost never
land on that moment, and a failure that shows up once in CI rarely shows up again.

GoDES makes that moment reachable and repeatable, the way FoundationDB tests itself in simulation
[[1]](#references). It runs your Go code inside a `testing/synctest` bubble [[2]](#references), so
time moves only when every goroutine is blocked. The network and the disks are simulated, the
faults come from a schedule the seed draws, and under the `seeded` or `pct` scheduler the seed also
picks which goroutine runs next. Give it the same seed and the same build, and you get the same run,
checked by fingerprint. seedfall [[8]](#references) applies the same idea to Go services from
another direction, running each node as a WebAssembly module.

![The queue zombie in the kvstore example with its control overlaid: after the burst the armed run's goodput stays at zero while the control recovers](/assets/kvstore-views/queue-zombie-control.webp "Fig. 1. A planted queue bug in the kvstore example, drawn by godes view. After the burst at 8 to 10 s, the armed run (solid) keeps applying work but its goodput stays at zero and its queue never drains. The dashed control, the same burst with the bug off, recovers.")

## Watch one break

A metastable failure outlasts its trigger [[5, 6]](#references). The burst ends, but the system
stays overloaded because of what the overload set in motion: clients time out and retry, and the
server spends its time on work nobody is waiting for. GoDES's etcd showcase finds this on a real
three-member cluster: six writes a second, a 500 ms client deadline, and a 10 s burst of extra
writes at 60 s. There the burst pushes the database past its 2 MiB quota, and compaction and
defragmentation cannot catch up while timed-out writes are retried every 250 ms. Drag the burst
size below to see where it tips.

{{< godes-metastable-toy >}}

The chips come from one declared sweep over burst sizes and seeds. `godes view` on its record root
draws the same grid as an atlas, and every cell links to that run's own page:

```sh
go tool godes sweep -spec bench/etcd/experiments/showcase/metastable-threshold.json
go tool godes view out/showcase/etcd-burst-atlas
```

Crashes break systems too. The kvstore example is a three-node replicated store with five planted
bugs, all off by default. Its crash cell turns on `bug_dir_fsync`, so the store skips the directory
fsync when it creates a fresh log, and then crashes every host. Every write was fsynced before the
client heard "saved", but the log's name was not, so the host crash takes the whole file:

```sh
go tool godes bench kvstore -seed 1 -run '^TestBenchCrash$' -record out/crash
```

![Details timeline of the crash cell: a pale red crash.host window from 2.0 to 2.4 s spans all nodes, with the crash and restart marked](/assets/kvstore-views/crash-fault-window.webp "Fig. 3. The crash.host window from 2.0 to 2.4 s across all three nodes. CPU drops to zero inside the window, and the restart follows it.")

![Checks table for the crash cell: acked_writes_survive fails with 407 acknowledged writes and 16 missing keys; fault_delivered_the_dose passes](/assets/kvstore-views/crash-checks.webp "Fig. 4. The same record's checks. acked_writes_survive fails: 407 writes were acknowledged, and 16 keys are missing from the fresh log after the restart. The fault check shows 3 faults declared, reached and fired.")

The record is the whole run. Replay reruns it in a fresh process and must match it exactly. Shrink
searches the fault schedule for a smaller one that still fails the same checks, which is delta
debugging over faults [[3]](#references); the workload and the seed never change.

```sh
rec=$(find out/crash -name record.json \
  -exec jq -r 'select(.arm=="armed") | input_filename' {} + | head -1)
go tool godes view "$rec"     # the pages in Fig. 3 and 4
go tool godes replay "$rec"   # same fingerprint and trace digest, or a refusal that names why
go tool godes shrink "$rec"   # the smallest schedule that fails the same checks
```

## How it works

{{< godes-diagram "how-a-run-works" >}}

**One bubble, one clock.** Every simulated node's goroutines run in one process inside a synctest
bubble. Virtual time jumps forward only when all of them are blocked, so a 10 minute timeout costs
nothing and a 690 s Temporal world is not 690 s of waiting.

**The interleaving is fixed.** GoDES runs on one processor with a runtime overlay, generated GOROOT
source for each supported Go release. The overlay makes every scheduling decision a function of the
seed and the scheduler policy, and draws the heap base and the run's randomness from the seed. The
default policy, FIFO, runs goroutines in ready order; `seeded`, `randprio` and real PCT
[[4]](#references) let the seed explore other orders.

**Faults are part of the world.** The network can delay, drop, reset, throttle or partition one
direction of a link. Each node's disk shows a write at once but keeps it across a crash only after
`fsync`, and it can lose an fsync, tear a write or run out of space. A node can crash as a process
or as a host, pause, or see its clock step and drift.

**The record is the result.** Each run writes `record.json` with its checks, series, faults, build
identity and the inputs replay needs, plus `timeline.ndjson`, a 100 ms grid per node.
`godes view` draws both. `godes replay` refuses a different toolchain, overlay, commit or binary by
name instead of passing quietly.

## What it found

Every row below comes from a record made on main and can be rerun with the command on its page. A
cell that fails here fails by design: it exists to show the failure, and the control beside it
passes.

<p class="godes-table-caption">Table 1. Findings on real systems, from records made on main.</p>

| System | What breaks | Control | Status |
|---|---|---|---|
| [etcd](examples/etcd.md#the-metastable-showcase) v3.7.2, 3 members | A 10 s burst of 1,500 writes on a 2 MiB quota leaves the cluster in its quota alarm for the rest of the run: 658 requests abandoned and a backlog of 654 at the horizon. Bursts of 250 recover, 500 recovers late, and 1,000 or more stay stuck. | No burst: all 1,015 writes acknowledged inside the 500 ms deadline | Metastable failure [[5, 6]](#references); pair on seed 1, burst sweep on seeds 1–3 |
| [etcd](examples/etcd.md#the-member-fsync-observation) v3.7.2, 1 member | etcd does not fsync the data directory after creating `member/`. With the harness's bootstrap pre-sync off (`make check-bootstrap-crash`), after a host crash the member loses that entry, refuses to start and keeps 0 of 6 acknowledged keys (seeds 1–10). | 3 members: the crashed member rejoins and every key survives | Strict POSIX model only; **unverified on a real filesystem**, not filed upstream |
| [etcd](examples/etcd.md#crash-proofs-on-the-simulated-disk) v3.7.2, lost fsyncs | Every fsync is dropped for 200 ms, then the host crashes. A single member loses every write it acknowledged in that window. | Leader and follower of 3 members keep every acknowledged key | Quorum protects the window; restarting the crashed follower panics raft with `tocommit(N) is out of range` |
| [Temporal](examples/temporal.md#run-the-zombie-storm) SDK v1.44.0 | An activity that ignores cancellation keeps its downstream slot after it times out. 55 of 154 workflows are still running after the drain, and 49 activity tasks were still not started when the drain ended. | Cancellation-aware activity: 154 of 154 complete | Zombie retry storm, seed 1 |
| [Temporal](examples/temporal.md#congestion-world-a), Poisson arrivals | The thesis's congestion world was expected to be metastable. Given a 600 s drain, every arm reaches backlog 0: armed at 766 s, control at 731 s. | No-trigger control | **Ruled out**: slower to recover, not metastable; drain run on seed 1 |

The kvstore example plants five bugs so you can see each check catch one. Each armed cell fails
the check named below on seed 1, except the race bug, which needs seed 5; every clean control
passes.

<p class="godes-table-caption">Table 2. Planted kvstore bugs and the check that catches each.</p>

| Pin | What it does | Caught by |
|---|---|---|
| `bug_dir_fsync` | Skips the directory fsync on a fresh log, so a host crash can leave the data with no durable name | `acked_writes_survive` |
| `bug_lease_clock` | Stores the lease deadline in wall-clock time; a clock step lets two leaders overlap | `single_leader` |
| `bug_retry_backoff` | Retries with no delay, so the apply queue stays full after the burst ends | `goodput_recovers` |
| `bug_queue_zombie` | Workers keep expired work and the admission queue grows without bound | `expired_work_bounded`, `goodput_recovers` |
| `bug_race` | Writes a terminal outcome without the lock that serialises check-and-act | `requests_resolved` |

The race bug shows why the seed matters. Across seeds 1–10 only seed 5 fails `requests_resolved`,
and `pct:2` with a 2,000,000-step budget did not find it in 100 seeds.

## Two ways in

**Run your Go test.** An ordinary `_test.go` calls `godes.Run`. Each seed runs as a subtest in its
own process, and a failing seed prints the one command that replays it. Run it with
`go tool godes test ./...`; there is no `golang.org/x/sys` replace to write by hand.

```go
func TestTwoNodes(t *testing.T) {
    godes.Run(t, godes.Options{Seeds: []int64{1, 2, 3}}, func(w *godes.World) {
        w.Node("server", godes.NodeOptions{}, func() { /* the real server */ })
        w.Node("client", godes.NodeOptions{}, func() { /* the real client */ })
    })
}
```

**Declare a world and its checks.** A `runner.Bench` adds a world the seed draws, a workload,
invariants, time series and phases, and a story panel for the viewer. The kvstore, etcd and Temporal
benches use it.

```go
runner.Run(t, runner.Bench[*System]{
    Name:   "kvstore",
    Seeds:  []int64{1},
    Budget: 30 * time.Second,
    Build:  build,
    Drive:  drive,
    Checks: checks,
})
```

Start with [Run your Go service](get-started/bench.md) or
[Writing good benches](learn/writing-benches.md).

## Limits

A GoDES result is a statement about a simulated world. These are the limits most likely to be
misread; the [Limits](learn/limits.md) page lists them all.

- **Simulation, not production.** Times, latencies and loss rates are the model's, and a run is not
  a production rate.
- **The crash model is strict POSIX.** A host crash keeps only what a completed fsync committed.
  That is harsher than ext4 `data=ordered`, XFS or btrfs [[7]](#references), so a crash finding is
  about the model first.
- **Linux amd64 and two Go releases.** The overlay is generated for Go 1.27.4 or 1.27.3 and refuses
  any other version or platform.
- **One processor.** Determinism needs a single processor and the overlay. A `-race` build runs,
  but it does not replay.
- **PCT is weak on whole-system runs.** kvstore makes about 89,000 scheduling decisions, so a
  change point often lands past the end of the run. PCT suits short, focused cells.
- **Multi-node Temporal shares one SQLite store.** Crashing a service node does not roll back the
  database.
- **A matching fingerprint is not correctness.** It says the run reproduced, not that the system is
  right.
- **Not every thesis experiment is on main.** The full etcd (77 cells) and Temporal (112 cells)
  manifests live in the
  [`v0.1.0-thesis`](https://github.com/lawRathod/GoDES/tree/v0.1.0-thesis) tag.

## References

1. J. Zhou et al. [FoundationDB: A Distributed Unbundled Transactional Key Value Store](https://www.foundationdb.org/files/fdb-paper.pdf). SIGMOD 2021.
2. The Go Authors. [Package testing/synctest](https://pkg.go.dev/testing/synctest).
3. A. Zeller and R. Hildebrandt. [Simplifying and Isolating Failure-Inducing Input](https://doi.org/10.1109/32.988498). IEEE TSE 28(2), 2002.
4. S. Burckhardt, P. Kothari, M. Musuvathi and S. Nagarakatte. [A Randomized Scheduler with Probabilistic Guarantees of Finding Bugs](https://doi.org/10.1145/1736020.1736040). ASPLOS 2010.
5. N. Bronson, A. Aghayev, A. Charapko and T. Zhu. [Metastable Failures in Distributed Systems](https://sigops.org/s/conferences/hotos/2021/papers/hotos21-s11-bronson.pdf). HotOS 2021.
6. L. Huang et al. [Metastable Failures in the Wild](https://www.usenix.org/conference/osdi22/presentation/huang-lexiang). OSDI 2022.
7. T. S. Pillai et al. [All File Systems Are Not Created Equal](https://www.usenix.org/conference/osdi14/technical-sessions/presentation/pillai). OSDI 2014.
8. K. Roy Choudhury. [seedfall: crash testing for Go services](https://seedfall.kunalrc.xyz/). Project page and [code](https://github.com/kunalgoesbyken/seedfall), November 2026.

The layout of this page, a paper-style project page with an abstract, a findings table and an
interactive figure, is inspired by the seedfall project page by Kunal Roy Choudhury
[[8]](#references).

### Cite

Cite the software release and the thesis section it supports.

```bibtex
@software{rathod2026godes_software,
  author  = {Prateek Rathod},
  title   = {GoDES: Deterministic, Replayable Discrete-Event Simulation for Go},
  version = {0.1.0},
  date    = {2026-12-01},
  license = {MIT},
  url     = {https://github.com/lawRathod/GoDES}
}

@mastersthesis{rathod2026godes,
  author = {Prateek Rathod},
  title  = {Discrete-Event Simulation for Microservices: Performance and Metastability},
  school = {Rheinland-Pf{\"a}lzische Technische Universit{\"a}t Kaiserslautern-Landau},
  year   = {2026}
}
```
