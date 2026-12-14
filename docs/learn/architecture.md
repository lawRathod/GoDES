---
description: "The GoDES layers: the godes test API, runner and bench harness, seed/faults/transport/VFS, the linkname seam, the generated runtime overlay and the godes CLI. What makes a run replayable."
---

# Architecture

GoDES has one engine. An ordinary test or a `runner.Bench` runs the real service inside a
`testing/synctest` bubble; a generated runtime overlay pins the interleaving; a seed draws the world
and the fault schedule; the run writes a record.

```mermaid
flowchart TB
  subgraph USER[Your code]
    T["godes.Run test"]
    B["runner.Bench<br/>world · workload · checks"]
  end

  subgraph ENGINE[Engine]
    R["runner<br/>lifecycle · record · timeline"]
    S["seed<br/>substream RNG"]
    F["faults<br/>schedule and planes"]
    N["net/fake + net/seam<br/>simulated transport"]
    V["vfs<br/>per-node disk"]
  end

  subgraph SEAM[Seam]
    I["internal/seam<br/>the only linkname layer"]
    O["runtime overlay<br/>generated GOROOT patch"]
  end

  T --> R
  B --> R
  R --> S
  R --> F
  R --> N
  R --> V
  I --> O
  R --> I
  N --> I
  V --> I
```

## 1. The test API and the bench harness

`godes.Run(t, godes.Options{...}, func(w *godes.World))` is the user-facing entry point. Each seed is
one subtest and one fresh process. `World.Node` labels a goroutine and everything it starts;
`Mount`, `Crash`, `Restart` and `VFSDigest` expose the per-node disk; `Schedule` is the resolved
fault schedule. The API is in [`godes.go`](https://github.com/lawRathod/GoDES/blob/main/godes.go).

`runner.Bench[S]` is the declaration the examples and real-system benches use: a world the seed
draws, `Build`, `Drive`, `Checks`, time series, phases, a story selection and the record hooks. A
test calls `runner.Run(t, bench)`; `godes.Run` builds on the same runner, so both paths share one
engine and one record format.

The runner owns the arm lifecycle: install the schedule, enter the bubble, build, drive, read the
checks, stop, settle, write the row. A quiet profile runs `quiet`; an armed profile runs `armed` and
its `control`; a bench with `Determinism: true` repeats them as `quiet-again` or `control-again` and
compares fingerprints.

## 2. Seed and faults

`seed/` derives every random stream from the run seed. Each named substream advances separately, so
adding a draw in one place does not shift another stream. The runtime overlay uses the same seed.

`faults/` holds the schedule and the profile vocabulary. A fault is a primitive (`delay`, `drop`,
`fail`, `torn`, `enospc`, `duplicate`, `reorder`, `stall`, `skew`, `collapse`, `overload`, `reset`,
`bandwidth`, `crash.process`, `crash.host`, `pause`) at a site (`machine.clock`, `machine.timer`,
`machine.sched`, `machine.io`, `machine.rand`, `vfs.disk`, `node`, `transport.dial`,
`transport.write`, `transport.accept`, `transport.conn`, `message.rpc`). A fault may name a node and,
at a link site, a peer. The schedule records declared, reached and fired counts.

## 3. Transport and disk

`net/fake` is the bubble's transport; `net/seam` installs it into the patched `net` package and
resolves addresses to nodes. A declared address (loopback, localhost and the wildcards) is
simulated; a dial elsewhere reaches the kernel and is counted in `network.bypasses`.

`vfs/` gives each node a mount backed by `memfd` objects, a directory tree and a durability
boundary. A file `fsync` commits; a crash rolls the mount back to its durable image; a lost fsync,
torn write or `ENOSPC` changes what reaches it. Names live in a per-run scratch tree; stat and
`/proc/self` are virtualised. Reads, including bbolt's mmap reads, go to the kernel object and are
neither charged nor faulted.

## 4. The seam and the overlay

`internal/seam` is the only package that uses `//go:linkname`. It probes whether the seam is present
and active, installs the transport, reports file cost and machine faults, and keeps the node table.
The runtime overlay under `runtime_overlay/` is generated from the installed `GOROOT`; it replaces
the runtime's ordering decisions with a pure function of the seed, and pins timers, `math/rand`,
selected syscalls and automatic GC triggers.

The overlay is toolchain-specific and fail-closed. `go tool godes overlay gen` regenerates it;
`go tool godes overlay verify` regenerates the patch and compares it with the tracked file. A build
without the overlay has no seam, and `godes.Run` refuses to run.

## 5. The CLI

`go tool godes` is the one command users run: `test` for an ordinary test, `bench` for a registered
bench or package directory, `sweep` for declared cells, `view` for a run or an atlas, `replay` to
rerun and verify a record, `shrink` to reduce a failing schedule, `record check` to validate rows,
plus `overlay`, `xsys`, `profiles`, `calibrate` and `docs`. There are no user-facing shell scripts.

## What makes a run replayable

A record fixes:

1. the source (`commit`, `dirty`, x/sys version),
2. the build (`toolchain`, `overlay` digest, build tags, binary hash, launch digest),
3. the cell (bench or test target, world, pins, fault schedule, scheduler, node declarations,
   environment),
4. the seed.

Replay rebuilds the command from the record, restores that environment and runs it once in a fresh
process. It compares the fingerprint and the trace digest. A different value in any of the first
three groups is refused by name: the toolchain, overlay, x/sys, commit and dirty tree before the
bubble, and the tags, binary and launch from the rerun's own record.

## What is not abstracted

Services are not ported to a DSL, a process model or a mock. The real library runs: etcd's embedded
server and bbolt store, Temporal's server and SDK, the kvstore's own TCP protocol. That is
deliberate, and it is the source of the limits in [Limits](limits.md).
