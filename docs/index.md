---
description: "GoDES runs Go systems on a virtual clock and a simulated network so a run can be replayed from its seed and compared by fingerprint. Two paths: model a service, or run real Go code in a synctest bubble."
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

<p class="godes-hero__example">Example: a 600 ms slowdown plus retries keeps a server saturated after the slowdown ends; GoDES replays that from a seed.</p>

<div class="godes-hero__actions" markdown>

[Get started](get-started/install.md){ .md-button .md-button--primary }
[Path 1: Model a service](get-started/model.md){ .godes-hero__path }
[Path 2: Run your Go service](get-started/bench.md){ .godes-hero__path }

</div>

<p class="godes-install__label">Install and run</p>

```sh
git clone https://github.com/lawRathod/GoDES.git && cd GoDES
go tool godes overlay gen
go tool godes bench ./examples/workerpool -seed 1
```

  </div>
  <div class="godes-hero__terminal">
<div class="godes-terminal">
<div class="godes-terminal__bar">
<span class="godes-terminal__dots" aria-hidden="true"><i></i><i></i><i></i></span>
<span class="godes-terminal__title">workerpool / seed 1</span>
</div>
<pre><code><span class="godes-term__prompt">$</span> go tool godes bench ./examples/workerpool -seed 1
BENCH workerpool@seed1 arm=quiet profile=quiet checks=pass:4 fail:0 na:1 workers=1 jobs=32 queue=1 service_ms=1 retries=0 fail_every=3 arrival=every=2ms
BENCH workerpool@seed1 arm=quiet-again profile=quiet checks=pass:4 fail:0 na:1 workers=1 jobs=32 queue=1 service_ms=1 retries=0 fail_every=3 arrival=every=2ms</code></pre>
</div>
<p class="godes-terminal__note">With <code>-record out</code>, each arm's <code>record.json</code> gives the same fingerprint, <code>b7ce3709ecb926df</code> (<code>jq -r .fingerprint</code>).</p>
  </div>
</div>

<div class="godes-run" markdown>

## A run, step by step

=== "Run"

    ```sh
    go tool godes bench ./examples/workerpool -seed 1
    ```

    ```text
    BENCH workerpool@seed1 arm=quiet profile=quiet checks=pass:4 fail:0 na:1 workers=1 jobs=32 queue=1 service_ms=1 retries=0 fail_every=3 arrival=every=2ms
    BENCH workerpool@seed1 arm=quiet-again profile=quiet checks=pass:4 fail:0 na:1 workers=1 jobs=32 queue=1 service_ms=1 retries=0 fail_every=3 arrival=every=2ms
    ```

    `NA` is not a pass: `fault_delivered_the_dose` is `NA` because nothing is armed.

=== "Record"

    ```sh
    go tool godes bench ./examples/workerpool -seed 1 -record out
    find out -name record.json
    ```

    ```text
    out/workerpool/quiet/<stamp>-s1/record.json
    out/workerpool/quiet-again/<stamp>-s1/record.json
    ```

    The record has these keys:

    ```text
    arm at bench checks commit deadlines describe details envelope exp faults fingerprint outcome overlay profile regime schema_version seed series tags toolchain wall_ms world
    ```

    From the quiet record:

    ```text
    world: Workers=1 Jobs=32 QueueCap=1 ServiceMs=1 Retries=0 FailEvery=3 ArrivalEveryMs=2
    checks: PASS,PASS,PASS,PASS,NA
    faults: 0/0/0
    details: offered=32 succeeded=21 failed=11 virtual_ms=66
    ```

=== "Replay"

    ```sh
    for root in out/a out/b; do
      go tool godes bench ./examples/workerpool -seed 1 -record "$root"
    done
    jq -r '[.arm,.seed,.fingerprint,.wall_ms]|@tsv' $(find out/a out/b -name record.json)
    ```

    ```text
    quiet 1 b7ce3709ecb926df 5
    quiet 1 b7ce3709ecb926df 4
    ```

    `wall_ms` differs and is not part of the identity.

=== "Fault"

    ```sh
    go tool godes bench ./examples/workerpool -seed 1 -faults degraded -record out/f
    jq -r '[.arm,.details.virtual_ms,.fingerprint]|@tsv' $(find out/f -name record.json) | sort
    ```

    ```text
    FAULTSTATS profile=declared armed=2 reached=1 fired=67
    BENCH workerpool@seed1 arm=armed profile=degraded checks=pass:5 fail:0 na:0 ... net=absent faults=2/1/67 transport=0/0/0 machine=2/1/67 no_plane=2 [transport.write/drop transport.write/delay]
    BENCH workerpool@seed1 arm=control profile=degraded checks=pass:4 fail:0 na:1 ...
    armed 52 67ce32c996b87c67
    control 65 b7ce3709ecb926df
    ```

    The timer fault shortens the run; the two transport faults have no plane here and are listed as `no_plane`, not dropped. Trimmed: the world description repeats on each `BENCH` line.

