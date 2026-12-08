---
description: "How a GoDES run works: seed, world, run and record; why runs are deterministic (bubble, overlay, seams); faults, checks and fingerprints; what is not deterministic; glossary."
---

# How GoDES works

This page gives what GoDES is for, the two ways into the code, the four nouns of a run, why a run
replays, how faults and evidence work, and a glossary. New to discrete-event simulation? Read the
[DES primer](des-primer.md) first. Layer detail is in [Architecture](architecture.md).

## 1. What the tool is for

GoDES is for studying a distributed system deterministically. It runs the system on a virtual clock
and a simulated network, declares a fault at a seam, and records what the checks concluded. With
the runtime seam present and active, the same source, overlay, cell and seed replay the same check
verdicts and fingerprint. A rare interleaving on a real deployment becomes a seed you can run
again. That is the instrument: a way to hold a system still and inspect it.

One worked example is a metastable failure: a service survives a 15-second downstream slowdown and
then stays degraded because retries keep every worker slot busy and the backlog grows while the
dashboard looks normal — the state outlasts its trigger. GoDES can hold a service in that state and
replay the episode from a seed; it is one thing the tool can study, not its definition, and
[Limits](limits.md) says what is not claimed.

## 2. Two ways to use it

Both paths share `core.Simulation`: virtual clock, event heap, seeded RNG.

| starting point | you write | what runs | start |
|---|---|---|---|
| a model of a mechanism, or a system GoDES cannot host | events and components over `core.Simulation` | your model on the virtual clock; no real service, overlay or seam | [Model a service](../get-started/model.md); run an existing bench first in [Install and check](../get-started/install.md) |
| a real Go service you want to perturb | a `runner.Bench[S]`: `Build`, `Drive`, `Checks`, `World`, `Details`, … | the real service inside a synctest bubble, with the overlay, network seam, fault planes and record | [Write a bench](../get-started/bench.md), then [Writing good benches](writing-benches.md) |

**Entry point:** a real Go service — etcd, Temporal, or your own — starts with
`spotlight/runner`; a model of a mechanism, or the engine itself, starts with `core`. The two
real-system examples are [etcd](../examples/etcd.md) and [Temporal](../examples/temporal.md); the
starter bench is [Example bench](../examples/bench.md). See
[Writing good benches](writing-benches.md) for the contract.

## 3. The mental model: seed → world → run → record

One seed draws one world; a faulted world runs at least twice.

```mermaid
flowchart LR
  S["seed"] --> W["world"]
  P["profile"] --> F["fault schedule"]
  S --> F
  W --> A{"arm"}
  F --> A
  A -->|"quiet"| Q["quiet run"]
  A -->|"armed"| AR["armed run"]
  AR --> CO["control run"]
  Q --> R["record.json per run"]
  AR --> R
  CO --> R
```

*Diagram, as text:* the seed draws the world and, together with the profile, the fault schedule. The world and the schedule decide the arm. A quiet arm gives a quiet run; an armed arm gives an armed run, which is paired with a control run. Each run writes one `record.json`.

**Seed.** `-seed N` (the CLI sets `DSTSEED`) picks the run seed; when set it replaces the bench's
`Seeds`, and the bench's own seeds run otherwise (fallback `42` if it declares none). It seeds the
simulation RNG and the fault schedule.

**World.** `Bench.World(seed)` is pure; its JSON is recorded in `world`, and `DSTWORLDS=1-10` lists
worlds without running. A pin (`-pin nodes=3` or `DSTPIN`) forces a scalar knob; `VerifyPins` fails
if the world did not carry it, and `pinned` lists the names.

**Run.** One arm: install the planes, enter a `synctest` bubble, `Build`, `Drive`, `Checks`,
`Details`, `Stop`, settle.

**Record.** One JSON per arm at `<root>/<bench>/<exp>/<stamp>-s<seed>/record.json` (`exp` =
`Bench.Exp` or profile). `-record <root>` sets `DST_RECORD`; unset writes nothing. With a record
root set, a refused, failed, wedged or budget-aborted run still writes a row.

