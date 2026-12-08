---
description: "Answers on how GoDES differs from plain synctest, what Go services can run, what deterministic covers, model versus bench, PASS/FAIL/NA, faults declared/reached/fired, installation and CI."
---

# FAQ

### How is this different from plain testing or `testing/synctest`?

Plain `go test` has no virtual clock and no control over interleaving. `testing/synctest` adds
virtual time and quiescence, but not who runs next; Go 1.25+ randomises the remaining scheduling
decisions. GoDES adds the runtime overlay, a simulated network, fault planes, checks and a record.
See [How GoDES works](how-it-works.md#4-why-a-run-is-deterministic).

### What kinds of Go services can I run?

A Go service that can run in one process inside a `synctest` bubble: goroutines, channels and
timers, with `Build` starting it and `Stop` making every goroutine leave, and sockets crossing
`net/seam`. A subprocess, or something that needs a real clock outside the bubble, is a blocker;
process-global state and a listener that insists on a `*net.TCPConn` need a workaround. See
[Write a bench](../get-started/bench.md) and [Limits](limits.md#simulation-not-production).

### What does "deterministic" cover, and what does it not?

It covers goroutine order (a pure function of actor, site and ordinal), timers, `math/rand`, UUIDs,
selected syscalls, and the record's checks and fingerprint. It does not cover the teardown tail,
wall-clock fields, or measurements outside the fingerprint, and a replay is not a byte-identical
trace. See [How GoDES works](how-it-works.md#what-is-not-deterministic) and
[Known gaps](limits.md#known-gaps).

### When should I model instead of running the real code?

Model when the system is not Go, cannot run in a bubble, does not exist yet, or you want one
mechanism rather than a whole service. A model runs on `core.Simulation`; a bench runs the real
code. See [Model a service](../get-started/model.md) and [Write a bench](../get-started/bench.md).

### What do PASS, FAIL and NA mean, and why is NA not a pass?

`PASS`: the evidence was available and the invariant held. `FAIL`: it was available and broke.
`NA`: it was absent, so the check recused itself. `NA` is not a pass because a green count would
claim a property nobody tested; read `na:` in the run line. A `FAIL` in a quiet arm fails the Go
test; in an armed arm it is recorded as a possible finding. See
[How GoDES works](how-it-works.md#6-evidence-checks-controls-and-the-record).

### Why is a seed alone not a reproduction?

A seed draws the world and the fault schedule, but a result also depends on the source version, the
overlay built from the toolchain, and the cell (bench, world and fault declaration). The record
carries all four. A seed without the build is not a reproduction. See
[Architecture](architecture.md#what-makes-a-run-replayable).

### What is a fault "declared / reached / fired"?

Declared: the run assigned the fault to a plane. Reached: the plane saw its window. Fired: the
fault took a decision. The run line prints `faults=D/R/F`; an armed fault with `fired=0` fails
`fault_delivered_the_dose`, and `unreached` or `no_plane` names an inert fault. See
[How GoDES works](how-it-works.md#5-faults-planes-profiles-doses).

### What do I need to install, and why is Go pinned to 1.27.3?

Linux amd64 (the documented platform), `git`, `python3`, and Go 1.27.3 exactly. The overlay is
generated from the installed `GOROOT`; `mkpatch.py` and `overlay verify` refuse another version,
and a moved runtime anchor is a hard failure. See [Install and check](../get-started/install.md)
and [Limits](limits.md#simulation-not-production).

### Can I run it in CI?

The repository's own CI runs `make overlay`, format and lint checks, build, vet, unit and
integration tests, and compiles tagged bench code on Ubuntu; it does not run the heavy bench cells.
A job of your own needs Go 1.27.3, Python 3 for `mkpatch.py`, and enough time and memory for the
cell. A short quiet cell is plausible; a long Temporal world is not. Running `go tool godes bench`
on a hosted CI runner is not tested by this repository. See
[Install and check](../get-started/install.md) and [Limits](limits.md#cost).
