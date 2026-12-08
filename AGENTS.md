# AGENTS.md

GoDES runs Go systems on a virtual clock and a simulated network so a run can be replayed from its
seed. Docs: `docs/` (MkDocs), published index for agents at `llms.txt` / `llms-full.txt` on the docs site.

## Setup

- Linux amd64, `git`, `python3`, and Go **1.27.4 (primary) or 1.27.3 (also supported)**. Both are in
  CI; `runtime_overlay/mkpatch.py`'s `SUPPORTED_GO` is the source of truth. The runtime overlay is
  generated from the installed `GOROOT`; `go tool godes overlay verify` fails on any release outside
  that list.
- Generate the overlay once per clone and toolchain: `go tool godes overlay gen`. Keep the Go that
  generated it first on `PATH` for every later run (an overlay from one Go install does not link with
  another, even at the same version). `overlay gen` rewrites the tracked file
  `runtime_overlay/patch/goroot.patch`; restore it with `git checkout runtime_overlay/patch/goroot.patch`
  if you did not mean to change it.
- A cold first build takes about 1 to 2 minutes for `examples/workerpool`, about 3 minutes for etcd and
  14 to 26 minutes for Temporal.

## Run

- Any bench: `go tool godes bench <registered-name|directory> -seed 1 [-faults degraded] [-record out]`.
  Smallest example: `go tool godes bench ./examples/workerpool -seed 1`.
- A model on the core engine: `go run ./examples/retry-storm`.
- Do not run a bench with a bare `go test`. The bench file is behind `//go:build dstseam`, so plain
  `go test` compiles no bench and still prints `ok`. `godes bench` adds the tags and the overlay.
- `-record` is a root directory. Records land at `<root>/<bench>/<arm profile>/<stamp>-s<seed>/record.json`.

## Reading output

- `checks=pass:N fail:N na:N`: `NA` means no evidence, it is not a pass.
- `faults=declared/reached/fired`: a fault with `fired=0` fails `fault_delivered_the_dose`.
- Compare runs by `fingerprint` in `record.json`, not by trace output. A byte-identical trace is not claimed.
- A finding cell can exit non-zero by design (for example the etcd quota cell and the Temporal armed cell).

## Checks before a change

- `make all` (needs the pinned Go). Docs: `make docs-build` (strict build).
- A new check needs a failing control in the bench's `checks_test.go`.
- Do not edit generated files under `runtime_overlay/patch/` by hand.
- Commit style: imperative mood with a scope, for example `docs: ...`, `fix(etcd): ...`.