</div>

<div class="godes-how" markdown>

## How a run works

<figure class="godes-schematic">
<svg class="godes-schematic__wide" viewBox="0 0 900 420" role="img" aria-labelledby="godes-map-wide-title">
  <title id="godes-map-wide-title">Two entry paths, model a service or run real Go code in a synctest bubble, feed one shared core and produce a record.</title>
  <defs>
    <marker id="godes-arrow-wide" viewBox="0 0 10 10" refX="8" refY="5" markerWidth="6" markerHeight="6" orient="auto-start-reverse">
      <path class="s-arrow-head" d="M0 0L10 5L0 10Z"/>
    </marker>
  </defs>

  <text class="s-kicker" x="28" y="26">PATH 1</text>
  <rect class="s-box" x="4" y="40" width="280" height="140" rx="14"/>
  <text class="s-title" x="28" y="78">Model a service</text>
  <text class="s-body" x="28" y="108">events, processes and</text>
  <text class="s-body" x="28" y="130">resources on the core engine</text>

  <text class="s-kicker" x="28" y="246">PATH 2</text>
  <rect class="s-box" x="4" y="260" width="280" height="140" rx="14"/>
  <text class="s-title" x="28" y="298">Run your Go service</text>
  <text class="s-body" x="28" y="328">the real code inside a</text>
  <text class="s-body" x="28" y="350">synctest bubble</text>

  <path class="s-arrow" marker-end="url(#godes-arrow-wide)" d="M284 110 C326 110 336 190 364 190"/>
  <path class="s-arrow" marker-end="url(#godes-arrow-wide)" d="M284 330 C326 330 336 250 364 250"/>

  <rect class="s-core" x="364" y="96" width="270" height="248" rx="16"/>
  <text class="s-kicker" x="386" y="124">SHARED CORE</text>
  <text class="s-title" x="386" y="154">One simulation</text>
  <text class="s-body" x="386" y="178">both paths share one clock</text>

  <rect class="s-chip" x="386" y="198" width="226" height="38" rx="9"/>
  <text class="s-chip-label" x="499" y="222">virtual clock</text>
  <rect class="s-chip" x="386" y="246" width="226" height="38" rx="9"/>
  <text class="s-chip-label" x="499" y="270">seed</text>
  <rect class="s-chip" x="386" y="294" width="226" height="38" rx="9"/>
  <text class="s-chip-label" x="499" y="318">fault planes</text>

  <path class="s-arrow" marker-end="url(#godes-arrow-wide)" d="M634 220 H714"/>

  <text class="s-kicker" x="738" y="162">OUTPUT</text>
  <rect class="s-record" x="714" y="132" width="182" height="176" rx="14"/>
  <text class="s-mono-title" x="738" y="194">record.json</text>
  <text class="s-body" x="738" y="224">checks</text>
  <text class="s-body" x="738" y="248">series</text>
  <text class="s-body" x="738" y="272">fingerprint</text>
</svg>

<svg class="godes-schematic__narrow" viewBox="0 0 400 700" role="img" aria-labelledby="godes-map-narrow-title">
  <title id="godes-map-narrow-title">Two entry paths, model a service or run real Go code in a synctest bubble, feed one shared core and produce a record.</title>
  <defs>
    <marker id="godes-arrow-narrow" viewBox="0 0 10 10" refX="8" refY="5" markerWidth="6" markerHeight="6" orient="auto-start-reverse">
      <path class="s-arrow-head" d="M0 0L10 5L0 10Z"/>
    </marker>
  </defs>

  <text class="s-kicker" x="24" y="24">PATH 1</text>
  <rect class="s-box" x="6" y="34" width="388" height="112" rx="12"/>
  <text class="s-title" x="28" y="70">Model a service</text>
  <text class="s-body" x="28" y="98">events, processes and</text>
  <text class="s-body" x="28" y="120">resources on the core engine</text>

  <path class="s-arrow" marker-end="url(#godes-arrow-narrow)" d="M200 146 V216"/>

  <text class="s-kicker" x="24" y="208">PATH 2</text>
  <rect class="s-box" x="6" y="224" width="388" height="112" rx="12"/>
  <text class="s-title" x="28" y="260">Run your Go service</text>
  <text class="s-body" x="28" y="288">the real code inside a</text>
  <text class="s-body" x="28" y="310">synctest bubble</text>

  <path class="s-arrow" marker-end="url(#godes-arrow-narrow)" d="M200 336 V408"/>

  <text class="s-kicker" x="24" y="402">SHARED CORE</text>
  <rect class="s-core" x="6" y="414" width="388" height="186" rx="12"/>
  <text class="s-title" x="28" y="466">One simulation</text>

  <rect class="s-chip" x="28" y="480" width="344" height="32" rx="8"/>
  <text class="s-chip-label" x="200" y="502">virtual clock</text>
  <rect class="s-chip" x="28" y="520" width="344" height="32" rx="8"/>
  <text class="s-chip-label" x="200" y="542">seed</text>
  <rect class="s-chip" x="28" y="560" width="344" height="32" rx="8"/>
  <text class="s-chip-label" x="200" y="582">fault planes</text>

  <path class="s-arrow" marker-end="url(#godes-arrow-narrow)" d="M200 600 V622"/>

  <rect class="s-record" x="6" y="628" width="388" height="64" rx="12"/>
  <text class="s-mono-title" x="28" y="654">record.json</text>
  <text class="s-body" x="28" y="676">checks · series · fingerprint</text>
