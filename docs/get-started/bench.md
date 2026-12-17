---
title: "Run your Go service"
description: "Run an ordinary Go test on many seeds with godes.Run, in your own module, with go tool godes test. Covers the go.mod setup, the per-seed process, a failing seed's replay command, records, faults and scheduler policies."
type: docs
weight: 2
---

`godes.Run` runs an ordinary Go test inside GoDES's world: each seed is a subtest in its own process,
with a virtual clock, a simulated network and per-node files. `go tool godes test` supplies the
runtime overlay and build tags, so your module's `go.mod` and `go.sum` are never rewritten.

Use this path when you already have Go code and a test for it. If you want a declared world,
workload, checks and time series, use a [`runner.Bench`](../learn/writing-benches.md); the examples
and the etcd and Temporal benches do.

## 1. Set up your module

You need the [install](install.md) done: a checkout, and the Go that generated the overlay first on
`PATH`. In a module of your own:

```sh
export GODES=$HOME/GoDES                       # your checkout
mkdir -p ~/myservice && cd ~/myservice
go mod init example.com/myservice
go mod edit -require=github.com/lawRathod/GoDES@v0.0.0 \
            -replace=github.com/lawRathod/GoDES="$GODES"
go get -tool github.com/lawRathod/GoDES/cmd/godes
```

The last line adds

```text
tool github.com/lawRathod/GoDES/cmd/godes
```

to `go.mod`. That line is what makes `go tool godes` available in your module. GoDES is not
published, so the `replace` is required; the `require` version is a placeholder. If you prefer to
edit by hand, the whole `go.mod` is:

```text
module example.com/myservice

go 1.27.3

require github.com/lawRathod/GoDES v0.0.0

replace github.com/lawRathod/GoDES => /home/you/GoDES

tool github.com/lawRathod/GoDES/cmd/godes
```

## 2. Write the test

A test calls `godes.Run` once. Inside, `w.Node` starts a goroutine labelled with a simulated node;
every goroutine it starts inherits the label. The test below runs a TCP server and client on two
nodes. It is the shape of `examples/kvstore/godes_test.go`.

```go
package myservice

import (
	"bufio"
	"fmt"
	"io"
	"net"
	"testing"

	godes "github.com/lawRathod/GoDES"
)

func TestTwoNodes(t *testing.T) {
	godes.Run(t, godes.Options{Seeds: []int64{1, 2, 3}}, func(w *godes.World) {
		address := make(chan string, 1)
		w.Node("server", godes.NodeOptions{}, func() {
			ln, err := net.Listen("tcp", "127.0.0.1:0")
			if err != nil {
				w.T().Errorf("listen: %v", err)
				return
			}
			defer ln.Close()
			address <- ln.Addr().String()
			conn, err := ln.Accept()
			if err != nil {
				w.T().Errorf("accept: %v", err)
				return
			}
			defer conn.Close()
			line, err := bufio.NewReader(conn).ReadString('\n')
			if err != nil || line != "ping\n" {
				w.T().Errorf("read %q, %v", line, err)
				return
			}
			fmt.Fprintln(conn, "pong")
			io.Copy(io.Discard, conn)
		})
		w.Node("client", godes.NodeOptions{}, func() {
			conn, err := net.Dial("tcp", <-address)
			if err != nil {
				w.T().Errorf("dial: %v", err)
				return
			}
			defer conn.Close()
			fmt.Fprintln(conn, "ping")
			line, err := bufio.NewReader(conn).ReadString('\n')
			if err != nil || line != "pong\n" {
				w.T().Errorf("read %q, %v", line, err)
			}
		})
	})
}
```

Use `w.T()` for assertions inside a node. The `*testing.T` the test function closes over belongs to
the parent; marking it would not fail the seed's subtest or print its replay command. `w.T().Fatal`
cannot end a test from another goroutine; use `Error` and return.

## 3. Run it

```sh
go tool godes test .
```

```text
# godes test: tags=dstseam,dstfault profile=quiet
# modfile: /home/you/myservice/.godes-123456.mod (removed after the run)
# cd /home/you/myservice && go test -tags dstseam,dstfault -overlay /home/you/GoDES/runtime_overlay/patch/overlay.json -modfile /home/you/myservice/.godes-123456.mod -mod=mod -count=1 . -timeout 00000000600000ms
ok  	example.com/myservice	0.201s
```

`godes test` copies your `go.mod` and `go.sum` to a generated `.godes-*.mod`, adds the tracked
`golang.org/x/sys` replace, and removes both when the command exits. Your files are byte-identical
afterward.

Add `-v` to see the seed subtests. Each seed is a fresh re-exec of the test binary with `DSTSEED`
set, because the runtime's pointer identities, map hash key and goroutine stamps are process-wide.
Seed 2 cannot reproduce in a process that already ran seed 1.

```text
--- PASS: TestTwoNodes
    --- PASS: TestTwoNodes/seed=1
    --- PASS: TestTwoNodes/seed=2
    --- PASS: TestTwoNodes/seed=3
```

