---
title: "Limits"
description: "What a GoDES run does not claim: simulation not production, supported platform and Go versions, trace identity and pre-bubble memory, PCT on long runs, the strict crash.host model, the shared Temporal store, and the record that cannot be replayed."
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
