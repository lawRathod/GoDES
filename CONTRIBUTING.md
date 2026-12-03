# Contributing

GoDES is a research prototype. Small, evidence-backed changes are preferred over large refactors.

## Setup

```sh
make test-all
make vet vet-modules
make bench-modules
go tool godes bench list
go tool godes overlay gen
go tool godes overlay verify
```

The benches in the reproduction catalogue resolve from their modules. See [docs/experiments.md](docs/experiments.md).

## Before opening a PR

- `make all` is green. It regenerates and verifies the runtime overlay, so it requires the
  pinned Go 1.27.3 toolchain.
- A bench change keeps `make bench-check BENCH=<name>` green.
- A new check has a failing control in the bench's `checks_test.go`.
- A new experiment is a `runner.Bench` cell or a pinned arm, not a shell driver.
- A user-visible claim has a record or a linked experiment, not just prose.

## Documentation

```sh
make docs        # MkDocs site, opens a browser
make docs-api    # pkg.go.dev-style API site, opens a browser
make artifact    # bundle the thesis records
```

The narrative docs live in `docs/`; the experiment catalogue is `EXPERIMENTS.md`.

## Commit messages

Use the imperative mood and a scope: `bench(raft): record contact age`, `docs: ...`,
`fix(etcd): ...`. Keep unrelated changes in separate commits.
