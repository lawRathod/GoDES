# Changelog

All notable changes to GoDES are recorded here. The format follows
[Keep a Changelog](https://keepachangelog.com/en/1.1.0/), and the project uses
[Semantic Versioning](https://semver.org/).

## [Unreleased]

### Post-thesis work

One release note for the work after the `v0.1.0-thesis` tag. The changes are grouped by area; the
pull requests in each group are the evidence, not a per-change log. The thesis reproduction remains
the tag.

**Engine and layout.** The repository went from fourteen modules to five plus the overlay guard: a
standard-library-only root module, `bench/etcd` and `bench/temporal` as their own modules, and the
overlay check and audit modules. The model layer and the `core` engine moved out, the benches were
pruned to etcd and Temporal, and the CLI became one `go tool godes` with no user-facing shell
scripts. (#5, #12, #13, #14, #15, #16, #17)

**Overlay and toolchains.** The overlay generator now replaces whole-line anchors, verifies that
every recipe changed its file, supports a list of Go releases rather than one exact pin, and fails
closed on an unsupported platform or a stale overlay. Go 1.27.4 is primary and 1.27.3 is supported.
(#2, #6, #10, #11)

**Faults and nodes.** Faults can target a node or a link peer; the transport gained directed
partitions, connection reset and per-link bandwidth; the node plane gained `crash.process`,
`crash.host` and `pause`; clocks are per-node; disk faults cover lost fsync, torn writes and ENOSPC;
and a delay's jitter can be exponential (`Dist: exp`), with the `explatency` profile. A wedge
detector reports stuck goroutines instead of only a budget abort. (#3, #4, #32, #33, #34, #35, #68,
#70)

**Host virtualisation.** Every goroutine belongs to a simulated node. The seam virtualises the
clock, randomness, `uname`, pid/uid/gid, environment, hostname, `runtime.NumCPU`, `time.Local` and
`/proc/self`, and reports raw syscalls it did not virtualise. Map iteration and pointer-like keys
hash a seeded identity rather than a host address. (#8, #9, #18, #19, #20, #21, #30, #45)

**Scheduler and CPU.** The scheduler policy is selectable (`fifo`, `seeded`, `lifo`, `priority`,
`randprio:K`, and real `pct:d` with a change-point reachability check), and each node reports a CPU
ledger from a committed cost model; charged CPU can optionally advance the clock. (#22, #23, #24,
#26, #55, #66)

**Simulated disk.** Each node has a mount backed by `memfd`, a directory tree, a durability
boundary and a freeze/restore crash boundary, with a digest over logical paths and contents. The
etcd bench uses it for its member data directory and the crash proofs run on it. (#25, #27, #28,
#29, #31)

**Test API, replay and search.** `godes.Run` and `go tool godes test` run an ordinary Go test over
seeds in a module that needs no hand-written x/sys replace. Replay is rerun-and-verify: one attempt,
a closed launch environment, and refusal by name for a different toolchain, overlay, x/sys, commit,
dirty tree, binary hash, launch digest or build tag. Shrinking reduces the fault schedule only.
(#37, #38, #39, #43, #50, #52, #53, #58, #60, #61, #62, #63, #65)

**Viewer.** `godes view` draws a run from `timeline.ndjson`: per-node lanes, CPU, transport, fsyncs,
runnable and blocked goroutines, timers, fault shading, a story panel and a phase portrait; a sweep
root becomes an outcome atlas. (#40, #44, #47, #48, #49, #51, #54, #69)

**Showcase and evaluation.** `examples/kvstore` replaced `workerpool`: a three-node replicated
store with a queue, an open-loop client and five planted bugs, each with a named failing check. The etcd
metastable pair and threshold, the Temporal zombie storm, congestion worlds and the six-node
Temporal layout were recorded and replayed. The evaluation also found the etcd `member/` fsync
observation (unverified on real filesystems) and fixed seven GoDES defects along the way, including
pointer-address ordering, closed-channel adoption, replay inputs and pct reachability. (#36, #41,
#42, #46, #53, #56, #57, #59, #63, #64, #67)

## [0.1.0] - 2026-12-01

### Added

- Deterministic simulation core: virtual clock, heap scheduler, seeded RNG substreams.
- Runtime overlay generator for pinned goroutine scheduling.
- Fault planes (transport, machine, message) and network seam.
- Bench standard and real-system benches under `spotlight/`.
- Case studies: Temporal, etcd, raft; further findings: Tasqueue.
- Kubernetes scenarios for selected findings.
- Reproduction catalogue and measured-vs-thesis report.
