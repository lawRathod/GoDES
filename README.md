# GoDES

[![CI](https://github.com/lawRathod/GoDES/actions/workflows/test.yml/badge.svg?branch=main)](https://github.com/lawRathod/GoDES/actions/workflows/test.yml)
[![License: MIT](https://img.shields.io/badge/license-MIT-blue.svg)](LICENSE)
[![Docs](https://img.shields.io/badge/docs-mkdocs--material-4051b5)](docs/index.md)
[![Go](https://img.shields.io/badge/go-1.27-00ADD8)](go.mod)

**GoDES runs your Go system on a virtual clock and a simulated network so you can study it
deterministically: the same seed replays the same checks and fingerprint, and every run leaves a record.**

Unlike a simulator that asks you to rewrite the system in a DSL, GoDES can keep the real
goroutines, channels, timers and sockets and virtualise the runtime around them. You can also
describe a system as a model on the core engine when you have no code, or when the code cannot
run in a simulator.

> **Status:** research prototype. The engine and the benches are usable; the API is not frozen.
> Read [Limits](docs/learn/limits.md) before quoting a number from a run.

## Two ways in

| You have | Path | Start |
|---|---|---|
| a mechanism, an idea, or a system that cannot run in a simulator | **Model a service**: events, processes and resources on `core.Simulation` | [Path 1](docs/get-started/model.md) |
| a Go service you want to run and perturb | **Run your Go service**: a bench runs the real code inside a `testing/synctest` bubble | [Path 2](docs/get-started/bench.md) |

```mermaid
flowchart LR
  A[Model a service] --> C[One simulation<br/>virtual clock · seed · fault planes]
  B[Run your Go service] --> C
  C --> D[record.json<br/>checks · series · fingerprint]
```

## Try it

You need Linux amd64, `git`, and Go **1.27.3** (the runtime overlay is pinned to it).

```sh
git clone https://github.com/lawRathod/GoDES.git && cd GoDES
go tool godes overlay gen                          # once per clone and Go toolchain
go tool godes bench ./examples/workerpool -seed 1  # a small worker pool; about a minute the first time
go run ./examples/retry-storm                      # a model: retries against a 3-slot server
```

The bench builds a service in a simulated world, drives it, checks its invariants, repeats the run
to confirm it is reproducible, and prints the outcome. Add `-faults degraded` to arm faults and
`-record out/` to write `record.json`. [Install and check](docs/get-started/install.md) reads the
output line by line.

`go tool godes bench` takes a registered bench name (`etcd`, `temporal`, ...) or any package
directory, including one in your own module.

## What you get

- **Deterministic replay.** One processor, a generated Go runtime overlay and a per-run seed pin
  scheduling, timers, `math/rand` and selected syscalls. The record carries the build and seed.
- **Faults as declarations.** Network delay, drop and duplicate; machine scheduling, timer and I/O
  faults. Each armed fault reports whether it reached your code and fired.
- **Checks that can fail.** `PASS`, `FAIL` or `NA` (no evidence), each check with a failing control.
- **Real systems as examples.** [etcd](docs/examples/etcd.md) and
  [Temporal](docs/examples/temporal.md) run as the libraries' own servers.

Replay means the same checks, envelope and fingerprint, not a byte-identical trace (the teardown
tail does not reproduce; see [Limits](docs/learn/limits.md#known-gaps)). Four things fix a run: the source, the overlay built from the toolchain, the cell (bench, world and
fault declaration), and the seed. Change one and it is a different run.

## What is simulated, what is real

| | bench | model |
|---|---|---|
| clock | virtual | virtual |
| code under test | your real Go code | your description of it |
| scheduler | pinned by the runtime overlay | event heap |
| network | channel-backed by default; `transport=real` is opt-in | none |
| storage | real files (tmpfs by default) | none |

A bench result is not a production rate. The full list is [Limits](docs/learn/limits.md).

## Documentation

- **Start:** [Docs home](docs/index.md) · [Install and check](docs/get-started/install.md)
- **Paths:** [Model a service](docs/get-started/model.md) · [Run your Go service](docs/get-started/bench.md)
- **Examples:** [model](docs/examples/model.md) · [bench](docs/examples/bench.md) · [etcd](docs/examples/etcd.md) · [Temporal](docs/examples/temporal.md)
- **Learn:** [DES primer](docs/learn/des-primer.md) · [How GoDES works](docs/learn/how-it-works.md) · [Architecture](docs/learn/architecture.md) · [FAQ](docs/learn/faq.md)
- **Reference:** [CLI and environment](docs/reference/cli.md)

```sh
make docs        # the docs site (MkDocs Material), opens a browser
make docs-build  # build the site with --strict
make docs-api    # pkg.go.dev-style API site (pkgsite)
```

## Citation

See [`CITATION.cff`](CITATION.cff).

## License

MIT, see [LICENSE](LICENSE).
