---
title: "GoDES"
description: "GoDES runs Go systems on a virtual clock and a simulated network so a run can be replayed from its seed and compared by fingerprint. Run the kvstore example, then your own Go test."
layout: hextra-home
toc: false
---

<div class="godes-hero">
<div class="godes-hero__copy">

{{< hextra/hero-badge >}}
  <span>Deterministic simulation for Go systems</span>
{{< /hextra/hero-badge >}}

<div class="hx:mt-6 hx:mb-2">
{{< hextra/hero-headline >}}
  GoDES
{{< /hextra/hero-headline >}}
</div>

<div class="hx:mb-4">
{{< hextra/hero-subtitle >}}
  GoDES runs your Go system on a virtual clock and a simulated network so you can study it deterministically.
{{< /hextra/hero-subtitle >}}
</div>

<p class="godes-hero__example">A replicated store loses a directory fsync, a clock lease overlaps, or a retry storm outlives its trigger. GoDES holds that state still, names the check that fails, and replays it from a seed.</p>

<div class="godes-hero__actions">
{{< hextra/hero-button text="Get started" link="get-started/install/" >}}
<a class="godes-hero__path" href="get-started/bench/">Run your Go service</a>
<a class="godes-hero__path" href="examples/bench/">The kvstore tour</a>
</div>

<p class="godes-install__label">Install and run</p>

```sh
git clone https://github.com/lawRathod/GoDES.git && cd GoDES
go tool godes overlay gen
go tool godes bench kvstore -seed 1
```

</div>
<div class="godes-hero__terminal">

```text {filename="kvstore / seed 1"}
$ go tool godes bench kvstore -seed 1
BENCH kvstore@seed1 arm=quiet profile=quiet checks=pass:2 fail:0 na:5
      nodes=3 rate=20/s offer=20000ms horizon=30000ms burst=0@8000ms/2000ms
      service=10ms queue=16/1w slo=100ms ttl=2000ms retry=500ms bugs=off fault=none
SEAMTRACE events=136324 hash=12616438304511692648
```

<p class="godes-terminal__note">One clean run of a real three-node cluster. With <code>-record out</code>, the row carries the checks, the timeline and the inputs replay needs.</p>

</div>
</div>

## A run, step by step

{{< tabs >}}
  {{< tab name="Run" >}}
  ```sh
  go tool godes bench kvstore -seed 1
  ```

  ```text
  BENCH kvstore@seed1 arm=quiet profile=quiet checks=pass:2 fail:0 na:5 nodes=3 ...
  CHECK kvstore@seed1 single_leader PASS 1 leadership interval(s), no overlap
  ```

  `NA` is not a pass. A clean arm has no crash and no burst, so the durability and recovery
  checks have no evidence and recuse themselves.
  {{< /tab >}}

  {{< tab name="Record" >}}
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
  {{< /tab >}}

  {{< tab name="View" >}}
  ```sh
  rec=$(find out/kv -name record.json | head -1)
  go tool godes view "$rec"
  ```

  `view` writes a self-contained `view.html` beside the record: node swimlanes, CPU, transport,
  fsyncs, runnable and blocked goroutines, fault windows, the story panel and, when the record
  has `offered` and `goodput`, a phase portrait.
  {{< /tab >}}

  {{< tab name="Replay" >}}
  ```sh
  go tool godes replay "$rec"
  ```

  Replay rebuilds the recorded command, restores the recorded environment and runs it once in a
  fresh process. It compares the fingerprint and the trace digest. A different toolchain, overlay,
  x/sys version, commit, dirty tree, binary, launch or build tag is refused by name.
  {{< /tab >}}

  {{< tab name="Shrink" >}}
  ```sh
  go tool godes bench kvstore -seed 1 -run '^TestBenchClock$' -record out/kv/clock
  rec=$(find out/kv/clock -name record.json | head -1)
  go tool godes shrink "$rec"      # only a failing armed record can shrink
  ```

  Shrinking a failure searches the fault schedule only: it drops faults, clears targets, lowers
  rates and magnitudes, and narrows windows. A candidate is accepted only when it fails the same
  checks. The workload, seed and scheduler never change.
  {{< /tab >}}
{{< /tabs >}}

## How a run works

{{< godes-diagram "how-a-run-works" >}}

A seed draws one world. The world is the bench or test's configuration plus the resolved fault
schedule. One processor and the runtime overlay make the interleaving a function of the seed. The
result is a record you can read, draw, replay and shrink. The same source, overlay, cell and seed
give the same checks and fingerprint.

## Two ways in

{{< hextra/feature-grid cols="2" >}}
  {{< hextra/feature-card title="Run your Go test" tag="Tests" >}}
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

  [Run your Go service](get-started/bench.md)
  {{< /hextra/feature-card >}}

  {{< hextra/feature-card title="Declare a world and its checks" tag="Benches" >}}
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

  [Writing good benches](learn/writing-benches.md)
  {{< /hextra/feature-card >}}
{{< /hextra/feature-grid >}}

## Read next

- [Install and check](get-started/install.md): Go 1.27.4 or 1.27.3, the overlay, one run, one replay.
- [The kvstore tour](examples/bench.md): the five bugs, the sweeps, an atlas and a shrink.
- [etcd](examples/etcd.md) and [Temporal](examples/temporal.md): real systems, real fault cells.
- [Benchmarks and experiments](guides/benchmarks-and-experiments.md): every sweep spec on main and
  how to run the etcd and Temporal experiments.
- [Limits](learn/limits.md): what a run does not claim, and the known limits.
