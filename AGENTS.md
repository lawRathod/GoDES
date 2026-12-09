# AGENTS.md

GoDES runs Go systems on a virtual clock and a simulated network so a run can be replayed from its
seed. Docs: `docs/` (MkDocs), published index for agents at `llms.txt` / `llms-full.txt` on the docs site.

## Layout

The repository is five Go modules plus the generated overlay guard. The library is standard library
only; benches own their dependency graphs.

- Root module `github.com/lawRathod/GoDES`: `seed/` (seed derivation, substream RNG, `SimTime`),
  `faults/` (schedule, profiles, sampler) and `faults/machine`, `net/fake` and `net/seam` (the
  bubble transport), `runner/` (bench harness, record.json, goldens), `internal/seam/` (the only
  `go:linkname` layer: probe, overlay stamp, net install, file cost, machine faults),
  `examples/workerpool`, `cmd/godes`, `cmd/dstprofiles`.
- `bench/etcd`: its own module, with the vendored etcd client under `third_party/`.
- `bench/temporal`: its own module; Temporal SDK, server and the gRPC conformance tests live here.
- `runtime_overlay/check` and `runtime_overlay/audit`: their own modules. `runtime_overlay/patch` is
  generated GOROOT source guarded by its own go.mod; never edit it by hand.

Rules the tree enforces in `cmd/godes/boundary_test.go`:

- the root module has no third-party requirements (`go list -m all` prints only itself);
- only `internal/seam` uses `//go:linkname`;
- no library package imports `bench/`;
- nothing outside `runner/` constructs a simulation clock.

The boundary known-violations list, `cmd/godes/boundary_known.txt`, is empty and may only grow
backwards: fix a violation rather than listing it.

## Setup

- Linux amd64, `git`, `python3`, and Go **1.27.4 (primary) or 1.27.3 (also supported)**. Both are in
  CI; `runtime_overlay/mkpatch.py`'s `SUPPORTED_GO` is the source of truth. The runtime overlay is
  generated from the installed `GOROOT`; `go tool godes overlay verify` fails on any release outside
  that list.
- `.agents/setup` installs the pinned Go and golangci-lint, downloads every module, generates the
  overlay and the docs venv. Run it with `bash .agents/setup` if the repository hook did not run.
- Generate the overlay once per clone and toolchain: `go tool godes overlay gen`. Keep the Go that
  generated it first on `PATH` for every later run (an overlay from one Go install does not link with
  another, even at the same version). `overlay gen` rewrites the tracked file
  `runtime_overlay/patch/goroot.patch`; restore it with `git checkout runtime_overlay/patch/goroot.patch`
  if you did not mean to change it.
- A cold first build takes about 1 minute for the root module and `examples/workerpool`, about 3
  minutes for etcd and 14 to 26 minutes for Temporal.

## Run

- Any bench: `go tool godes bench <registered-name|directory> -seed 1 [-faults degraded] [-record out]`.
  Smallest example: `go tool godes bench ./examples/workerpool -seed 1`.
- Registered benches: `etcd` (`bench/etcd`) and `temporal` (`bench/temporal`). `go tool godes bench
  list` is the table; it is the source of truth, not a copy in the docs.
- Do not run a bench with a bare `go test`. The bench file is behind `//go:build dstseam`, so plain
  `go test` compiles no bench and still prints `ok`. `godes bench` adds the tags and the overlay.
- `-record` is a root directory. Records land at `<root>/<bench>/<arm profile>/<stamp>-s<seed>/record.json`.

## Reading output

- `checks=pass:N fail:N na:N`: `NA` means no evidence, it is not a pass.
- `faults=declared/reached/fired`: a fault with `fired=0` fails `fault_delivered_the_dose`.
- Compare runs by `fingerprint` in `record.json`, not by trace output. A byte-identical trace is not claimed.
- A finding cell can exit non-zero by design (for example the etcd quota cell and the Temporal armed cell).

## Checks before a change

- `make all` (needs the pinned Go; it covers root and nested modules: build, vet, lint, unit tests
  and the tagged bench compile). `make test-race` runs the race detector over `seed`, `faults` and
  `net`.
- `make check-record-goldens` checks the record table. The probe digests run in the overlay workflow;
  `make goldens` is the deliberate way to change either table, and the diff must be reviewed.
- `make check-overlay` runs the recipe contract suite; `make mutation-gate` proves every recipe is
  caught by a contract. Both need the overlay, and CI runs them on every supported toolchain.
- A new check needs a failing control in the bench's `checks_test.go`.
- Do not edit generated files under `runtime_overlay/patch/` by hand.
- Commit style: imperative mood with a scope, for example `docs: ...`, `fix(etcd): ...`.
