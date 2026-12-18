---
title: "Example: the etcd bench"
linkTitle: "etcd bench"
description: "The etcd bench: a real embedded etcd member on a simulated disk and network. The quota cell, the metastable showcase pair and its measured result, the burst threshold, crash proofs, and the unverified member/ fsync observation."
type: docs
weight: 3
---

The etcd bench hosts an embedded etcd **v3.7.2** member — its own raft, its own bbolt **v1.5.0**
store, and a real `clientv3` — in one process inside a `synctest` bubble. The network is the GoDES
simulated transport. Each member's data directory is a **simulated disk** mounted for its node: the
WAL, bbolt, `fsync` and the durability boundary are modelled, not a real filesystem.

That distinction matters for every result on this page. A crash rolls the mount back to its durable
image; a lost fsync or a torn write changes what survives. The host filesystem is not involved.

## Before you run

Go **1.27.4** or **1.27.3** and the generated runtime overlay are required; a stock clone has
neither. Run `go tool godes overlay gen` once and check it with `go tool godes overlay verify`; the
full setup is in [Install and check](../get-started/install.md).

The etcd bench is its own module. The cold first build takes about 3 minutes, almost all of it
compiling etcd; warm cells run in seconds to a few minutes depending on the horizon. Reserve 1 GB
and run one heavy cell at a time.

Most experiment drivers skip unless `GODES_EXPERIMENT` names them. The registered `etcd` bench
builds with `dstseam,dstfault` even for a quiet profile, because the scheduled node cells need the
fault seam.

## Run the quota cell

The cell fills a small member with 4 KiB values until a write is refused, then walks a fixed
episode — delete everything and compact, disarm the alarm, defrag — probing a write after each
step. `order` decides which remedy comes first.

```sh
GODES_EXPERIMENT=quota go tool godes bench etcd \
  -pin order=disarm-first -pin quota_bytes=524288 -pin value_bytes=4096 \
  -record out/etcd-quota -- -run '^TestQuota$' -timeout 15m
```

If the cell's quiet arm fails a check, the command exits non-zero: that is the measurement, not a
broken harness.

```text
BENCH etcd@seed1 arm=quiet profile=quiet checks=pass:3 fail:1 na:2
CHECK etcd@seed1 one_remedy_recovers_the_member FAIL 4 write after that disarm was still refused ("etcdserver: mvcc: database space exceeded") with db_size=536576 db_in_use=491520 alarms=NOSPACE
```

Read the row with `find` rather than guessing the stamp:

```sh
f=$(find out/etcd-quota -name record.json)
jq -r '.checks[] | "\(.state) \(.name) \(.detail)"' "$f"
```

## The metastable showcase

The showcase is a three-member cluster on a 2 MiB quota, six open-loop arrivals/s of 4 KiB values,
a 500 ms client deadline and a seeded exponential fsync mean of 20 ms. A 10 s burst of 1,500 extra
writes starts at 60 s. The control is the same world with no burst.

```sh
go tool godes sweep -spec bench/etcd/experiments/showcase/metastable-pair.json
go tool godes view out/showcase/etcd-metastable
```

Measured on seed 1 (2026-12-14), the pair separates exactly as the finding claims:

| Arm | Result |
|---|---|
| burst 1,500 | `state_outlasts_the_trigger` **FAIL**: 1,468 writes acknowledged late, 658 requests abandoned at the horizon, backlog 654, the alarm clear for 0 ms, 11 episodes, duty 0.551 over the last 300 s |
| control, no burst | `state_outlasts_the_trigger` **PASS**: 1,015 arrivals, all acknowledged inside the 500 ms deadline, backlog 0 |

The armed cell carries no fault schedule (the burst is a pin), so it is a quiet arm: its `FAIL`
fails the test and the cell exits 1. It is a finding cell, and the sweep still reports
`ok=2 failed=0` because both cells wrote valid records.

The burst-size threshold is a declared sweep of 0, 250, 500, 1,000 and 1,500 extra writes over
seeds 1–3:

```sh
go tool godes sweep -spec bench/etcd/experiments/showcase/metastable-threshold.json
go tool godes view out/showcase/etcd-burst-atlas
```

The low bursts recover, the 500-write arm recovers late, and 1,000 and over leave the alarm state
outlasting the trigger. The atlas makes the threshold visible; the spec note holds the exact
world.

## Crash proofs on the simulated disk

The etcd bench carries the crash models the rest of the suite relies on:

- `TestCrashSingle` and `TestCrashCluster` exercise a lost fsync and a follower/leader crash over
  the durable image.
- `TestCrashFsyncWindowSingle/Leader/Follower` drop every `fsync` for 200 ms, acknowledge writes
  inside the window, then crash with `crash.host`.
- `TestScheduledLeaderCrashHost` and `TestScheduledLeaderPause` target the elected leader with a
  node fault and require every acknowledged key to survive.

```sh
make check-crash-proofs
```

That target runs the crash cells in three processes for seeds 1, 2 and 3, then validates the rows.
`make check-fsync-window` and `make check-bootstrap-crash` are the focused proofs.

`crash.host` follows POSIX strictly: the disk keeps only what a completed `fsync` committed. It is
harsher than a journaled Linux filesystem, which may persist earlier metadata with a later data
fsync. Read a `crash.host` finding as a statement about that model, not automatically about ext4,
XFS or btrfs.

### The `member/` fsync observation

etcd v3.7.2's `TouchDirAll` (`server/etcdserver/bootstrap.go`) does not fsync the data directory
after creating `member/`. Under the `crash-bootstrap` cells (`make check-bootstrap-crash`) with the
pre-sync off:

- a **single member** loses the `member/` entry and the initial WAL file's name, refuses to start,
  and loses every acknowledged key (0 of 6 on seeds 1–10);
- a **three-member cluster** rejoins with the same member ID and catches up from the quorum, so
  every acknowledged key survives.

This is **unverified on a real filesystem**. ext4 `data=ordered`, XFS and btrfs may commit the
directory entry with the first WAL fsync, and no upstream issue has been filed. It is not a
confirmed etcd bug; treat it as a hardening question the model raises. Their checks fail by design.

## Pins and worlds

A pin forces one drawn knob; `-pin` beats `-pinfile`, and a later pin beats an earlier one. The
named worlds live in `bench/etcd/pins/`:

```sh
go tool godes bench etcd -pinfile bench/etcd/pins/thesis-duty.pins -pin rate=180
```

`godes bench etcd -pins` lists the knobs the bench accepts. `DST_WORKERS`, `DST_AUTOCOMPACT` and
the other `DST_*` world knobs are declared by the spec's `env` block and captured in the record, so
a replay restores them.

Other experiment drivers in the package (`churn`, `cluster`, `disk`, `lease`, `lifecycle`,
`metrics`, `peerdown`, `recovery`, `quota`, `metastable-bench`, `metastable-cluster`) select a cell
with `GODES_EXPERIMENT`. They are code, not a separate CLI.

## What this run does not claim

- The disk is simulated. A byte count, fsync rate or durability result is a property of the
  simulated disk, not a measurement of your SSD.
- The network is simulated. A latency or refusal is the declared world.
- The quota and metastable results are findings from one world and one seed unless the spec runs
  more. The pair and threshold specs name their seeds; read the record for the arm you quote.
- `NA` is not a pass. A quiet cell with no crash has no durability evidence.

## Next

- [Benchmarks and experiments](../guides/benchmarks-and-experiments.md): every spec and how to run it.
- [The Temporal bench](temporal.md): the other real-system example, including the six-node layout.
- [Limits](../learn/limits.md): what a simulated result does not say about production.
