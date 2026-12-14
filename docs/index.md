---
description: "GoDES runs Go systems on a virtual clock and a simulated network so a run can be replayed from its seed and compared by fingerprint. Run the kvstore example, then your own Go test."
hide:
  - navigation
  - toc
---

<div class="godes-home" markdown>

<div class="godes-hero" markdown>
  <div class="godes-hero__copy" markdown>

<p class="godes-hero__eyebrow">Deterministic simulation for Go systems</p>

# GoDES

<p class="godes-hero__lede">GoDES runs your Go system on a virtual clock and a simulated network so you can study it deterministically.</p>

<p class="godes-hero__example">A replicated store loses a directory fsync, a clock lease overlaps, or a retry storm outlives its trigger. GoDES holds that state still, names the check that fails, and replays it from a seed.</p>

<div class="godes-hero__actions" markdown>

[Get started](get-started/install.md){ .md-button .md-button--primary }
[Run your Go service](get-started/bench.md){ .godes-hero__path }
[The kvstore tour](examples/bench.md){ .godes-hero__path }

</div>

<p class="godes-install__label">Install and run</p>

```sh
git clone https://github.com/lawRathod/GoDES.git && cd GoDES
go tool godes overlay gen
go tool godes bench kvstore -seed 1
```

  </div>
  <div class="godes-hero__terminal">
<div class="godes-terminal">
<div class="godes-terminal__bar">
<span class="godes-terminal__dots" aria-hidden="true"><i></i><i></i><i></i></span>
<span class="godes-terminal__title">kvstore / seed 1</span>
</div>
<pre><code><span class="godes-term__prompt">$</span> go tool godes bench kvstore -seed 1
BENCH kvstore@seed1 arm=quiet profile=quiet checks=pass:2 fail:0 na:5
      nodes=3 rate=20/s offer=20000ms horizon=30000ms burst=0@8000ms/2000ms
      service=10ms queue=16/1w slo=100ms ttl=2000ms retry=500ms bugs=off fault=none
SEAMTRACE events=136324 hash=12616438304511692648</code></pre>
</div>
<p class="godes-terminal__note">One clean run of a real three-node cluster. With <code>-record out</code>, the row carries the checks, the timeline and the inputs replay needs.</p>
  </div>
</div>

<div class="godes-run" markdown>

## A run, step by step

=== "Run"

    ```sh
    go tool godes bench kvstore -seed 1
    ```

    ```text
    BENCH kvstore@seed1 arm=quiet profile=quiet checks=pass:2 fail:0 na:5 nodes=3 ...
    CHECK kvstore@seed1 single_leader PASS 1 leadership interval(s), no overlap
    ```

    `NA` is not a pass. A clean arm has no crash and no burst, so the durability and recovery
    checks have no evidence and recuse themselves.

=== "Record"

    ```sh
    go tool godes bench kvstore -seed 1 -record out/kv
    find out/kv -name record.json
    ```

    ```text
    out/kv/kvstore/quiet/<stamp>-s1/record.json
    ```

    Beside it: `timeline.ndjson` (the 100 ms virtual grid per node) and `trace.events` (the retained
    schedule trace). The record holds the world, checks, faults, series, build identity and the
    `inputs` block replay reads.

=== "View"

    ```sh
    rec=$(find out/kv -name record.json | head -1)
    go tool godes view "$rec"
    ```

    `view` writes a self-contained `view.html` beside the record: node swimlanes, CPU, transport,
    fsyncs, runnable and blocked goroutines, fault windows, the story panel and, when the record
    has `offered` and `goodput`, a phase portrait.

=== "Replay"

    ```sh
    go tool godes replay "$rec"
    ```

    Replay rebuilds the recorded command, restores the recorded environment and runs it once in a
    fresh process. It compares the fingerprint and the trace digest. A different toolchain, overlay,
    x/sys version, commit, dirty tree, binary or launch is refused by name before the run.

=== "Shrink"

    ```sh
    go tool godes bench kvstore -seed 1 -run '^TestBenchClock$' -record out/kv/clock
    rec=$(find out/kv/clock -name record.json | head -1)
    go tool godes shrink "$rec"      # only a failing armed record can shrink
    ```

    Shrinking a failure searches the fault schedule only: it drops faults, clears targets, lowers
    rates and magnitudes, and narrows windows. A candidate is accepted only when it fails the same
    checks. The workload, seed and scheduler never change.

</div>

<div class="godes-how" markdown>

## How a run works

```mermaid
flowchart LR
  T["Your Go test<br/>or a runner.Bench"] --> B["synctest bubble<br/>virtual clock"]
  O["runtime overlay<br/>seeded scheduling"] --> B
  N["simulated network<br/>and per-node disk"] --> B
  F["fault schedule<br/>drawn from the seed"] --> B
  B --> R["record.json<br/>checks · series · timeline"]
  R --> V["godes view"]
  R --> P["godes replay<br/>verify the same run"]
  R --> S["godes shrink<br/>smallest failing schedule"]
```

A seed draws one world. The world is the bench or test's configuration plus the resolved fault
schedule. One processor and the runtime overlay make the interleaving a function of the seed. The
result is a record you can read, draw, replay and shrink. The same source, overlay, cell and seed
give the same checks and fingerprint.

</div>

<div class="godes-heading" markdown>

## Two ways in

</div>

<div class="godes-ways" markdown>

<div class="godes-way" markdown>

<p class="godes-way__label">Tests</p>

### Run your Go test

An ordinary `_test.go` calls `godes.Run`. Each seed is a subtest in its own process; a failing seed
prints the one command that replays it.

```go
func TestTwoNodes(t *testing.T) {
    godes.Run(t, godes.Options{Seeds: []int64{1, 2, 3}}, func(w *godes.World) {
        w.Node("server", godes.NodeOptions{}, func() {
            // the real server
        })
        w.Node("client", godes.NodeOptions{}, func() {
            // the real client
        })
    })
}
```

Run it with `go tool godes test ./...`. There is no x/sys replace to write by hand.

[Run your Go service](get-started/bench.md){ .godes-way__link }

</div>

<div class="godes-way" markdown>

<p class="godes-way__label">Benches</p>

### Declare a world and its checks

A `runner.Bench` adds a world the seed draws, a workload, invariants, time series, phases and a
story panel for the viewer. The examples and the etcd and Temporal benches use this API.

```go
runner.Run(t, runner.Bench[*System]{
    Name:    "kvstore",
    Seeds:   []int64{1},
    Budget:  30 * time.Second,
    Build:   build,
    Drive:   drive,
    Checks:  checks,
})
```

[Writing good benches](learn/writing-benches.md){ .godes-way__link }

</div>

</div>

<div class="godes-heading" markdown>

## Read next

</div>

- [Install and check](get-started/install.md): Go 1.27.4 or 1.27.3, the overlay, one run, one replay.
- [The kvstore tour](examples/bench.md): the five bugs, the sweeps, an atlas and a shrink.
- [etcd](examples/etcd.md) and [Temporal](examples/temporal.md): real systems, real fault cells.
- [Benchmarks and experiments](guides/benchmarks-and-experiments.md): every sweep spec on main and
  how to run the etcd and Temporal experiments.
- [Limits](learn/limits.md): what a run does not claim, and the known limits.

</div>
