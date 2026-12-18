---
title: "FAQ"
description: "Answers on how GoDES differs from plain synctest, what Go services can run, what determinism covers, godes.Run versus runner.Bench, PASS/FAIL/NA, replay refusals, installation and CI."
type: docs
weight: 6
---

### How is this different from plain testing or `testing/synctest`?

Plain `go test` has no virtual clock and no control over interleaving. `testing/synctest` adds
virtual time and quiescence, but not who runs next. GoDES adds the runtime overlay, a simulated
network and disk, fault schedules, checks and a record. See
[How GoDES works](how-it-works.md#2-why-the-interleaving-replays).

### What kinds of Go services can I run?

A Go service that can run in one process inside a `synctest` bubble: goroutines, channels, timers
and sockets, with a build function that starts it and a stop function that makes every goroutine
leave. A subprocess, a host clock or a runtime the bubble cannot close is a blocker. See
[Run your Go service](../get-started/bench.md) and [Limits](limits.md#simulation-not-production).

### What does "deterministic" cover, and what does it not?

It covers goroutine order (a pure function of the seed and the decision's address), timers,
`math/rand`, selected syscalls, the simulated transport and disk, and the record's checks and
fingerprint. It does not cover a byte-identical trace file, wall-clock fields or host facts outside
the bubble. See [How GoDES works](how-it-works.md) and [Limits](limits.md).

### Should I use `godes.Run` or a `runner.Bench`?

Use `godes.Run` when you already have an ordinary Go test. It runs each seed as a subtest and needs
no world declaration. Use a `runner.Bench` when you want a seed-drawn world, a declared workload,
series with units, phases and a story panel. The two share one engine and record. See
[Run your Go service](../get-started/bench.md) and [Writing good benches](writing-benches.md).

### What do PASS, FAIL and NA mean, and why is NA not a pass?

`PASS`: the evidence was available and the invariant held. `FAIL`: it was available and broke.
`NA`: it was absent, so the check recused itself. `NA` is not a pass because a green count would
claim a property nobody tested; read the `na:` count. In a quiet arm a `FAIL` fails the Go test; in
an armed finding cell it is recorded as the result.

### Why is a seed alone not a reproduction?

A seed draws the world and the fault schedule, but a result also depends on the source, the
toolchain and overlay, the build tags, the binary and the cell (bench or test, pins, environment,
scheduler). The record carries all of them, and replay refuses a different value by name. A seed
without the build is not a reproduction.

### Why does replay refuse a dirty worktree?

A commit does not name the code that ran when tracked files have uncommitted changes. The record
states `dirty: true`, and replay refuses it rather than pretend the commit reproduced it. Commit
your work before taking a record you intend to replay.

### What is a fault "declared / reached / fired"?

Declared: the run assigned the fault to a plane. Reached: the plane saw its window. Fired: the fault
took a decision. The run line prints `faults=D/R/F`; an armed fault with `fired=0` fails
`fault_delivered_the_dose`, and `no_plane` or `unreached` names an inert fault.

### What do I need to install, and why is Go pinned?

Linux amd64, `git`, `python3`, and Go 1.27.4 (primary) or 1.27.3 (also supported). The overlay is
generated from the installed `GOROOT`; `mkpatch.py` and `overlay verify` refuse another version,
and a moved runtime anchor is a hard failure. See [Install and check](../get-started/install.md)
and [Limits](limits.md#platform-and-toolchain).

### Can I run it in CI?

The repository's CI runs the overlay contracts and mutation gate, format and lint, build, vet, unit
and integration tests, the conformance suite, the record goldens, the kvstore determinism cells and
the etcd crash proofs on GitHub's ubuntu runners. A job of your own needs a supported Go, Python 3
for `mkpatch.py`, and enough time and memory for the cell. A short quiet cell is plausible; a long
Temporal world is not.

### Why is a check `NA` in a clean run?

A clean arm has no crash, no burst and no armed fault, so there is no evidence for durability,
expiry, recovery or a fault dose. The check recuses rather than claiming a property it did not test.
The armed cell is where that evidence exists; compare the two rows.
