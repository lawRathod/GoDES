---
description: "The four GoDES layers (core, runtime overlay, seams, bench) and what makes a run replayable."
---

# Architecture

GoDES has four layers. Each one has a single job, and the boundary between them is what makes a
run reproducible.

```mermaid
flowchart TB
  subgraph SUT[System under test]
    S1[Real service code]
    S2[Goroutines, channels, timers, sockets]
  end

  subgraph SIM[Simulation]
    K[core.Simulation<br/>virtual clock + heap scheduler]
    R[core.RNG<br/>per-component substreams]
  end

  subgraph SEAM[Seams]
    O[runtime overlay<br/>scheduling, timers, rand, I/O]
    N[net/seam<br/>simulated transport]
    F[fault planes<br/>transport · machine · message]
  end

  subgraph BENCH[Bench]
    B[runner.Bench<br/>world · workload · checks]
    W[record.json<br/>series · checks · details]
  end

  S2 --> O
  O --> K
  K --> R
  S2 --> N
  N --> F
  F --> B
  B --> K
  B --> W
```

*Diagram, as text:* the system under test (real service code, goroutines, channels, timers, sockets) reaches the simulation through three seams. The runtime overlay (scheduling, timers, rand, I/O) feeds `core.Simulation`, which holds the virtual clock and the heap scheduler, and `core.RNG`, which holds the per-component substreams. Sockets go through `net/seam` (the simulated transport), then the fault planes (transport, machine, message), then the bench (`runner.Bench`: world, workload, checks). The bench drives the simulation and writes `record.json` (series, checks, details).

## 1. The deterministic core

`core.Simulation` owns a virtual clock and a heap of events ordered by time, with ties broken by a
`FrontierPolicy` (`FIFOPolicy` by default: component, task, then scheduling order). Time advances
only when the scheduler pops the next event. `core.RNG` derives each named substream from the run
seed, so adding a draw to one substream does not shift draws in another; draws within the same
stream do shift.

The API is deliberately small: `ScheduleAt`, `ScheduleIn`, `Step`, `Run`, `RunUntil`, `Now`. See
[`core/`](https://github.com/lawRathod/GoDES/tree/main/core).

## 2. The runtime overlay

`testing/synctest` gives virtual time and quiescence, but not *who runs next*. Go 1.25+ randomises the
remaining scheduling decisions on purpose. The overlay replaces those decisions with a pure
function of `(actor, site, ordinal)`, generated from the installed `GOROOT` by
[`runtime_overlay/mkpatch.py`](https://github.com/lawRathod/GoDES/blob/main/runtime_overlay/mkpatch.py).

It is toolchain-specific and fail-closed: a new Go release that moves an anchor stops the build
instead of silently skipping a patch. Regenerate it with:

```sh
go tool godes overlay gen
```

## 3. The seams

| seam | what it virtualises |
|---|---|
| runtime overlay | goroutine order, timers, `math/rand`, selected syscalls |
| `net/seam` | loopback connections used by a real client/server |
| fault planes | transport dials and writes, machine scheduling/timers/IO, message RPCs |

A fault is declared as a profile and a dose, not as a shell `tc` command. The runner records what
was declared, what reached the seam and what fired; an inert fault is reported rather than
counted as a result. See [`faults/`](https://github.com/lawRathod/GoDES/tree/main/faults) and
[`net/`](https://github.com/lawRathod/GoDES/tree/main/net).

## 4. The bench

A bench is a declaration, not a test suite. `runner.Bench` fixes the world the seed draws, the
workload, the checks, the stop condition and the record. The same runner writes the row that a
generic reader can plot and the `details` that only the bench understands.

The normative description is [`spotlight/README.md`](https://github.com/lawRathod/GoDES/blob/main/spotlight/README.md);
the short version is [Writing good benches](writing-benches.md).

## What makes a run replayable

Four things fix a run:

1. the source version,
2. the overlay built from the toolchain,
3. the cell (bench + world + fault declaration),
4. the seed.

Change any of them and it is a different run. The record carries all four in its identity, so a
table row can be traced back to a command.

## What is not abstracted

Services are not ported to a DSL, a process model or a mock. The real library runs: etcd's embedded
server and bbolt store, Temporal's server and SDK. That is deliberate, and it is the source of the
limits in [Limits](limits.md).
