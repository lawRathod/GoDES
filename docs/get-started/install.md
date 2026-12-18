---
title: "Install and check"
description: "Install Go 1.27.4 or 1.27.3, generate the runtime overlay, run the kvstore example, record it and replay the same seed. Includes the exact error messages for common failures."
type: docs
weight: 1
---

This page takes you from a clean machine to a verified install: the runtime overlay, one bench run, a
record, and the same seed replayed with an identical fingerprint. Plan for a few minutes, most of it
the first compile. The commands below were run on Linux amd64 with go1.27.4.

## Prerequisites

- **Linux amd64.** No other platform is supported; the overlay refuses to generate or build there.
- **Go 1.27.4** (primary) or **Go 1.27.3** (also supported). The runtime overlay is generated from
  the installed `GOROOT`; `mkpatch.py` and `overlay verify` accept only the versions in its
  `SUPPORTED_GO` list.
- `git` and `python3` (the overlay generator is a Python script).
- The docs site additionally needs Hugo extended 0.172.3 (the `make docs` targets run `hugo`; Hextra is fetched as a Hugo module).

```sh
mkdir -p ~/sdk
curl -fsSL https://go.dev/dl/go1.27.4.linux-amd64.tar.gz -o /tmp/go1.27.4.tar.gz
tar -C ~/sdk -xzf /tmp/go1.27.4.tar.gz
export PATH=$HOME/sdk/go/bin:$PATH
go version        # go version go1.27.4 linux/amd64
git clone https://github.com/lawRathod/GoDES.git && cd GoDES
```

## Generate the overlay (once)

The overlay replaces runtime decisions Go normally randomises: scheduling order, timers,
`math/rand`, selected syscalls and the network's dial and listen. It is built from your `GOROOT` and
is not committed.

```sh
go tool godes overlay gen
go tool godes overlay verify
```

`gen` prints one `patched` or `added` line per runtime file and writes
`runtime_overlay/patch/overlay.json`. `verify` regenerates the patch and compares it with the
tracked one:

```text
overlay: go1.27.4 matches a fresh generation for this toolchain (runtime_overlay/patch/goroot-go1.27.4.patch, linux/amd64)
```

{{< callout type="warning" >}}
**Use the Go that generated the overlay**

An overlay generated with one Go installation does not link with another, even at the same
version. Keep `~/sdk/go/bin` first on `PATH` for `gen` and for every run.
{{< /callout >}}

## Run the example bench

`examples/kvstore` is a three-node replicated key-value store with a lease-elected leader, a
write-ahead log on each node's simulated disk, and an open-loop client. It has no dependencies
outside the Go standard library.

```sh
go tool godes bench kvstore -seed 1
```

```text
# kvstore: dstseam,dstfault
# cd .../GoDES && go test -trimpath -buildvcs=false -tags dstseam,dstfault -overlay .../overlay.json ./examples/kvstore/ -run ^TestBench$ -count=1 -v
=== RUN   TestBench
SEAMFEAT seed=1 reach=1 locks=1 ident=1 esc=1 trace=1 sweep=0
SEAMTRACE events=136324 hash=12616438304511692648
    bench_test.go:18: BENCH kvstore@seed1 arm=quiet profile=quiet checks=pass:2 fail:0 na:5 nodes=3 rate=20/s offer=20000ms horizon=30000ms burst=0@8000ms/2000ms service=10ms queue=16/1w slo=100ms ttl=2000ms retry=500ms bugs=off fault=none
    bench_test.go:18: CHECK kvstore@seed1 acked_writes_survive NA this arm had no crash or restart, so there is no durability boundary to judge
--- PASS: TestBench (0.24s)
ok  	github.com/lawRathod/GoDES/examples/kvstore	0.284s
```

(Trimmed: the `SEAM...` counter lines and the `CHECK` lines for the other four recusals are
omitted. The command line after `# cd` is what the tool ran, so you can reproduce it by hand.)

The clean arm runs one node-labelled cluster for 30 virtual seconds. Two checks pass:
`single_leader` and `requests_resolved`. Five recuse as `NA`: there was no crash, no burst and no
armed fault, so there is no evidence for durability, expiry, recovery or a fault dose, and the
scheduler is not pct, so there is no change point to reach. `NA` means "no evidence", not "passed".

## Record a run and replay it

```sh
go tool godes bench kvstore -seed 1 -record out/kv
find out/kv -name record.json
```

```text
out/kv/kvstore/quiet/<stamp>-s1/record.json
```

The directory also holds `timeline.ndjson`, one line per node per 100 ms of virtual time, and
`trace.events`, the retained schedule trace. Replay the record:

```sh
rec=$(find out/kv -name record.json | head -1)
go tool godes replay "$rec"
```

Replay rebuilds the recorded command, restores exactly the recorded environment and runs it once in
a fresh process. It prints the rerun's record path and then verifies the fingerprint and trace
digest. It refuses to pretend when anything in the build identity differs:

```text
replay: the record cannot be reproduced from this checkout:
  - toolchain: record go1.27.4, current go1.27.3
```

A record from another checkout is refused by `commit`, `dirty`, `overlay` or `xsys` in the same
way. That is deliberate: a seed alone does not name the code that ran.

## If something goes wrong

| Message | What to do |
|---|---|
| `overlay verify: patch was generated for go1.27.4, this toolchain is go1.27.3; run go tool godes overlay gen` | Run `go tool godes overlay gen` with the Go you are about to use, and keep it first on `PATH`. |
| `godes: this build carries no runtime seam, so the world would be the real one` | You ran a plain `go test`. Use `go tool godes test` (or `go tool godes bench` for a registered bench); both add the overlay and tags. |
| `go: no such tool "godes"` | Your module has no `tool github.com/lawRathod/GoDES/cmd/godes` line. Add it with `go get -tool`; see [Run your Go service](bench.md). |
| `bench: unknown bench "..."` | Use a registered name from `go tool godes bench list`, or pass a package directory such as `./examples/kvstore`. |
| `xsys: ...` at build time | The module requires a `golang.org/x/sys` version other than the tracked one. `godes bench` and `godes test` name the supported version. |

## Next

- [Run your Go service](bench.md) puts an ordinary Go test on many seeds.
- [The kvstore tour](../examples/bench.md) reads the five planted bugs and their records.
- [Benchmarks and experiments](../guides/benchmarks-and-experiments.md) runs the etcd and Temporal
  experiment specs.
