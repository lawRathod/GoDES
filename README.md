# GoDES

[![CI](https://github.com/lawRathod/GoDES/actions/workflows/test.yml/badge.svg?branch=main)](https://github.com/lawRathod/GoDES/actions/workflows/test.yml)
[![License: MIT](https://img.shields.io/badge/license-MIT-blue.svg)](LICENSE)
[![Docs](https://img.shields.io/badge/docs-Hugo%20%2B%20Hextra-3a3fb0)](docs/index.md)
[![Go](https://img.shields.io/badge/go-1.27-00ADD8)](go.mod)

**GoDES runs your Go system on a virtual clock and a simulated network so you can study it
deterministically: the same seed replays the same checks and fingerprint, and every run leaves a
record.**

Unlike a simulator that asks you to rewrite the system in a DSL, GoDES keeps the real goroutines,
channels, timers and sockets and virtualises the runtime around them. The system under test is your
Go code, including etcd's embedded server or Temporal's server and SDK.

> **Status:** research prototype. The engine and the benches are usable; the API is not frozen.
> Read [Limits](docs/learn/limits.md) before quoting a number from a run.

## Try it

You need Linux amd64, `git`, `python3`, and Go **1.27.4** (primary) or **1.27.3** (also supported).
The runtime overlay is generated from the installed `GOROOT`.

```sh
git clone https://github.com/lawRathod/GoDES.git && cd GoDES
go tool godes overlay gen                              # once per clone and Go toolchain
go tool godes bench kvstore -seed 1                    # the 3-node example; under a second once built
go tool godes bench kvstore -seed 1 -record out/kv      # the same run, with record.json and a timeline
go tool godes view "$(find out/kv -name record.json | head -1)"
```

`kvstore` is a three-node replicated key-value store with a lease-elected leader, a write-ahead log
on each node's simulated disk, and an open-loop client. It is the tour: five planted bugs, each
with its named failing check and its replay, shrink and atlas recipe. Start with
[`examples/kvstore/README.md`](examples/kvstore/README.md).

## Two ways in

| You have | Path | Start |
|---|---|---|
| a Go test for a service or a protocol | **`godes.Run`**: an ordinary test run over many seeds inside the simulated world, with `go tool godes test` supplying the overlay and build tags | [Run your Go service](docs/get-started/bench.md) |
| a system that needs a declared world, workload, checks and series | **`runner.Bench`**: the bench API the examples and real-system benches use | [Writing good benches](docs/learn/writing-benches.md) |

Both paths share the same engine and record. A seed is one world: it draws the configuration and the
fault schedule. `godes.Run` gives each seed its own process; a bench's seeds run as separate arms.

## What you get

- **Deterministic replay.** One processor, a generated Go runtime overlay and a per-run seed pin
  scheduling, timers, `math/rand` and selected syscalls. `go tool godes replay record.json` reruns
  the exact world and verifies its fingerprint and trace digest.
- **Faults as declarations.** Network delay, loss, duplication, reorder, partitions, resets and
  bandwidth; machine scheduling, timer and clock faults; disk faults; and node-targeted
  `crash.process`, `crash.host` and `pause`. Each armed fault reports whether it reached your code
  and fired.
- **Checks that can fail.** `PASS`, `FAIL` or `NA` (no evidence), each with a failing control.
- **A record for every run.** Checks, world, fault schedule, series, timeline, build identity and
  the inputs replay needs.
- **Real systems as examples.** [etcd](docs/examples/etcd.md) and
  [Temporal](docs/examples/temporal.md) run as the libraries' own servers.

A replay is a rerun that must produce the same fingerprint and trace digest. It is not a
byte-identical trace in every case, and a seed alone is not a reproduction: the record also fixes
the toolchain, overlay, x/sys version, commit, launch and build tags. See
[Limits](docs/learn/limits.md).

## What is simulated, what is real

| | bench / `godes.Run` |
|---|---|
| clock | virtual |
| code under test | your real Go code |
| scheduler | pinned by the runtime overlay |
| network | simulated transport |
| storage | a per-node simulated disk with a durability boundary |

A run result is not a production rate. The full list is [Limits](docs/learn/limits.md).

## Documentation

- **Start:** [Docs home](docs/index.md) · [Install and check](docs/get-started/install.md)
- **Run your service:** [Run your Go service](docs/get-started/bench.md) · [The kvstore tour](docs/examples/bench.md)
- **Real systems:** [etcd](docs/examples/etcd.md) · [Temporal](docs/examples/temporal.md)
- **Experiments:** [Benchmarks and experiments](docs/guides/benchmarks-and-experiments.md)
- **Learn:** [How GoDES works](docs/learn/how-it-works.md) · [Architecture](docs/learn/architecture.md) · [Limits](docs/learn/limits.md) · [FAQ](docs/learn/faq.md)
- **Reference:** [CLI and environment](docs/reference/cli.md)

```sh
make docs-build  # build the Hugo site (warnings fail the build)
make docs        # serve it locally
```

The thesis reproduction is the `v0.1.0-thesis` tag; see [THESIS.md](THESIS.md) for which experiments
are ported to main.

## Citation

See [`CITATION.cff`](CITATION.cff).

## License

MIT, see [LICENSE](LICENSE).
