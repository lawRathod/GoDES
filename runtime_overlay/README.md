# runtime_overlay

A GOROOT overlay seam that makes goroutine **ordering** inside a `testing/synctest` bubble a
reproducible function of a seed, by patching only the Go runtime, on a stock toolchain.

`testing/synctest` gives virtual time and quiescence, not *who runs next*; Go randomises the
remaining decisions. This directory replaces those decisions with a pure function of the seed and
the decision's address.

Two artifacts live here: `mkpatch.py` (the generator) and the tracked
`patch/goroot-<version>.patch`. Everything else under `patch/` is regenerated and gitignored. Do not
edit the generated patch by hand.

## Design

Every ordering decision is a pure function of `(actor, site, ordinal)`:
`dstDraw = splitmix64(actor ^ salt(site) ^ salt(ordinal))`. `actor` is a goroutine's spawn-path hash,
assigned in `newproc1` from its parent; `site` names the decision; `ordinal` counts that goroutine's
visits. A decision is addressable rather than the next value of a stream, so it can be recomputed —
which is why the seed is the replay and no decision-recording table is needed.

The generator is fail-closed: every substitution must match exactly once at a line start, the same
file cannot appear twice in the edit table, and the inserted text and the file change are checked.
A recipe that would match mid-line passes no check silently. Recipes can carry a version guard
(`@@ after[go>=1.27]`), and a generation run fails if a guard skips a recipe with no alternative for
the active release.

## Supported toolchains

`SUPPORTED_GO` in `mkpatch.py` is the source of truth: **go1.27.4 (primary)** and **go1.27.3**. There
is one tracked `patch/goroot-<version>.patch` per release. The overlay is generated from the
installed `GOROOT`; an overlay from one Go installation does not link with another, even at the same
version. Do not point `GOROOT` at a patched tree.

## Use

From the checkout, with the Go that will run the bench first on `PATH`:

```sh
go tool godes overlay gen
go tool godes overlay verify
```

`gen` reads `go env GOROOT` (or `-goroot DIR`), writes `patch/overlay.json` and prints one
`patched`/`added` line per file. `verify` regenerates the patch and compares it with the tracked
file, naming the first differing line. `make overlay` runs both and the generator's self-tests.

A direct build with the overlay is also possible:

```sh
go build -overlay=runtime_overlay/patch/overlay.json ./...
go test -overlay=runtime_overlay/patch/overlay.json -tags dstseam,dstfault ./...
```

Set `GOTOOLCHAIN=local` wherever `mkpatch.py` runs: it reads `go env GOROOT`, so a pinned toolchain
would generate the patch from another Go's sources. `go tool godes bench` and `go tool godes test`
supply the overlay, tags, one P and `GODEBUG=asyncpreemptoff=1` themselves, and refuse a stale
overlay before the run. An unsupported platform or Go release fails closed; it never silently
builds stock.

`DSTSEED=0` is the explicit off switch for the seam. An overlay build with a seed is the supported
path; a stock build has no seam and `godes.Run` refuses it.

## Checks

The `check/` module is the contract suite. Each recipe has a Go test that asserts the observable
behaviour the patch exists for; the mutation gate removes one recipe at a time and requires a
contract to fail. A recipe no contract catches fails CI.

```sh
make check-overlay          # contracts, cross-process determinism, leak scoreboard
make mutation-gate          # omit each recipe and require a declared failure
make check-overlay-race     # the concurrent-dial and identity contracts under -race
make check-pct-guarantee    # PCT's bound over many seeds
```

The `go-tip` workflow runs `mkpatch.py --check-anchors --goroot DIR` every week against Go's
development branch and lists each recipe that no longer matches. It is an early warning, separate
from PR checks: a match does not prove that the patched tree compiles or behaves. A failure means the
next Go release needs a new anchor behind a version guard.

`audit/` is the static coverage tool. It enumerates roots of nondeterminism (PRNG state, host clock,
run-queue mutation), computes taint, and reports what the seam intercepts and what it does not:

```sh
cd runtime_overlay/audit
go run . -goroot "$(go env GOROOT)" -patched ../patch
```

`-patched` takes the patch root (`../patch`), not the package subdirectory; the tool fails closed
rather than fall back to the pristine runtime.

## Trace and evidence

The seam keeps a per-run scheduling trace in fixed arrays without a lock or a goroutine, so it does
not perturb the run. A record's sibling `trace.events` keeps the first 262,144 events, a rolling
tail of the last 65,536, and a checkpoint hash every 4,096 events. Replay compares the trace digest;
a park event's caller PC is recorded as `site` for diagnosis and is not part of the hash.

The reach report (`REACH site=...`) and lock accounting (`LOCKTOTAL ...`) are measurements of what a
run visited, not pinned values. Use the reach set, not exact counts, which include background
system goroutines and are not stable across processes.

## Rules

- The overlay is generated per supported release; do not upgrade Go without adding a
  `SUPPORTED_GO` entry, guarded anchors where the source differs, and its tracked patch.
- A recipe must be caught by a contract. `make mutation-gate` is the proof.
- Shell and Python scripts live only under `runtime_overlay`; everything users run is
  `go tool godes`.
