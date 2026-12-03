# GoDES

[![CI](https://github.com/lawRathod/GoDES/actions/workflows/test.yml/badge.svg?branch=main)](https://github.com/lawRathod/GoDES/actions/workflows/test.yml)
[![License: MIT](https://img.shields.io/badge/license-MIT-blue.svg)](LICENSE)
[![Docs](https://img.shields.io/badge/docs-mkdocs--material-4051b5)](docs/index.md)
[![Go](https://img.shields.io/badge/go-1.27-00ADD8)](go.mod)

**Deterministic, replayable discrete-event simulation for metastable failures in Go distributed
systems.**

GoDES runs unmodified Go services — real `hashicorp/raft`, real etcd, real Temporal, real
Tasqueue — on a simulated clock and network. A run is a seed, a world and a record: the same seed
replays the same decisions, and the record says what happened.

Unlike a simulator that asks you to rewrite the system in a DSL, GoDES keeps the real goroutines,
channels, timers and sockets. It virtualises the runtime instead.

> **Status:** academic prototype for a Master's thesis on metastability. The engine and the
> etcd/raft/Temporal/Tasqueue benches are usable; the API is not frozen. Read
> [Limits](docs/limits.md) before quoting a number.

## Why

A service can survive a 15-second slowdown and then stay degraded for the rest of the day: retries
keep every slot busy, the downstream stays slow because every slot is calling it, and the backlog
grows while the dashboard looks almost normal. Reproducing that state on a real cluster is
expensive and the interesting interleaving is rare.

GoDES makes the interleaving a seed. It runs the real system over a virtual timeline, injects the
fault at the transport or machine plane, and writes a row with the checks, the series and the
details. A cell can be re-run; a case study can be traced from a table to a command to a record.

## What it does

- **Deterministic replay.** One processor, a generated Go runtime overlay and a per-run seed pin
  scheduling, timers, `math/rand` and selected syscalls. The same build and seed produce the same
  evidence; the record carries the build and seed.
- **Real systems, not models.** The bench hosts the library's own server: raft's transport, etcd's
  embedded member and bbolt store, Temporal's server and SDK, Tasqueue's server.
- **Faults as declarations.** Transport write/drop/delay/duplicate, machine scheduling/timers/IO,
  and message RPCs. An armed fault reports whether it reached the seam and fired.
- **Evidence, not vibes.** Each run writes `record.json` with the world, checks, fault engagement,
  series and the bench's own details. The bench standard is
  [`spotlight/README.md`](spotlight/README.md).

## Quick start

```go
package main

import (
	"fmt"

	"github.com/lawRathod/GoDES/core"
)

func main() {
	sim, _ := core.NewSimulation(42, core.FIFOPolicy{})

	sim.ScheduleIn(10, func(s *core.Simulation) {
		fmt.Println("first event at", s.Now())
	})
	sim.ScheduleIn(20, func(s *core.Simulation) {
		fmt.Println("second event at", s.Now())
	})

	sim.Run()
}
```

```sh
go run main.go
# first event at t=10
# second event at t=20
```

## Reproduce one result

One raft cell, the default-timing lease boundary. It needs no sibling checkout. The first run on
a machine needs `go tool godes overlay gen` once per toolchain; the generated mapping is not
committed.

```sh
RAFT_LOG=WARN DSTDOSE=0.512 DSTRATE=1000 DSTANCHOR=drive DSTWINDOW=1,0 \
LB_CELL=DEF-d256 LB_DELAY=256 LB_HB=1000 LB_EL=1000 LB_CM=10 LB_LEASE=500 LB_NODES=3 LB_CMDS=50 \
  go tool godes bench raft -faults slowlink -seed 1 -budget 200s \
  -record out/thesis/raft/def-d256 -- -run '^TestLeaseBoundary$' -timeout 260s
```

Expected: `applied=1/50`, eight lease resignations, contact age `510.0 ms`. The control at 254 ms
serves all 50.

`scripts/bench.sh` remains as a compatibility shim for the thesis command catalogue; the
canonical entrypoint is `go tool godes bench`.

The thesis index is [`THESIS.md`](THESIS.md): one entry per experiment with its claim, cells and
seed, and one command, `go tool godes repro <experiment>`, that runs them with their controls.
The per-cell catalogue — Temporal, etcd, raft, Tasqueue — is [`EXPERIMENTS.md`](EXPERIMENTS.md).
The measured results are [`REPRODUCTION-REPORT.md`](REPRODUCTION-REPORT.md).

## Case studies

| system | question | result |
|---|---|---|
| [Temporal](docs/case-studies/temporal.md) | can a 15 s slowdown leave a worker stuck? | two states — timeout loop and congestion; only a slot cap at the downstream knee removed both |
| [etcd](docs/case-studies/etcd.md) | what does a successful write cost the file? | the quota gates the allocated file, so a latch and an automated repair cycle follow |
| [raft](docs/case-studies/raft.md) | where do commits stop under a constant delay? | `2d > lease + 10 ms`; 256 ms one-way at the library defaults |
| Tasqueue | can a job disappear with no counter moving? | an unroutable job is consumed and dropped; a panicking handler exits the process |

## How it works

```mermaid
flowchart LR
  A[Unmodified Go service] --> B[Runtime overlay]
  B --> C[Synctest bubble<br/>virtual clock]
  C --> D[Network seam<br/>fault planes]
  D --> E[Bench: world + workload + checks]
  E --> F[record.json<br/>series + checks + details]
```

Four things fix a run: the source, the overlay built from the toolchain, the cell (bench + world +
fault declaration), and the seed. Change one and it is a different run.

## What is simulated, what is real

| | bench (`spotlight/`) | cluster (`k8s/`) |
|---|---|---|
| clock | virtual | real |
| scheduler | pinned by the runtime overlay | kernel |
| network | channel-backed by default; `transport=real` is opt-in | real TCP |
| storage | real bbolt on real files (tmpfs by default) | real ext4 volume |
| faults | declared profiles and doses | manifests (netem/Chaos) |
| identity | seed + fingerprint | `N` repetitions, no replay |

## Limits

The clock is virtual, the default network is simulated, the overlay is pinned to go1.27.3, and a
dormant cockroach bench shows a system GoDES cannot host. Not every fault is modelled. A bench result
is not a production rate. The full list, including the heavy 690 s cells and the cluster caveats,
is [Limits](docs/limits.md).

## Documentation

```sh
make docs        # narrative site (MkDocs Material), opens a browser
make docs-api    # pkg.go.dev-style API site (pkgsite), opens a browser
make docs-build  # build the site with --strict
make artifact    # bundle out/thesis for a release
```

With `kubectl` connected to a cluster, `make setup-cluster` prepares it for the thesis cluster
cells (see [k8s/THESIS.md](k8s/THESIS.md)); `make setup-cluster OBS=1` also applies observability.

- [Docs home](docs/index.md)
- [Architecture](docs/architecture.md)
- [Bench standard](docs/bench-standard.md)
- [Experiments](docs/experiments.md)
- [Limits](docs/limits.md)
- [FAQ](docs/faq.md)
- [Thesis experiment index](THESIS.md) · [Per-cell catalogue](EXPERIMENTS.md) · [Reproduction report](REPRODUCTION-REPORT.md)
- [Kubernetes cells](k8s/THESIS.md)

## Citation

See [`CITATION.cff`](CITATION.cff) and [Citation](docs/citation.md). A release plus its record
bundle is the citable artifact.

## License

MIT — see [LICENSE](LICENSE).
