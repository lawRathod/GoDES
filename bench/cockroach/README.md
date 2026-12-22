# CockroachDB bench

A real single-node CockroachDB v26.2.15 server in one GoDES bubble. Its Pebble store sits on the
node's simulated disk, and a `database/sql` client speaks pgwire to it over the simulated network.
The drive creates a table, sends one `INSERT` per row and reads the table back.

```sh
go tool godes bench cockroach -seed 1
go tool godes bench cockroach -seed 1 -pin store=mem -pin rows=200
```

| Pin | Default | Meaning |
|---|---|---|
| `rows` | 50 | Single-row INSERTs, one implicit transaction each. |
| `store` | `disk` | `disk` is the node's simulated disk; `mem` is Pebble's in-memory filesystem. |
| `hold_ms` | 0 | Virtual milliseconds the node runs idle between the writes and the read-back, so liveness heartbeats, lease renewals and the disk monitor run inside the world. |

| Check | Fails when |
|---|---|
| `acked_rows_read_back` | An acknowledged row is missing from the read-back or has another value. |
| `no_phantom_rows` | The read-back holds a key the drive never wrote. |

## The source tree

CockroachDB does not check in its generated Go code (protobufs, stringers, the SQL parser), and
the module proxy stops at v20.2, so `go get` cannot build a current release. The module replaces
`github.com/cockroachdb/cockroach` with `./third_party/cockroach`, a release checkout after
CockroachDB's own code generation. It is ignored by git; a symlink is fine. If `bazel` is missing,
put bazelisk on `PATH` as `bazel` (from `github.com/bazelbuild/bazelisk/releases`); it downloads
the release `.bazelversion` names.

```sh
git clone --depth 1 --branch v26.2.15 https://github.com/cockroachdb/cockroach <dir>
cd <dir>
git submodule update --init --depth 1 c-deps/proj  # pkg/geo/geoproj's cgo includes c-deps/proj/src
printf 'build --config=dev\nbuild --config=nolintonbuild\ntest --test_tmpdir=/tmp/cockroach\n' > .bazelrc.user
bazel run //pkg/gen:code    # bazelisk; 20 to 35 minutes on 5 cores
bazel run //pkg/cmd/generate-cgo:generate-cgo "--run_under=cd $PWD && "
bazel shutdown              # the idle server holds about 2 GB
git apply <GoDES>/bench/cockroach/patch/*.patch
mkdir -p <GoDES>/bench/cockroach/third_party
ln -s <dir> <GoDES>/bench/cockroach/third_party/cockroach
```

`//pkg/gen:code` writes the generated Go code. `generate-cgo` fetches CockroachDB's prebuilt PROJ,
jemalloc and krb5 archives into `<dir>/bin/c-deps` and writes the `zcgo_flags.go` files that point
cgo at them; the link needs PROJ (`pkg/geo/geoproj`). The first build of the bench through the
overlay takes 20 to 35 minutes and peaks near 3 GB.

## Local patches

`patch/` holds the changes the bench makes to CockroachDB, applied to the generated tree:

- `cockroach-no-log-flush-daemon.patch`: `pkg/util/log` starts `flushDaemon` from a package
  `init`, before any bubble exists, and it wakes on a host-time ticker every second. Its wakeups
  land at a wall-clock dependent point in the simulated schedule, so two processes on one seed
  traced differently by exactly that goroutine's events. The bench's server logs to stderr and has
  no file sink, so the daemon had nothing to flush.

The bench also sets one CockroachDB variable before any server starts. An insecure test server
listens on `util.IsolatedTestAddr`, a `127.a.b.c` address drawn in package `init`. The draw comes
from the main goroutine's seeded stream, but its position there at init depends on host wall time:
one binary launched the same way reached ordinals 2212, 2213 and 2214 on different minutes. The
address is written into the node status in Pebble's WAL, so two processes on one seed wrote
different bytes. The bench sets it to `127.0.0.1:0`.

It also sets `COCKROACH_MEMPROF_INTERVAL=0` in the node's environment, CockroachDB's switch for
the heap, memory-monitoring and stats profilers. With a disk store they write under the store's
`logs/heap_profiler`. A Go heap profile holds the allocation samples of the whole process,
including those made before the bubble, and in one process of three on seed 2 it came out about
5.7 KB longer.

## Build tags

The registered bench adds two tags to the usual ones:

- `stdmalloc` makes `pkg/server/status` use Go's allocator stats instead of the cgo jemalloc
  binding, which only CockroachDB's Bazel build provides.
- `untested_go_version` lets `github.com/cockroachdb/swiss` build on Go 1.27. Its runtime-hasher
  file is gated to Go below 1.27; Go 1.27.4's `abi.MapType` still has the prefix it reads
  (`Key`, `Elem`, `Group`, `Hasher`), and `runtime.fastrand64` is still a supported linkname.

## What it does not claim yet

There is no fault cell, no multi-node cluster and no time series yet. CockroachDB keeps
process-global state (cluster settings, metrics, log sinks, the test server factory), so the bench
runs one bubble per process and does not set `Determinism`; `go tool godes bench determinism`
compares separate processes instead. With `-pin hold_ms=15000`, records, timelines and traces
were identical across 4 processes for each of seeds 1, 2 and 3 on both stores. The module is not
in the Makefile's `MODULES` list, because a clean clone has no generated tree.

The node still makes a few host calls, counted in the record's `vfs_bypass`: among them,
CockroachDB's disk code reads `/etc/mtab` and stats `/sys/block/n1/dm/name`. They did not move
the record on this machine, but `/etc/mtab` is host content, so a run on another host is not yet
claimed to be identical.