With the runtime seam present and active, the same source, overlay, cell and seed replay the same
check verdicts and fingerprint; see
[Architecture § What makes a run replayable](architecture.md#what-makes-a-run-replayable).

## 4. Why a run is deterministic

### The bubble gives time; the overlay gives order

`synctest.Test` isolates the bench in a bubble. `time` starts at midnight UTC 2000-01-01 and
advances only when every goroutine is durably blocked; a goroutine that can be unblocked from
outside is not, so an external process or outside channel can hang until the real budget ends it.
Inside, sleeps, timers and `time.Now` are virtual.

The bubble does not choose who runs next; Go 1.25+ randomises the remaining decisions. The runtime
overlay makes each decision a pure function of `(actor, site, ordinal)` — spawn-path hash, decision
name, visit count. A draw is addressed rather than taken from a stream, so the seed *is* the replay.

`go tool godes overlay gen` builds the overlay from the installed `GOROOT`; it is pinned to
`go1.27.3` and fails closed (`mkpatch.py` and `overlay verify` refuse another version). `go tool
godes bench` adds `-overlay` and the bench's tags (usually `dstseam`, plus `dstfault` for a fault
arm), and sets `GOMAXPROCS=1` and `GODEBUG=asyncpreemptoff=1`. It patches the host runtime, not the
target, and also pins timers, `math/rand`, UUIDs, automatic GC triggers and selected syscalls (the
[overlay README](https://github.com/lawRathod/GoDES/blob/main/runtime_overlay/README.md) lists
them).

### The seams

A seam is a narrow place where real code and the simulator meet.

| seam | what crosses it | installed by |
|---|---|---|
| runtime overlay | goroutine order, timers, `math/rand`, UUIDs, selected syscalls, `net` dial/listen | `-overlay` plus `dstseam` |
| `net/seam` | loopback sockets, and message delivery on the simulation clock | the runner's `seam.Install`, linknamed into the patched `net` package |
| fault planes | machine, transport and message decisions | `machine.Install`, the `net/seam` policy, or the bench's own wrapper |

`net/seam` simulates declared addresses (loopback, localhost and the wildcards by default, or
`DeclareHost`); a dial elsewhere reaches the kernel and is recorded in `network.bypasses`, so a
non-zero count means the run is not fully simulated. `export/seam` is the read-only bridge that
reports whether the seam is present and active, and reads its counters.

### What is not deterministic

- **The teardown tail.** Goroutine exits are not traced, so the end-relative tail does not
  reproduce; the overlay README calls this "not full schedule determinism". Checks and fingerprints
  can still match; it is not a byte-identical trace.
- **Wall-clock facts.** `at`, `wall_ms` and the run-directory stamp are real time; the budget is a
  real timer outside the bubble. `horizon_ms` is the virtual length the bench asked for.
- **Measurements.** The gate compares fingerprints (checks plus envelope), not `series` or
  `details`; a bench that wobbles there can still pass. That determinism is the bench author's job.
- **A second bubble or a real clock.** A second bubble can inherit the first's run queue, so
  process-global targets run one arm per process. A `runner.Bench` always bubbles; a real-clock run
  is not a bench. One processor and async preemption off are assumed; `go tool godes bench` sets
  both, and a race-detector build is outside the claim because `-race` randomises the run queue.

## 5. Faults: planes, profiles, doses

A fault is declared: a primitive at a site, over a window, with a rate or a magnitude, drawn from
the seed. Nine primitives exist — delay, drop, fail, duplicate, reorder, stall, skew, collapse,
overload — but each plane implements a subset, and an adapter refuses what it cannot honour.

| plane | sites | installed by | what it implements here |
|---|---|---|---|
| machine | `machine.clock`, `machine.timer`, `machine.sched`, `machine.io`, `machine.rand` | the patched runtime (`faults/machine`) | clock scale/skew; deadline scaling and timer drops; run-queue and semaphore drops; I/O delay/fail; random collapse |
| transport | `transport.dial`, `transport.write`, `transport.accept` | the `net/seam` policy | delay, drop, duplicate and fail on dial; delay, drop and duplicate on write; `accept` is declared but no policy reads it; reorder, stall and overload are refused |
| message | `message.rpc` | the bench's own RPC wrapper | duplicate and delay per RPC; the runner does not install this plane |

A **profile** is a named list. `quiet` declares nothing; `degraded` declares 2% write drops, a 5 ms
write delay, timers at 80% of their deadline, and a 1.5x clock advance in [2,4) s; `adversarial`
adds a 2 s write partition on [1,3) s, 0.5% run-queue drops, 5% lost-wakeup drops and a full random
collapse. A profile can name a site your bench never reaches; the fault is still recorded, but its
coverage reports `unreached` (or `no_plane` when the build lacks that plane).

The numbers are the **dose**. `DSTDOSE` multiplies `Scale` and `Offset` (not `Rate`); `1` is as
declared. `DSTRATE` overrides `Rate`, `DSTWINDOW` the window, and `DSTANCHOR=drive` anchors
unanchored non-machine windows, skipping machine ones. `DSTDOSE`, `DSTRATE` and `DSTWINDOW` refuse a
non-identity value that would change nothing.

**Declared / reached / fired.** `declared` is the number of declarations the runner assigns to the
plane; `reached` says the plane saw the window (transport: once per declaration; machine: its
activation or decision counter); `fired` is the number of decisions the fault took. An armed run
prints `faults=D/R/F transport=D/R/F machine=D/R/F`; a transport fault that never met the seam is
`unreached` (or `no_plane` without the transport plane). If `fired` is 0, `fault_delivered_the_dose`
fails — the episode the run exists to measure never happened. With nothing armed the same check is
`NA`.

## 6. Evidence: checks, controls and the record

**Checks.** Each check is `PASS`, `FAIL` or `NA`: evidence available and invariant held; evidence
available and invariant broke; evidence absent, so the check recused itself. `NA` is not a pass. A
`FAIL` in a fault-free arm fails the Go test; in an armed arm it is logged and recorded, because
the fault may be the finding. Every run also gets `fault_delivered_the_dose`.

**Controls.** When a profile arms anything, the same world runs twice: `armed` with the schedule
and `control` without it, same episode window; the armed row carries `fingerprint_control`. Equal
fingerprints mean the fault fired N times but the evidence is identical — the cell cannot witness
it. With `Determinism` (and not `OneBubblePerProcess`), `control-again` (or `quiet-again`) reruns
it; a moved fingerprint fails the gate, which is claimed only when the runtime seam is present and
active. There is no determinism flag in the record: the `-again` arm is the evidence.
`OneBubblePerProcess` runs only `armed`; its control is a separate `DSTFAULTS=quiet` run joined on
`(bench, seed)`.

**Fingerprint.** The first 16 hex characters of a SHA-256 over check name/state plus the envelope.
It excludes measurements, details, seed and arm; it is a gate, not a run ID (the record carries
those separately).

**The record has two tiers.**

| tier | contents | who reads it |
|---|---|---|
| common | identity, `world`, `checks`, `faults`, `network`, `series`, `phases`, `regime`, `deadlines`, `envelope`, `fingerprint` | any generic reader; `series` has one entry per measure, with `unit` and points carrying `at_ms` |
| bench | `details` and sidecars written under `Env.RunDir` | that bench's own analysis |

A normal row has `schema_version` 1. `series` holds the plot-shaped numbers; `details` only what the
bench understands. A row is still written for a refused, setup-failed, run-failed, wedged or
budget-aborted run: `outcome` (or `wedge`) names it, and `unread` says when the counters could not be
read. See [Writing good benches § The record](writing-benches.md#the-record) for the path and field
rules.

## 7. Glossary

| term | meaning |
|---|---|
| **arm** | one execution of one world under one fault condition: `quiet`, `armed`, `control`, or a `-again` repeat. See [Writing good benches](writing-benches.md#what-a-run-line-must-say). |
| **cell** | the unit a table row names: one bench, one world and one fault declaration, run at one or more seeds. See [Architecture](architecture.md#what-makes-a-run-replayable). |
| **world** | the config a seed draws through `Bench.World(seed)`, plus pins. See [Write a bench](../get-started/bench.md). |
| **seed** | one int64 that seeds the simulation RNG and the fault schedule; fallback `42`. See [Reference](../reference/cli.md). |
| **bubble** | a `testing/synctest` bubble: isolation plus a virtual clock. See [Architecture](architecture.md#2-the-runtime-overlay). |
| **overlay** | the generated patched `GOROOT` that pins scheduling and runtime decisions; pinned to `go1.27.3`. See [Architecture](architecture.md#2-the-runtime-overlay). |
| **seam** | a narrow interception point for the runtime, the network or a fault plane. See [Architecture](architecture.md#3-the-seams). |
| **plane** | a group of fault sites with one installer: machine, transport or message. See [Architecture](architecture.md#3-the-seams). |
| **profile** | a named list of fault declarations, such as `quiet`, `degraded` or `adversarial`. See [Reference](../reference/cli.md). |
| **dose** | the quantitative part of a fault declaration; `DSTDOSE` scales its magnitude. See [Reference](../reference/cli.md). |
| **pin** | a forced world knob (`-pin name=value`); the record lists the forced names. See [Write a bench](../get-started/bench.md). |
| **record** | one JSON row per arm, under `<root>/<bench>/<exp>/<stamp>-s<seed>/`. See [Writing good benches](writing-benches.md#the-record). |
| **fingerprint** | a 16-hex digest of check verdicts plus the envelope; a determinism gate, not a run ID. See [Writing good benches](writing-benches.md#the-record). |
| **envelope** | the bench-declared stable facts included in the fingerprint; an empty one leaves only the verdicts. See [Writing good benches](writing-benches.md#the-eight-dimensions). |
| **NA** | a recusal: the evidence was absent. Not a pass. See [Limits](limits.md#claims). |
