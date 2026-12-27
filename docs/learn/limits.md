---
title: "Limits"
description: "What a GoDES run does not claim: simulation not production, supported platform and Go versions, trace identity and pre-bubble memory, experimental automatic GC, PCT on long runs, the strict crash.host model, the shared Temporal store, and the record that cannot be replayed."
type: docs
weight: 5
---

GoDES runs a system on a simulated clock, network and disk. This page lists what a result does not
say, so it is not read as more than it is.

## Simulation, not production

- **The clock is virtual.** A 690 s world is not 690 s of wall time. A duration measured in a run is
  a simulation duration.
- **The network is simulated.** A latency, loss rate or refusal is a latency the model injected.
- **The disk is simulated.** File bytes live in `memfd` objects with a durability boundary. An fsync
  count, a torn write or a crash result is the model's, not a measurement of your filesystem.
- **The scheduler is pinned.** Determinism comes from one processor, the runtime overlay and a seed.
  A run on more than one processor, or without the overlay, is not the same claim.
- **The CPU ledger is a cost model.** Busy time is dispatches, syscalls, bytes and messages times
  committed rates; it is not a measurement of the host.
- **No formal proof.** The simulator is tested against its own contracts; it is not a verified model.
- **`NA` is not a pass.** A check that recuses says it had no evidence.

## Platform and toolchain

- **Linux amd64 only.** The overlay fails closed when it is generated or built for another
  platform; it does not silently run stock.
- **Go 1.27.4 is primary; Go 1.27.3 is also supported.** The overlay is generated per release and
  refuses any other version. A new Go release is a deliberate bump, not a drop-in.
- **The overlay is generated from the installed `GOROOT`.** An overlay from one Go installation
  does not link with another, even at the same version. Keep the generating Go first on `PATH`.
- **`-race` is not a replay build.** The race detector randomises the run queue. A race build can
  run and its checks can pass, but its schedule is not a replay.

## Trace identity and pre-bubble memory

Addresses inside the bubble depend on the process's live set before the bubble starts. A system that
breaks ties by address — Temporal's matching is one — can trace differently when that live set
changes. In the differences observed during the evaluation, only event order changed (6 to 556
events out of about a million); fingerprints and checks never changed.

Replay enforces the same launch through the launch digest, binary hash, build tags, closed
environment and canonical record path, so a new leak fails replay loudly rather than passing as the
old run. **The root fix is shelved:** a seeded bubble arena on branch `spike/bubble-allocator-gc`
passes the address contract under GC but hangs in span sweeping and finalizers on the etcd partition
run. Revisit it if a user hits a leak the guards do not name.

A replay verifies the fingerprint and the trace digest. It does not claim a byte-identical
`trace.events` file: a park event's `site` is a caller PC and is diagnostic, outside the trace hash.

## Automatic GC is experimental

By default the overlay drops every automatic GC trigger, so a run's heap only grows.
`DST_AUTOGC=1` turns automatic GC back on, as an experiment for memory relief. A cycle starts each
time the bubble's goroutines have allocated another `DST_AUTOGC_STEP_MIB` (default 64) since the
last one, and it stops the world for marking and sweeps every span before the program resumes. The
program sees each cycle as one atomic step at a point of its own allocation sequence, and the pause
costs no virtual time.

The stock trigger compares the runtime's live-heap total with a goal. That total also counts bytes
from before the bubble and from goroutines outside it, and is checked only when a shared allocation
cache refills, so a cycle would start at a point that moves with host timing. The runtime's own lazy
interface caches are left out of the count too, because whichever goroutine first needs an entry
builds it. The mark worker's scheduling, mark assists and proportional sweeping follow host clocks,
but with the world stopped none of them interleave with program goroutines.

Peak memory on seed 1, with the run's own verdict unchanged in every row:

| Cell | Off | 16 MiB step | 64 MiB step | 256 MiB step |
| --- | --- | --- | --- | --- |
| etcd metastable cluster | 1,571 MB | 345 MB (76 cycles) | 359 MB (19 cycles) | 564 MB (4 cycles) |
| Temporal zombie storm | 2,745 MB | | 2,024 MB (35 cycles) | |

### A program that allocates by address can still diverge

