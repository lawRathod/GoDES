# Changelog

All notable changes to GoDES are recorded here. The format follows
[Keep a Changelog](https://keepachangelog.com/en/1.1.0/), and the project uses
[Semantic Versioning](https://semver.org/).

## [Unreleased]

### Added

- `docs/` site (MkDocs Material), `make docs`, `make docs-api`.
- Thesis experiment catalogue, reproduction report, and Kubernetes cell catalogue.
- `CITATION.cff`, `AUTHORS`, artifact bundle target.
- `make test-all`, `make build-modules`, `make vet-modules` and `make bench-modules`
  for the nested modules; CI runs them.
- `spotlight/etcd/third_party/etcd/client/pkg`: upstream `go.etcd.io/etcd/client/pkg/v3`
  v3.7.2 with the one-hunk transport seam patch, so the etcd bench builds and runs from a
  clean clone.

### Changed

- The Go module path is `github.com/lawRathod/GoDES` (was `github.com/law/GoDES`), matching the
  repository URL.
- The nats, asynq and etcd benches resolve from upstream module releases instead of local
  checkouts; the etcd bubble still needs a patched v3.7.2 checkout. `net/fakenats` pins the public
  Tasqueue fork by version.
- `.golangci.yml` is a v2 config again; format and lint are part of CI.
- The runtime overlay is pinned to go1.27.3; `mkpatch.py` refuses any other toolchain.
- Every `go.mod` in the repository declares `go 1.27.3`, and the vendored etcd module
  carries `toolchain go1.27.3` as well.
- `make all` regenerates and verifies the runtime overlay; CI runs the same step.

### Removed

- `docs/internal/` (stale maintainer notes) and the unused `.dockerignore`.

## [0.1.0] - 2026-12-01

### Added

- Deterministic simulation core: virtual clock, heap scheduler, seeded RNG substreams.
- Runtime overlay generator for pinned goroutine scheduling.
- Fault planes (transport, machine, message) and network seam.
- Bench standard and real-system benches under `spotlight/`.
- Case studies: Temporal, etcd, raft; further findings: Tasqueue.
- Kubernetes scenarios for selected findings.
- Reproduction catalogue and measured-vs-thesis report.