</svg>

<figcaption>Both paths use the same simulation core. A run ends in a record you can replay and compare.</figcaption>
</figure>

Both entry paths share one simulation: a virtual clock, a seed and fault planes. The record holds the checks, time series and fingerprint for the run. For a real service, the `testing/synctest` bubble supplies virtual time and the runtime overlay pins goroutine order. The same source, overlay, world and seed give the same checks and fingerprint; this is not a byte-identical trace.

</div>

<div class="godes-heading" markdown>

## Two ways in

</div>

<div class="godes-ways" markdown>

<div class="godes-way" markdown>

<p class="godes-way__label">Path 1</p>

### Model a service

For a mechanism, or a system that cannot run inside a `synctest` bubble.

```go
sim, _ := core.NewSimulation(7, core.FIFOPolicy{})
sim.ScheduleIn(10, func(*core.Simulation) {
    // work goes here
})
sim.RunUntil(5000)
```

Run it:

```sh
go run ./examples/retry-storm
```

[Model a service](get-started/model.md){ .godes-way__link }

</div>

<div class="godes-way" markdown>

<p class="godes-way__label">Path 2</p>

### Run your Go service

For a Go service that fits in a `synctest` bubble.

```go
runner.Run(t, runner.Bench[*System]{
    Name:        "workerpool",
    Seeds:       []int64{1},
    Budget:      2 * time.Minute,
    Determinism: true,
    Build:       func(t *testing.T, e runner.Env) (*System, error) { ... },
    Drive:       func(t *testing.T, s *System) error { ... },
    Checks:      func(s *System) []runner.Verdict { ... },
})
```

Run it:

```sh
go tool godes bench ./mybench -seed 1
```

[Run your Go service](get-started/bench.md){ .godes-way__link }

</div>

</div>

<div class="godes-heading" markdown>

## Examples

</div>

<div class="godes-examples" markdown>

<div class="godes-example" markdown>

<p class="godes-example__label">Example model</p>

### Retry storm

`retry-storm`: 251 requests, 219 ok, 32 failed. The same seed produces byte-identical output. Runs in about a second.

[Open the model example](examples/model.md){ .godes-example__link }

</div>

<div class="godes-example" markdown>

<p class="godes-example__label">Example bench</p>

### Worker pool

`workerpool`: first run 46 to 110 s cold, about 1 s after.

[Open the bench example](examples/bench.md){ .godes-example__link }

</div>

<div class="godes-example" markdown>

<p class="godes-example__label">etcd bench</p>

### etcd

Real embedded etcd v3.7.2. The quota cell: checks `pass:3 fail:1 na:1`, 4 to 6 s warm, about 400 MB peak, first build about 3 minutes.

[Open the etcd example](examples/etcd.md){ .godes-example__link }

</div>

<div class="godes-example" markdown>

<p class="godes-example__label">Temporal bench</p>

### Temporal

Real server v1.32.0. The armed cell: 101 started, 21 completed, 80 unfinished; about 2.1 GiB peak; 20 to 38 s warm, first build 14 to 26 minutes.

[Open the Temporal example](examples/temporal.md){ .godes-example__link }

</div>

</div>

<div class="godes-scope" markdown>

## Scope

- **Fits.** Go code that runs in one process inside a `testing/synctest` bubble: goroutines, channels, timers, and sockets through the net seam.
- **Does not fit.** Code that needs a real wall clock or a subprocess. Systems not written in Go: model them instead.
- **Platform.** Linux amd64 is documented. Go 1.27.3 exactly; the overlay is pinned.
- **Status.** Research prototype; the API is not frozen. A run is a simulation, not a production rate. Read [Limits](learn/limits.md).

</div>

<div class="godes-next" markdown>

## Where to read next

[DES primer](learn/des-primer.md) · [How GoDES works](learn/how-it-works.md) · [CLI reference](reference/cli.md) · [FAQ](learn/faq.md)

</div>

<div class="godes-install" markdown>

<p class="godes-install__label">Install and run</p>

```sh
git clone https://github.com/lawRathod/GoDES.git && cd GoDES
go tool godes overlay gen
go tool godes bench ./examples/workerpool -seed 1
```

</div>

<div class="godes-mit" markdown>

MIT licensed. See [LICENSE](https://github.com/lawRathod/GoDES/blob/main/LICENSE).

</div>

</div>
