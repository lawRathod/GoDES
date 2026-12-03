# GoDES

**Deterministic, replayable discrete-event simulation for metastable failures in Go
distributed systems.**

GoDES runs unmodified Go services — real `hashicorp/raft`, real etcd, real Temporal, real
Tasqueue — on a simulated clock and a simulated network. A run is a seed, a world and a record;
the same seed replays the same decisions, and the record says what happened.

This site is the narrative documentation. The API reference is served by `make docs-api` (or
[pkg.go.dev](https://pkg.go.dev/github.com/lawRathod/GoDES)).

## Start here

| If you want to… | Read |
|---|---|
| understand the idea in five minutes | [Architecture](architecture.md) |
| run one experiment | [Experiments](experiments.md) |
| see what a bench must declare | [Bench standard](bench-standard.md) |
| read the case studies | [Temporal](case-studies/temporal.md) · [etcd](case-studies/etcd.md) · [raft](case-studies/raft.md) |
| know what is *not* claimed | [Limits](limits.md) |
| cite or archive it | [Citation](citation.md) · [Artifact](artifact.md) |

## The shape of a run

```mermaid
flowchart LR
  A[Unmodified Go service] --> B[Go runtime overlay]
  B --> C[Synctest bubble<br/>virtual clock]
  C --> D[Network seam<br/>and fault planes]
  D --> E[Bench: workload, world, checks]
  E --> F[record.json<br/>series + checks + fingerprint]
```

The service is not reimplemented. The overlay pins the runtime decisions that would otherwise be
random, the bubble virtualises time and I/O, and the bench declares the world, the workload and
the faults. The record is the evidence; a table row is a query over records.

## What is in the repository

| Path | What it is |
|---|---|
| `core/` | simulation engine: `SimTime`, scheduler, event loop, RNG |
| `faults/`, `net/`, `export/` | fault vocabulary, network seam, runtime export hooks |
| `observe/`, `simtest/` | measurement and determinism harness |
| `runtime_overlay/` | the generated Go runtime overlay |
| `spotlight/` | real systems in the simulator, one bench per system |
| `k8s/` | the same findings as cluster scenarios |
| [`THESIS.md`](https://github.com/lawRathod/GoDES/blob/main/THESIS.md) | one `repro` entry per thesis experiment |
| [`EXPERIMENTS.md`](https://github.com/lawRathod/GoDES/blob/main/EXPERIMENTS.md) | one command per thesis cell |
| [`REPRODUCTION-REPORT.md`](https://github.com/lawRathod/GoDES/blob/main/REPRODUCTION-REPORT.md) | measured vs thesis |

## Status

Academic prototype, actively developed for a Master's thesis on metastability. The engine and
the etcd/raft/Temporal/Tasqueue benches are usable; the API is not yet frozen. See
[Limits](limits.md) before quoting a number.

## License

MIT. See [LICENSE](https://github.com/lawRathod/GoDES/blob/main/LICENSE).