The cycle points are a function of the program's allocations, and those are a function of the seed
only when the program never branches on a pointer's address. Some do. Protobuf's `needsInitCheck`
cache is a `sync.Map` keyed by descriptor pointers, and whether a store grows its trie depends on
the pointers' address bits. Addresses still follow the pre-bubble heap (see the section above), so
two processes of one seed can allocate one trie node more or less. Without GC that reorders a few
events; with a byte-count trigger it moves a whole cycle, and the run after it differs.

Measured with the host saturated by other work, `godes bench determinism -n 3` on the etcd
metastable cell matched on seeds 1 and 3, and seed 2 split in about one run in three. kvstore
matches on every seed, and `make check-autogc` runs it with a 2 MiB step in CI. The seeded bubble
arena on branch `spike/bubble-allocator-gc` removes the address dependence and is the fix. Until it
lands, use the knob to fit a large run in memory, not for a record that must replay.

### Other limits

- **GC points are visible to the program.** Finalizers and cleanups run, weak pointers clear and
  `sync.Pool` empties at each cycle, so a system that relies on them behaves differently with the
  knob on. The vfs itself relied on it: a dropped file wrapper's cleanup closed a synthetic `/proc`
  descriptor its owner still held.
- **The GC is not the stock one.** Cycles are stop-the-world and paced by the step, not by
  `GOGC`, and `GOMEMLIMIT` does not start one. GC work is not charged to any node's `cpu`.
- **The runtime's GC work is not in the trace.** A mark worker's idle parks follow host timers, so
  they are left out of the trace hash; the claim is that the program's schedule reproduces.

## PCT on long runs

Real PCT's guarantee is weak on whole-system runs. With d=2 its bound is about \(1/(n \cdot k)\),
and `k` is about 89,000 scheduling steps for kvstore. A long run makes `k` large and the chance of a
change point landing inside the run smaller. One kvstore race record used a 2,000,000-step budget;
its single change point was 937,922 while the run made 89,136 decisions, so the point fell beyond
the run and `pct_change_points_reached` failed. PCT suits short, focused cells, not a whole-system
search.

The `adversarial` and `flakydisk` profiles do not fit kvstore: `adversarial` strands the drive, and
`flakydisk` faults reads that kvstore only does at startup. They are valid profiles for other
worlds; they are not a useful default here.

## The strict crash model

`crash.host` follows POSIX strictly: only a completed `fsync` persists. This is harsher than a
journaled Linux filesystem, where a later data fsync may also commit earlier metadata (ext4
`data=ordered`, XFS and btrfs). An ordered-journal crash mode is not implemented. A `crash.host`
finding is therefore a statement about the strict model, not automatically about a real filesystem.

The etcd `member/` fsync observation is a concrete case: it reproduces under `crash.host` but is
**unverified on real filesystems** and is not a confirmed etcd bug. See
[the etcd page](../examples/etcd.md#the-member-fsync-observation).

## Multi-node Temporal

`TEMPORAL_PINS=layout=multi` gives each Temporal service its own simulated node (frontend, history,
matching, internal worker) plus the SDK worker and downstream: six nodes. The four services share
one embedded SQLite database in the harness process, because SQLite has no network form and a
per-node mount cannot be shared. A crash or pause of a service node therefore does not roll back or
freeze that database; it stops and restarts the service's goroutines over the same store. Treat a
store-level result under the multi layout as a service-level result, not a test of a separate
database node.

## Cost and sampling

Long Temporal cells are expensive. Sampling a 690 s virtual run every 1 s used about 6 GB and was
OOM-killed on a 7 GB machine; the evaluation reran at 5 s sampling. Use `TEMPORAL_SAMPLE_MS` to
bound the sample rate, run one heavy cell at a time, and give the cell memory. Cold builds are
minutes: about 3 minutes for etcd and 14 to 26 minutes for Temporal.

## Old records

A record that predates the launch and binary fields cannot be replayed and is refused as
"predates replay". One such record (1,025,379 events, commit `e782224`) is known and unrecoverable.
A record from a dirty worktree is also refused: a commit alone does not name the code that ran.

## Claims

- **A run is not a production rate.** A latency or loss rate is a property of the simulated world.
- **A seed alone is not a reproduction.** The record also fixes the build and the cell.
- **A repeated fingerprint is not a proof of correctness.** It says the run reproduced, not that
  the system is right.
