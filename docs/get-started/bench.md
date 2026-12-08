---
description: "Path 2: put a bench for your own Go service in your own module and run it with godes bench ./mybench. Covers the eight go.mod replaces, the files of a bench, checks and their failing controls, and pitfalls."
---

# Path 2: Run your Go service

A **bench** points GoDES at a Go service: the world a seed draws, how to start it, how to ask it to
work, and the invariants to read while it is up. This page puts one in a module of your own, starting
from [`examples/workerpool`](https://github.com/lawRathod/GoDES/tree/main/examples/workerpool). Nothing
in the GoDES checkout changes. If you only want to see one run first, read
[Install and check](install.md) and [the example bench](../examples/bench.md).

## 1. Is a bench the right path?

**Yes** if your service is Go and can run in a `testing/synctest` bubble: goroutines, channels and
timers in one process, with `Build` starting it and `Stop` making every goroutine leave. The bubble
supplies the virtual clock that makes a run reproducible.

**No** if it needs a real wall clock, a subprocess, or a runtime the bubble cannot close. Model it
instead ([Path 1](model.md)); the edges are in [Limits](../learn/limits.md).

## 2. Set up your module

You need the [install](install.md) done (Go 1.27.3, a checkout, `overlay gen`). The GoDES modules are
not published, so your module requires them and points each at the checkout with a `replace`. Replaces
are not transitive, so all eight are needed.

```sh
export GODES=$HOME/GoDES                       # your checkout
export PATH=$HOME/sdk/go/bin:$PATH             # the Go that generated the overlay
mkdir -p ~/mybench-module/mybench && cd ~/mybench-module
cp "$GODES"/examples/workerpool/*.go mybench/
sed -i 's/^package workerpool$/package mybench/' mybench/*.go
go mod init mybench
for m in core export/seam faults net/seam net/fake seed simtest spotlight/runner; do
  go mod edit -require=github.com/lawRathod/GoDES/$m@v0.0.0 \
              -replace=github.com/lawRathod/GoDES/$m="$GODES/$m"
done
go mod tidy
(cd "$GODES" && GOBIN=$HOME/bin go install ./cmd/godes)
```

`go mod tidy` prints nothing and leaves two direct requirements, five `// indirect` ones and eight
replaces. There is no `go.sum`: every GoDES module is a local directory and the runner imports only the
standard library. A third-party import in your service adds one as usual. `go mod tidy` needs the
`simtest` replace even though your code never imports it, because `core`'s tests do.

Run it:

```sh
$HOME/bin/godes bench ./mybench -seed 1
```

```text
# mybench: dstseam
# path: /tmp/bt/mybench
# cd /tmp/bt/mybench && go test -tags dstseam -overlay /home/user/workspace/repo/runtime_overlay/patch/overlay.json . -run ^TestBench$ -count=1 -v
BENCH workerpool@seed1 arm=quiet profile=quiet checks=pass:4 fail:0 na:1 workers=1 jobs=32 queue=1 service_ms=1 retries=0 fail_every=3 arrival=every=2ms
BENCH workerpool@seed1 arm=quiet-again profile=quiet checks=pass:4 fail:0 na:1 workers=1 jobs=32 queue=1 service_ms=1 retries=0 fail_every=3 arrival=every=2ms
ok  	mybench/mybench	0.019s
```

(Trimmed to the lines that matter; the paths are from the scratch directory that produced this
output. The bench still reports itself as `workerpool` because
`bench_test.go` sets `Name`; change it when you adapt the file.)

`godes` finds the checkout, and so the overlay, in this order: `$GODES_ROOT`; a `go.mod` plus
`spotlight/` above the current directory; then `go list -m` on `spotlight/runner` through your module's
`replace`. The run above used the third route, with no `GODES_ROOT` set. From inside the checkout, the
same bench runs as `go tool godes bench /path/to/mybench`.

The CLI sets `-tags dstseam` (`dstseam,dstfault` when `-faults` names a profile), `-overlay <checkout>/
runtime_overlay/patch/overlay.json`, `-count=1 -v`, `GOMAXPROCS=1` and `GODEBUG=asyncpreemptoff=1`,
and passes `-seed`, `-faults`, `-budget`, `-pin` and `-record` through as `DST_*` variables. To run
`go test` by hand, set the same ([reference](../reference/cli.md#14-environment-the-cli-supplies)).

## 3. Write the bench, file by file
### `bench_test.go`: the declaration
The file starts with `//go:build dstseam || dstnet`, so a plain `go test` skips it and only
`godes bench` (which passes the tag) runs it. One `runner.Run` call is the whole entry point; it installs the planes, opens the bubble, calls the
hooks in order, and writes the row.

```go
	runner.Run(t, runner.Bench[*System]{
		Name:   "workerpool",
		Seeds:  []int64{1},
		Budget: 2 * time.Minute,
		Determinism: true,
		Build: func(rt *testing.T, e runner.Env) (*System, error) {
			return Build(rt, e, SampleConfig(e.Seed))
		},
```

The rest are one-liners: `World(seed)`, `Details`, `Envelope`, `Samples`/`Units`, `Deadlines`,
`Drive`, `Checks`, `Stop`, `Describe`. `Budget` is **wall-clock**: a wedged bubble cannot advance
virtual time, so a real timer ends it. `RequiresNet` and `Faults` are unset (`doc.go`); `Name`
labels the record.

### `config.go`: the world
`Config` has seven knobs: workers, jobs, queue capacity, service time, retries, the failure period
and arrival spacing. `SampleConfig` draws each from its own named substream and applies `-pin`, so a
new knob never renumbers the rest.

```go
	c := Config{
		Workers:   pick(core.NewSubstreamRNG(root, "example.workers"), 1, 2, 4),
		QueueCap:  pick(core.NewSubstreamRNG(root, "example.queue_cap"), 1, 4, 8),
		FailEvery: pick(core.NewSubstreamRNG(root, "example.fail_every"), 2, 3, 4),
		// ... four more, each from its own named substream ...
	}
	_, _ = runner.ApplyPins(&c)
```

`FailEvery` is never zero, so every world exercises a retry or a terminal failure. `DrainMs()`
derives the wait from the work's size; a lower bound would fail the queue check for the wrong reason.

### `system.go`: the only file that knows your service
`Build` validates the world (a pin can make a knob illegal), makes the queue and maps, then does
`wg.Add(1); go s.worker()` per worker. `Offer` appends the id, raises `depth` and samples it under
the mutex, then sends on the buffered channel — a full queue blocks the caller.

`Drive` offers each job (pacing arrivals with `ArrivalEveryMs`), then polls the bubble's clock until
the pool is idle or the bound expires; it sleeps rather than selecting on a channel.

```go
	for waited := 0; waited < s.cfg.DrainMs(); waited++ {
		if s.quiescent() {
			break
		}
		time.Sleep(time.Millisecond)
	}
```

After the loop `Drive` records the end snapshot even when the pool did not empty, so the checks can
judge that case. The worker records the attempt, then succeeds, backs off or records `failed`;
`Stop` closes and waits.

**Replacing the pool.** `Build` starts your server and goroutines; `Offer` submits one request;
`Drive` offers the run's requests and waits; `Stop` closes it and joins every goroutine. The
`worker`, `attempts`, `ok` and `failed` fields are bookkeeping, not the contract — move it next to
your service, or replace `snapshot`.

### `checks.go` and `checks_test.go`: invariants and their controls
`PASS` means the evidence was available and the invariant held; `FAIL` means it was available and
did not hold; `NA` means the evidence was **not** available: it recuses, and that is not a pass.
`queueDrained` shows all three.

```go
func queueDrained(s snapshot) runner.Verdict {
	if !s.Closed {
		return runner.Verdict{Name: "queue_drained", State: runner.Na,
			Detail: "the run ended before its end snapshot: the queue was still moving"}
	}
	if s.Depth != 0 || s.Active != 0 {
		return runner.Verdict{Name: "queue_drained", State: runner.Fail,
			Detail: fmt.Sprintf("at the end: queued=%d active=%d", s.Depth, s.Active)}
	}
	return runner.Verdict{Name: "queue_drained", State: runner.Pass,
		Detail: fmt.Sprintf("at the end: queued=0 active=0 peak_depth=%d", s.Peak)}
}
```

The other checks are `every_job_settled`, `single_terminal_outcome` and `attempts_within_budget`.
Each has a failing control in `checks_test.go`: `queueDrained` gets a healthy snapshot with
`Depth = 1`, must `FAIL`, and the detail must contain `queued=1`. The loop also pins `NA` apart from
`PASS`; collapsing them makes a bench lie.


## 4. Run it, record it, add a fault

The commands and what they print are the same as in [the example bench](../examples/bench.md), with the
directory changed:

```sh
godes bench ./mybench -seed 1 -faults degraded -record out
```

```text
out/workerpool/degraded/20261208T022345Z-s1-2/record.json
out/workerpool/degraded/20261208T022345Z-s1-3/record.json
out/workerpool/degraded/20261208T022345Z-s1/record.json
```

(That is `find out -name record.json | sort` afterwards.) What is new for a module of your own:

- A relative `-record` resolves against the directory you run `godes` from, not the checkout, and not
  the package directory.
- `-record` is a root: the runner adds `<bench name>/<arm profile>/<stamp>-s<seed>`, where the bench
  name is the `Name` in your `runner.Bench`.
- `commit` in the record is `git rev-parse` from the package directory, so it names your repository, or
  is empty. `tags` and `overlay` are filled because the CLI passes them.
- `godes bench check ./mybench` works too: it prints what the bench declares and whether the build
  honours it, and ends with `BENCHCHECK PASS`.
- A seed sweep is a shell loop over `-seed`; `DSTSEED` holds one seed.

## 5. Pitfalls

**The build.**

- **No `dstseam`, no bench.** The bench file is behind `//go:build dstseam || dstnet`. Plain
  `go test` compiles no test and exits 0. `godes` adds the tag, and says so if the package has no
  `TestBench` or the tag excludes the file.
- **No overlay, no link.** The seam's linknames are undefined in a stock runtime. Generate the overlay
  with the same Go you run with, and keep it first on `PATH`.
- **A missing replace.** Go tries the module proxy for `github.com/lawRathod/GoDES/<module>@v0.0.0`
  and fails with `unknown revision`.

**The bench.**

- **Blocking outside the bubble wedges the run.** Start goroutines and timers in `Build`, inside the
  bubble, and make `Stop` reach every one. Never mix a bubble timer with a foreign channel in a
  `select`.
- **Derive the drain bound from the world.** A bound below the work's size makes `queue_drained`
  fail for a reason that is not the system's.
- **Keep the clock and completion order out of `Envelope`.** Two quiet arms agreed on fingerprint
  while `details.virtual_ms` differed by one poll tick (65 and 66); that is why duration is a detail.
- **`NA` is not `PASS`.** A run without its end snapshot recuses both queue checks; it must not claim
  the queue drained.

## Contributing a bench to the GoDES repo

A bench in the repository is a directory under `examples/` or `spotlight/` with a `TestBench`, and
`go tool godes bench ./path` runs it with no registration. A row in the `benches` table in
`cmd/godes/main.go` is needed only for a bench that requires other tags or a pinned toolchain. The
full contract is [`spotlight/README.md`](https://github.com/lawRathod/GoDES/blob/main/spotlight/README.md);
the checklist form is [Writing good benches](../learn/writing-benches.md).

## Next

See real systems in [etcd](../examples/etcd.md) and [Temporal](../examples/temporal.md), look up flags in
the [CLI reference](../reference/cli.md), or [model a service](model.md) instead.
