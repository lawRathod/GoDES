# Contributing

GoDES is a research prototype. Small, evidence-backed changes are preferred over large refactors.
`AGENTS.md` is the current source of truth for commands, flags and repository rules; read it before
changing the runtime or a bench.

## Setup

Linux amd64, `git`, `python3`, and Go **1.27.4** (primary) or **1.27.3** (also supported). Run the
repository setup once:

```sh
bash .agents/setup
```

That installs the pinned Go, golangci-lint and Hugo extended, downloads every module, generates
the runtime overlay and prepares the docs site. If the hook did not run, the manual sequence is:

```sh
make overlay
make check-toolchains
go tool godes bench list
```

Keep the Go that generated the overlay first on `PATH` for every later run; an overlay from one Go
installation does not link with another, even at the same version.

New to benches? Start with [docs/get-started/bench.md](docs/get-started/bench.md) and
[`examples/kvstore`](examples/kvstore/README.md), which runs with:

```sh
go tool godes bench kvstore -seed 1
```

## Before opening a PR

- `make all` is green. It regenerates and verifies the overlay, checks the toolchains and scripts,
  formats, lints, builds, vets, runs the unit tests, compiles every module and the tagged bench code,
  and runs the shrink proof.
- `make check-conformance` runs the same conformance bodies on the host build and the simulated
  build.
- A bench change leaves `make check-kvstore` or the bench's own determinism cells green. A new check
  has a failing control in the bench's `checks_test.go`.
- A new experiment is a sweep spec (`experiments/*.json`) or a pinned `runner.Bench` cell, not a
  shell driver. Shell and Python scripts live only under `runtime_overlay`.
- A record you quote was made by a command in the PR and passes `go tool godes record check`.
- A user-visible claim has a record or a runnable example, not only prose.
- If a change touches the runtime overlay, run `make check-overlay` and `make mutation-gate`; every
  recipe must still be caught by a contract.
- Do not edit generated files under `runtime_overlay/patch/` by hand. `make goldens` and
  `make overlay` are the deliberate ways to change a generated table or patch.

Useful focused targets:

```sh
make check-kvstore
make check-conformance
make check-record-goldens
make check-crash-proofs
make check-net-faults
make check-shrink
```

The full list and what each proves is in `AGENTS.md`.

## Documentation

```sh
make docs        # serve the site locally
make docs-build  # build it with Hugo (warnings fail the build)
```

The docs live in `docs/` and the site configuration in `docs/hugo.yaml`; Hextra is a Hugo module
under `docs/go.mod`. `make docs-build` must pass with no warnings, and it regenerates `llms.txt`
and `llms-full.txt` in the built site. A page that shows a command should show output you ran, on
main.

## Commit messages

Use the imperative mood and a scope: `docs: ...`, `fix(etcd): ...`, `faults: ...`. Keep unrelated
changes in separate commits.
