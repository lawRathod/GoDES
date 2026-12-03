# Limits

This page is deliberately blunt. It is the same role Reynard's "Limits" section plays: a reader
should know what the tool cannot do before quoting a result.

## Simulation, not production

- **The clock is virtual.** A 690 s world is not 690 s of wall time, and a duration measured in a
  run is a simulation duration. The one exception is a cell that explicitly runs on a real clock
  or against a real cluster.
- **The network is simulated unless a cell says otherwise.** The default transport is
  channel-backed; `transport=real` is a separate, explicit world. A latency in the model is a
  latency the model injected, not a measurement of a real NIC.
- **The scheduler is pinned, not free.** Determinism comes from one processor, the runtime overlay
  and a seed. A run on more than one processor, or without the overlay, is not the same claim.
- **The runtime overlay is pinned to go1.27.3.** It is generated from `GOROOT`; `mkpatch.py`
  refuses any other toolchain, and an anchor move is a hard failure. A new Go release is a
  deliberate bump of the pin, not a supported drop-in.

## Scope

- **Four systems are in depth:** Temporal, etcd, raft and Tasqueue. nats, cockroach and asynq
  have benches, but they are not case studies in the thesis.
- **The cluster leg is a separate venue.** `k8s/` reproduces selected findings on real
  infrastructure; it has no seed and no fingerprint, so a cluster cell is `N` repetitions, not a
  replay. It is not run by `go test`.
- **Not every fault is modelled.** The planes cover transport write/drop/delay/duplicate, machine
  scheduling/timers/IO, and selected message RPCs. Kernel queueing disciplines, NIC behaviour,
  membership changes and encrypted protocols are not modelled.
- **The case studies are not a benchmark suite.** They answer specific questions about
  metastability; they are not a score for a production deployment.

## Reproduction

- **Benches build from their modules.** The benches resolve temporal, raft, nats, asynq, etcd
  and Tasqueue from their modules, so a clean clone builds. The cockroach bench is dormant: it
  needs a cockroach v26.2.7 source tree **and** a Go `< 1.27` toolchain (swiss linknames), so it
  is not part of the default or CI build; it remains as the example of a system GoDES cannot host.
- **Some cells are heavy.** A 690 s Temporal world did not finish in 10–15 minutes on a 9 GiB WSL
  VM under a 3 GiB cgroup. Run one cell at a time; see [Experiments](experiments.md).
- **The records are not in git.** `out/` is ignored. The artifact release is the durable copy;
  see [Artifact](artifact.md).
- **The case-study registers cite `.agents/experiments/...`.** That is the author's private
  research log; it is not in the public tree. The public evidence is the record bundle and
  `REPRODUCTION-REPORT.md`, not the private log.

## Claims

- **A bench result is not a production rate.** The thesis says this for Temporal's loss rate and
  for etcd's cluster numbers; the same caution applies to every latency.
- **`NA` is not a pass.** A check that recuses says it had no evidence, not that the property held.
- **No formal proof.** The simulator is tested against itself and against a cluster; it is not a
  verified model. The case studies are empirical.

## What would make a claim stronger

A cluster repetition, a second seed, an independent implementation, or a record that another
person can replay. The catalogue is written so that the first two are cheap and the third is
possible.
