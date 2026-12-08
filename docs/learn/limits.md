---
description: "What a GoDES run does not claim: virtual clock, simulated network, pinned Go version, unmodelled faults, determinism limits, platform, cost, and which benches are documented."
---

# Limits

GoDES runs systems on a simulated clock and network. This page lists what it does not do, so a
result is not read as more than it is.

## Simulation, not production

- **The clock is virtual.** A 690 s world is not 690 s of wall time, and a duration measured in a
  run is a simulation duration. A `runner.Bench` always runs in a virtual-clock bubble.
- **The network is simulated unless a cell says otherwise.** The default transport is simulated;
  `transport=real` is a separate, explicit world. A latency in the model is a latency the model
  injected, not a measurement of a real NIC.
- **The scheduler is pinned, not free.** Determinism comes from one processor, the runtime overlay
  and a seed. A run on more than one processor, or without the overlay, is not the same claim.
- **The runtime overlay is pinned to go1.27.3.** It is generated from `GOROOT`; `mkpatch.py` refuses
  any other toolchain, and a moved anchor is a hard failure. A new Go release is a deliberate bump
  of the pin, not a supported drop-in.
- **In an overlay build, automatic GC is refused.** A bench run has no GC pressure; memory use is
  unbounded in principle. That is a fidelity limit, not only a cost.
- **Some systems cannot be hosted.** A bench needs a Go service that can run in one process inside a
  `synctest` bubble, with `Build` starting it and `Stop` making every goroutine leave. The cockroach
  bench is dormant: it needs a CockroachDB v26.2.7 source tree and a Go `< 1.27` toolchain (swiss
  linknames), while the overlay is pinned to 1.27.3. It is not in the default or CI build.

## Which benches are documented

Two real systems are documented here: [etcd](../examples/etcd.md) and
[Temporal](../examples/temporal.md). Both are examples of what a bench can do, not a benchmark
suite. The walkthrough in [Write a bench](../get-started/bench.md) uses the small `example` bench.
Other directories under `spotlight/` — nats, raft, tasqueue, asynq and cockroach — contain code but
have no pages here, and this site claims nothing about their results.

## What is not modelled

- **Not every fault is modelled.** The planes cover transport dial and write decisions, machine
  scheduling, timers and I/O, and selected message RPCs. Kernel queueing disciplines, NIC behaviour,
  membership changes and encrypted protocols are not modelled.
- **Some declared sites are inert.** A profile may name `transport.accept`, but no accept policy is
  installed; the fault is recorded as `unreached`. See [Known gaps](#known-gaps).

## Determinism is not a full trace

- **The repeated evidence is the checks and the fingerprint.** Goroutine exits are not traced, so
  the end-relative teardown tail can differ between runs; see [Known gaps](#known-gaps).
- **Wall-clock facts are real.** `at`, `wall_ms` and the run-directory stamp are real time. The
  budget is a real timer outside the bubble; `horizon_ms` is the virtual length the bench asked for.
- **Measurements are outside the gate.** The fingerprint covers checks and the envelope, not
  `series` or `details`. A bench that wobbles there can still pass.
- **A second bubble inherits the first's run queue.** Process-global targets run one arm per
  process.

## Claims

- **A bench result is not a production rate.** A latency or loss rate from a run is a property of
  the simulated world, not a prediction for a deployment.
- **`NA` is not a pass.** A check that recuses says it had no evidence, not that the property held.
- **No formal proof.** The simulator is tested against its own invariants; it is not a verified
  model.

## Known gaps

These are places where the code is narrower than a plain reading of the docs:

- **The teardown tail is not reproducible.** The overlay traces scheduling decisions, not goroutine
  exits, so the last, end-relative part of a run (about 0.1% of events) can differ. Two runs can
  agree on checks and fingerprint and still not be a byte-identical trace. The overlay README calls
  this "not full schedule determinism".
- **`-race` is not a supported build.** `go tool godes bench` passes no `-race`, and the overlay
  README warns that the race detector randomises the run queue by design. A race build can still
  run and its checks can pass, but do not treat its schedule as a replay.
- **The determinism gate can be skipped.** If the build has no runtime seam, or the seam is off, the
  runner logs `determinism not claimed` and does not run the repeat arm; the row still exists and
  can be green. A `dstnet`-only build is not evidence of replay.
- **A `transport.accept` fault is inert in the runner.** A profile can declare delay, drop or
  duplicate there, but the `net/seam` policy consults only write and dial; the fault is reported as
  `unreached`.

## Cost

Some cells are heavy. A 690 s Temporal world did not finish in 10–15 minutes on a 9 GiB WSL host,
and the first Temporal build took 13m38s in the documented run. Run one cell at a time and give it
memory. See [Temporal](../examples/temporal.md) for the measured cost of its smallest cell.