## 4. Replay a failing seed

When a seed fails, `godes.Run` writes that seed's record and prints the command that reruns it:

```text
godes: seed 2 failed: exit status 1
godes.go:249: rerun this seed:
      go tool godes replay /tmp/godes-replay-123456/record.json
```

Replay rebuilds the recorded command, restores the recorded environment and runs it once in a fresh
process. It compares the fingerprint and the trace digest, and names the first divergent event if
they differ. It refuses a different toolchain, overlay, x/sys version, commit, dirty tree, binary
hash, launch digest or build tag by name.

Use `-record` to keep every seed's record and its `timeline.ndjson`:

```sh
go tool godes test . -record out/myservice
go tool godes view "$(find out/myservice -name record.json | head -1)"
```

## 5. Options

| Field | Meaning |
|---|---|
| `Seeds` | The runs. Empty means seed 42. `godes test -seed N` selects one seed; `DSTSEED` wins over both. |
| `Faults` | A profile name from [the reference](../reference/cli.md#3-fault-profiles-planes-and-sites), or one narrowed with `@N` to arm a single fault. `godes test -faults` wins. |
| `Sched` | `fifo` (default), `seeded`, `lifo`, `priority`, `randprio:K` or `pct:d`. `godes test -sched` wins. |
| `PCTSteps` / `PCTDepth` | pct:d's k-step budget and depth. A pct run with no known `k` is refused, never guessed. |
| `Budget` | Wall-clock limit for one seed. Zero means one minute. A wedged bubble cannot advance virtual time, so only a real timer ends it. |
| `NodeNames` | The names a node-targeted fault may use. The schedule is built before the world starts, so a target must be declared here too. |
| `NodeFaults` | Faults declared on top of the profile. A fault may name a `Node` and, at a link site, a `Peer`. |
| `NodePriority` | The `priority` policy's table: node name to class, higher classes first. |
| `Env` | Host variables the test reads before `Run`. Their values are captured outside the bubble, recorded, and restored by replay. A read inside the bubble that was not declared fails the seed. |
| `NodeControl` | The `Stop`/`Start` callbacks a scheduled `crash.process` or `crash.host` needs. A `pause` needs none. |
| `ExpectsStall` | The world is meant to stop making progress. A detected deadlock is reported as `NA` instead of failing the test. |

`World` gives a node its simulated disk (`w.Mount`), a crash and restart (`w.Crash`, `w.Restart`),
the resolved schedule (`w.Schedule`) and the disk digest (`w.VFSDigest`). The zero `NodeOptions`
reports the node's name as its hostname, user `godes`, four CPUs, 4 GiB and UTC.

## 6. Faults and schedulers

A node-targeted fault is declared in Go, not in the environment:

```go
godes.Run(t, godes.Options{
	Seeds:     []int64{1},
	NodeNames: []string{"server", "client"},
	NodeFaults: []faults.Fault{{
		Site: faults.SiteWrite, Kind: faults.Drop, Rate: 1000,
		Node: "client", Peer: "server",
		Start: 100 * time.Millisecond, End: 200 * time.Millisecond,
	}},
}, func(w *godes.World) { /* ... */ })
```

The arm reports declared, reached and fired counts in its record. An armed fault with `fired=0`
fails `fault_delivered_the_dose`.

Run the same test under another scheduler for one seed:

```sh
go tool godes test . -seed 1 -sched lifo
go tool godes test . -seed 1 -sched pct:2 -pct-steps 100000
```

A pct record carries the drawn change points and the number of scheduling steps the run actually
made. `pct_change_points_reached` fails a pct run whose change point lies beyond the run, because
that point never fired and the run did not exercise the policy it named.

## 7. Pitfalls

- **A plain `go test` fails closed.** The build has no runtime seam, so `godes.Run` refuses rather
  than run an unseeded world: `godes: this build carries no runtime seam...`. Use `godes test`.
- **Package-level state is not reset between seeds.** Each seed is a fresh process, so a package
  variable in your test adopts the seed's world. Do not cache a `World` across `Run` calls.
- **Do not read the host environment inside a node.** A node sees only the environment you
  declared. A `runner.Getenv`/`godes.Getenv` read must name its variable in `Options.Env`.
- **`-race` is not a replay build.** The race detector randomises the run queue. A race build can
  run and its checks can pass; its schedule is not a replay.
- **A reader window is capped at 200 s of virtual time.** `timeline.ndjson` and the CPU and
  goroutine ledgers keep 100 ms buckets up to 200 s; `cpu_span_ms` states where CPU evidence ends.

## Next

- [Writing good benches](../learn/writing-benches.md): the `runner.Bench` contract, checks and controls.
- [The kvstore tour](../examples/bench.md): five bugs, an atlas, a shrink and a replay.
- [CLI reference](../reference/cli.md): every flag and record field.
