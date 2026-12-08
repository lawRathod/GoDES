---
description: "Install Go 1.27.3, clone GoDES, generate the runtime overlay, run the workerpool example bench, record it and replay the same seed. Includes timings and the exact error messages for common failures."
---

# Install and check

This page takes you from a clean machine to a verified install: one bench run, a recorded run,
and the same seed replayed with an identical fingerprint. Plan for a few minutes, most of it
the first compile. Commands and output below were run on Linux amd64 with go1.27.3.

## Prerequisites

Linux amd64, `git`, `python3`, and Go **1.27.3** exactly. The runtime overlay is generated from
the installed `GOROOT`, and the tool refuses any other version.

```sh
mkdir -p ~/sdk
curl -fsSL https://go.dev/dl/go1.27.3.linux-amd64.tar.gz -o /tmp/go1.27.3.tar.gz
tar -C ~/sdk -xzf /tmp/go1.27.3.tar.gz
export PATH=$HOME/sdk/go/bin:$PATH
go version        # go version go1.27.3 linux/amd64
git clone https://github.com/lawRathod/GoDES.git && cd GoDES
```

## Generate the overlay (once)

The overlay replaces runtime decisions Go normally randomises: scheduling order, timers,
`math/rand`. It is built from your `GOROOT` and is not committed.

```sh
go tool godes overlay gen
go tool godes overlay verify
```

`gen` prints one `patched` or `added` line per runtime file and writes
`runtime_overlay/patch/overlay.json`. `verify` prints `overlay: go1.27.3 matches this toolchain`.

!!! warning "Use the Go that generated the overlay"
    An overlay generated with one Go installation does not link with another, even at the same
    version. Keep `~/sdk/go/bin` first on `PATH` for `gen` and for every run.

## Run the example bench

`examples/workerpool` is a bounded worker pool with a queue, a retry budget, and a job that fails
every few attempts. It has no network and no external dependencies.

```sh
go tool godes bench ./examples/workerpool -seed 1
```

```text
# workerpool: dstseam
# path: /home/user/workspace/repo/examples/workerpool
# cd .../examples/workerpool && go test -tags dstseam -overlay .../overlay.json . -run ^TestBench$ -count=1 -v
BENCH workerpool@seed1 arm=quiet profile=quiet checks=pass:4 fail:0 na:1 workers=1 jobs=32 queue=1 service_ms=1 retries=0 fail_every=3 arrival=every=2ms
CHECK workerpool@seed1 fault_delivered_the_dose NA nothing is armed in this run, so there is no dose to judge
BENCH workerpool@seed1 arm=quiet-again profile=quiet checks=pass:4 fail:0 na:1 workers=1 jobs=32 queue=1 service_ms=1 retries=0 fail_every=3 arrival=every=2ms
--- PASS: TestBench (0.01s)
ok  	github.com/lawRathod/GoDES/examples/workerpool	0.013s
```

(Trimmed: the `SEAM...` counter lines and the log prefix are omitted. The command line after
`# cd` is what the tool ran, so you can reproduce it by hand.)

The runner executes the seed twice, `quiet` then `quiet-again`, and compares fingerprints. The four
bench checks pass. The fifth, `fault_delivered_the_dose`, is `NA`: no fault is armed, so there is
no dose to judge. `NA` means "no evidence", not "passed". The text after `checks=` is the world
seed 1 drew.

## What it costs

Measured with a fresh clone and an empty `GOCACHE`:

| Step | Wall time |
|---|---|
| Go download (68 MB) and unpack | 3.9 s and 5.2 s |
| `git clone` | 0.8 s |
| `overlay gen` | 11.5 s |
| First bench run | 46 s to 110 s |
| Second run | about 1 s |

The first run compiles the overlaid runtime and the test binary; the spread between 46 s and 110 s
is two different machines. The example downloads no modules. Benches for real systems cost more:
see [etcd](../examples/etcd.md) and [Temporal](../examples/temporal.md).

## Record a run and replay it

```sh
go tool godes bench ./examples/workerpool -seed 1 -record out
find out -name record.json | sort
```

```text
out/workerpool/quiet/20261208T022231Z-s1-2/record.json
out/workerpool/quiet/20261208T022231Z-s1/record.json
```

`-record` is a root: the runner adds `<bench>/<arm profile>/<stamp>-s<seed>`. The first run is
`-s1` and `quiet-again` is `-s1-2`. Run the same command again into a second root and compare:

```sh
go tool godes bench ./examples/workerpool -seed 1 -record out/a
go tool godes bench ./examples/workerpool -seed 1 -record out/b
for d in out/a out/b; do jq -r '[.arm,.seed,.fingerprint,.wall_ms]|@tsv' $(find $d -path '*-s1/record.json'); done
```

```text
quiet	1	b7ce3709ecb926df	5
quiet	1	b7ce3709ecb926df	4
```

The fingerprint matches; `wall_ms` does not, because it is not part of the identity. The
fingerprint digests the check verdicts and the bench's envelope, not measurements.
[The example bench](../examples/bench.md) shows how to read the rest of the record, add a fault
and sweep seeds.

## If something goes wrong

A wrong Go version is rejected by `overlay verify` (shown with a shim that reports go1.26.0):

```text
godes: overlay verify: patch was generated for go1.27.3, this toolchain is go1.26.0; run `go tool godes overlay gen`
```

Running before `overlay gen`:

```text
godes: overlay missing at /tmp/fakeroot/runtime_overlay/patch/overlay.json; run `go tool godes overlay gen` for this bench's toolchain
```

A plain `go test ./examples/workerpool` builds without the `dstseam` tag, so the bench file is
excluded and only the check tests run. It still prints `ok`, which is not a bench run: use
`godes bench`, which adds the tags and the overlay.

## Next

- [Model a service](model.md): Path 1, events and resources on the core engine.
- [Run your Go service](bench.md): Path 2, a bench for your own code.
- [How GoDES works](../learn/how-it-works.md): seed, world, bubble, overlay, evidence.
