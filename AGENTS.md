# AGENTS.md

GoDES runs Go systems on a virtual clock and a simulated network so a run can be replayed from its
seed. Docs: `docs/` (Hugo + Hextra), published index for agents at `llms.txt` / `llms-full.txt` on the docs site.

## Layout

The repository is six Go modules plus the generated overlay guard. The library is standard library
only; benches own their dependency graphs.

- Root module `github.com/lawRathod/GoDES`: `godes.go` (the user-facing test API: `godes.Run`,
  `godes.Options`, `godes.World`), `seed/` (seed derivation, substream RNG),
  `faults/` (schedule, profiles, sampler) and `faults/machine`, `net/fake` and `net/seam` (the
  bubble transport), `vfs/` (per-node simulated disk: memfd-backed files, a directory tree, a
  durability boundary, a freeze/restore crash boundary, crash and restart, a state digest, the
  synthetic `/proc/self` view, and the `Interposer` the overlay's `os`, `internal/poll` and
  `syscall` hooks route a bubble's file and `/proc` calls to), `runner/` (bench harness,
  record.json, goldens; `Env.Mount`, `Env.Crash`, `Env.Restart`, `Env.ArmDiskFaults` and
  `Env.VFSDigest`),
  `internal/seam/` (the only `go:linkname` layer: probe, overlay stamp, net install, file cost,
  machine faults, and the node table with its identity and syscall report in `node.go`,
  `node_syscall_*.go` and `syscall_report*.go`),
  `internal/conformance/` (one case table run by a plain host test and by a godes test: TCP,
  node-mount files and time; a documented difference names both behaviours), `examples/kvstore`,
  `cmd/godes`, `cmd/dstprofiles`.
- `third_party/x-sys`: a tracked, pruned replacement for `golang.org/x/sys` v0.47.0. Go refuses
  `-overlay` entries beneath GOMODCACHE, so the benches and `runtime_overlay/check` replace the
  module with this copy and the module recipes patch the copy. `cmd/godes/xsys_test.go` proves
  every kept file is byte-identical to the official module (fetched through the proxy or cache and
  verified against the bench go.sum files); `PROVENANCE.json` records the version and sum.
- `bench/etcd`: its own module, with the vendored etcd client under `third_party/`.
- `bench/temporal`: its own module; Temporal SDK, server and the gRPC conformance tests live here.
- `bench/cockroach`: its own module; a single-node CockroachDB v26.2.15 server. It replaces
  CockroachDB with an untracked, generated release checkout at `bench/cockroach/third_party/cockroach`
  (its README says how to make one), so it is not in the Makefile `MODULES` list.
- `docs/`: the Hugo + Hextra narrative site. `docs/go.mod` is a Hugo module for Hextra and has no
  Go code; it is not in the Makefile `MODULES` list and is not a third-party requirement of the
  root module.
- `runtime_overlay/check` and `runtime_overlay/audit`: their own modules. `runtime_overlay/patch` is
  generated GOROOT source guarded by its own go.mod; never edit it by hand.

Rules the tree enforces in `cmd/godes/boundary_test.go`:

- the root module has no third-party requirements (`go list -m all` prints only itself);
- only `internal/seam` uses `//go:linkname`;
- no library package imports `bench/`;
- nothing outside `runner/` constructs a simulation clock.

`make check-scripts` enforces the interface rule: shell and Python scripts live only under
`runtime_overlay` (the overlay generator and its checks). Everything users run is a `go tool godes`
subcommand.

The boundary known-violations list, `cmd/godes/boundary_known.txt`, is empty and may only grow
backwards: fix a violation rather than listing it.

## Setup

- Linux amd64, `git`, `python3`, and Go **1.27.4 (primary) or 1.27.3 (also supported)**. Both are in
  CI; `runtime_overlay/mkpatch.py`'s `SUPPORTED_GO` is the source of truth. The runtime overlay is
  generated from the installed `GOROOT`; `go tool godes overlay verify` fails on any release outside
  that list.
- `.agents/setup` installs the pinned Go, golangci-lint and Hugo extended, downloads every module
  (including the docs site's Hextra Hugo module), and generates the overlay. Run it with
  `bash .agents/setup` if the repository hook did not run.
- Rebuild the x/sys copy (only after its go.sum entry is in the benches and `MODULE_SPECS` in
  `runtime_overlay/mkpatch.py` names the version): `go tool godes xsys copy -version v0.47.0`
  then add its module recipes and `go tool godes overlay gen`. `godes bench` refuses a bench whose
  module requires a different x/sys version or lacks the replace, naming the supported version.
- Generate the overlay once per clone and toolchain: `go tool godes overlay gen`. Keep the Go that
  generated it first on `PATH` for every later run (an overlay from one Go install does not link with
  another, even at the same version). `overlay gen` rewrites the tracked patch for the active release,
  `runtime_overlay/patch/goroot-<version>.patch`; restore it with `git checkout -- runtime_overlay/patch`
  if you did not mean to change it.
- The overlay draws the heap base from the run seed (`dstHeapRand` seeds `mallocinit`'s
  base-address randomization) and keeps the stock host-random layout when `DSTSEED=0`. Allocation
  addresses are therefore a function of the seed, which is what keeps a SUT's address-ordered work
  reproducible: a pointer tiebreak in a tree, a struct map key that holds a pointer, or any other
  comparison of `unsafe.Pointer` values follows the same order in two processes that ran one seed.
  `DST_HEAPBASE=<n>` is a test-only knob that perturbs the base inside one seed; identity hashing
  agrees across two bases while address hashing does not.
- A cold first build takes about 1 minute for the root module and `examples/kvstore`, about 3
  minutes for etcd and 14 to 26 minutes for Temporal.

## Run

- Any bench: `go tool godes bench <registered-name|directory> -seed 1 [-faults degraded] [-sched seeded|randprio:K|pct:d -pct-steps N] [-record out] [-strict]`.
  Smallest example: `go tool godes bench ./examples/kvstore -seed 1`.
- Any ordinary test that calls `godes.Run(t, godes.Options{...}, func(w *godes.World))`:
  `go tool godes test <package> [-seed N] [-faults PROFILE] [-sched POLICY] [-budget DUR] [-record DIR] [go test flags]`.
  It supplies the overlay, `-tags dstseam,dstfault`, `GOMAXPROCS=1` and `GODEBUG=asyncpreemptoff=1`.
  `-record` is the same sink a bench uses, so a test module leaves `record.json` and
  `timeline.ndjson` for `godes view`.
  It also writes a generated `.godes-*.mod` (and derived `.sum`) beside the module's `go.mod`, a
  copy with `replace golang.org/x/sys => <checkout>/third_party/x-sys`, and removes it when the
  command exits: the user's `go.mod` and `go.sum` are never written. A module run this way needs
  `tool github.com/lawRathod/GoDES/cmd/godes` in its `go.mod`; a local `replace` of GoDES supplies
  the checkout, or set `GODES_ROOT`.
- A bench with a mounted disk (`env.Mount`) can model service time from the disk with the
  runner-owned pin `vfs.fsync_mean_ms=N`: every fsync pays a seeded exponential latency with mean
  N milliseconds, drawn from one substream per node (`vfs.fsync.<node>`) and slept on the virtual
  clock. It is off by default (no model is installed), so a run that does not name it is
  unchanged. The M2 etcd showcase pair is
  `bench/etcd/experiments/showcase/metastable-pair.json`; its armed arm is a finding and fails
  `state_outlasts_the_trigger` by design.
- `godes.Run` makes one subtest per seed, and each seed runs in a fresh re-exec of the test binary
  with `DSTSEED` set. The runtime's pointer identities, map hash key and goroutine stamps are
  process-wide, so seed 2 cannot reproduce in a process that already ran seed 1. A failing seed
  keeps its record and prints `go tool godes replay <record.json>`, which reruns that world and
  verifies the fingerprint and trace hash. A stock `go test` fails closed in `godes.Run` with the
  seam message. A seed is one process and one bubble: a fault declaration does not add a no-fault
  control arm, because a user's test may hold package-level state that adopts the first bubble.
  An already-closed channel is not such state: the overlay leaves it outside every bubble, so
  context's closed channel is not pinned to the first arm.
- Code instrumented with the Antithesis Go SDK runs under `godes test` unchanged. The launcher sets
  `ANTITHESIS_SDK_LOCAL_OUTPUT=/dev/null` for every child; `runner/antithesis.go` finds that
  descriptor before the bubble and routes its writes through `vfs.Interposer.Sink`, decoding them
  after the bubble. Each assertion is a `property: <id>` check (a false `Always` or a reached
  `Unreachable` fails the seed, even under faults; `Sometimes` and `Reachable` are NA per seed),
  the record's `antithesis` block keeps the reports, `SetupComplete` is a `setup` phase and
  `SendEvent` an `sdk.event` timeline line. A multi-seed `godes.Run` parent judges `Sometimes`,
  `Reachable` and must-hit assertions across the seeds from each child's `GODESPROPS` line;
  `godes sweep` does the same from its complete cells' records, one table per bench, shape,
  profile, policy and arm, and exits 1 on a property failure. `-seed N` and replay judge one seed.
  Docs: `docs/get-started/antithesis.md`.
- `make check-conformance` runs `internal/conformance` twice: a plain `go test` (the `!dstseam`
  host build) and `go tool godes test` (the `dstseam` simulation build). Both modes run the same
  case bodies and assert the same transcripts; a declared difference must name the host and the
  simulated behaviour.
- `make check-kvstore` runs the tutorial's clean and armed cells, plus the clean world under the
  `explatency` profile, in three processes for each of seeds 1, 2 and 3. Each cell is under a
  minute; the armed cells are finding cells, so the comparison is what must pass.
- Registered benches: `etcd` (`bench/etcd`), `temporal` (`bench/temporal`), `kvstore`
  (`examples/kvstore`) and `cockroach` (`bench/cockroach`). `go tool godes bench list` is the table;
  it is the source of truth, not a copy in the docs.
- The Temporal bench's default topology is the two-node one: all four Temporal services in one
  `temporal.NewServer` on node `temporal-server`, the SDK worker on `temporal-worker`.
  `TEMPORAL_PINS=layout=multi` switches to one server per service (frontend, history, matching, the
  internal worker service) over Temporal's static host map, each on its own node, with the
  downstream service as a TCP listener on `temporal-downstream`. The SQLite store stays one embedded
  database in the harness process: SQLite has no network form, and a per-node mount cannot be shared,
  so the store is deliberately not a node. The single-node layout is the default because the record
  goldens and the zombie showcase fingerprints are pinned to it. Phase 7A's cells are
  `bench/temporal/experiments/multinode/*.json`; the partition, crash and pause cells use node-targeted
  faults, so their specs name the `temporal-faults` registration, which builds the same directory with
  `dstfault` even for a quiet profile. The ordinary `temporal` entry keeps the exact tags its record
  golden was made with.
- Do not run a bench with a bare `go test`. The bench file is behind `//go:build dstseam`, so plain
  `go test` compiles no bench and still prints `ok`. `godes bench` adds the tags and the overlay.
- `-record` is a root directory. Records land at `<root>/<bench>/<exp>/<stamp>-s<seed>/record.json`;
  `<exp>` defaults to the fault profile. Every record has `timeline.ndjson` beside it (below).
  Each row's `inputs` block states the seed, the resolved fault schedule and windows, the pins'
  values, the scheduler, the node declarations, the host environment the bench declared
  (`env`, with an empty value meaning "unset"), the command and package, and the trace digest;
  `trace.events` beside it keeps the first 262,144 events, a rolling tail of the last 65,536, and
  a checkpoint hash every 4,096 events. The retained events name the first divergent event by
  index, kind, goroutine and site; a divergence between the two retained ranges is bounded by its
  first differing checkpoint. A row written from inside the bubble (a run failure or an assertion
  abort) carries the same `inputs` block, resolved before the bubble. The
  top-level `commit`, `dirty`, `toolchain`, `overlay` and `xsys` fields are the build identity a
  replay refuses on.
- `go tool godes view <record.json|run dir|sweep root> [-control <record.json>] [-o out.html]` writes one
  self-contained HTML page for a run: per-node swimlanes from `timeline.ndjson`, a Details lane per
  node that stacks `blocked` by wait reason and draws the `runnable` maximum, every
  `record.json` series with its unit, fault/crash/pause shading, the control run faintly under the
  armed one, a scrubbing cursor and playback. A compact story panel shows offered, goodput, backlog,
  retries and p99; rate lanes use 5 s means and branch scale, with the burst clipped and marked at
  its peak, and the per-node and per-member lanes sit under a Details toggle. A bench may name its
  own lanes with `runner.Bench.Story`; the window label is the declared phase name (`burst` or
  `slowdown`), and the post-window label is `stuck` when goodput is zero and `degraded` otherwise.
  A phase portrait appears when the record has series named `offered` and `goodput`; it clips to the
  before/after branch range by default and marks the burst excursion off-chart, with a Full scale
  toggle.
- Every new record carries `inputs.launch.digest` (a canonical hash of the test binary's argv, cwd
  and launch environment, with the checkout root replaced by `<ROOT>`) and `inputs.binary.sha256`
  (the test binary's content hash). `godes replay` rebuilds the same command and refuses a different
  launch or binary before the bubble. Builds use `-trimpath -buildvcs=false` so a checkout at the
  same commit has the same binary at any path. The digest includes only launch-shaping names
  (toolchain, PATH, cwd, argv and the runner's selectors); a bench's declared world names are typed
  `inputs.env` values and are compared there. A record with neither field predates the guard and
  still replays. A record whose binary hash is `unreadable` is refused, never treated as equal to
  another unreadable row.
- A record's `tags` come from the test binary's actual `-tags` build setting, and replay passes them
  to the child as `GODES_REPLAY_TAGS`: a rerun built with a different set is refused by name before
  the binary hash. `cmd/godes`'s `tagsForProfile` is the one rule for choosing quiet or fault tags;
  `temporal-faults` is the explicit registration for a quiet cell that declares node faults, and the
  ordinary `temporal` registration keeps the tags its showcase records were made with.
- `godes bench` and `godes test` start the test binary from a closed environment: a fixed PATH, the
  launch-shaping names, the declared names (`benchSpec.Env`, or the `Options.Env` names a one-shot
  `GODES_ENV_PROBE` run reports), and the runner-owned `DST_*` names (including
  `DSTFAULTS_RESOLVED`), sorted. TERM, SSH_*, LANG, PWD and an unrecognised GODES_RUN_* are not
  inherited, so two user shells do not move the child's pre-bubble heap. The probe runs
  `godes.Run` only far enough to write those names and returns before any world.
- `go tool godes replay <record.json>` reruns the row through `godes bench` or `godes test` as its
  `inputs.kind` says and compares the fingerprint and trace digest. A different toolchain, overlay
  digest, x/sys version, commit or dirty tree is refused before anything runs; a mismatch names the
  first divergent event's index, kind, goroutine and site, including one past the 262,144-event
  prefix when it falls in the retained tail. The event's `site` is diagnostic: a park's site is a
  caller PC and is not in the trace hash, so replay reports the first difference in the hashed
  fields (kind, actor, goroutine), not a layout-only PC move.
- `go tool godes shrink <record.json> [-o DIR] [-max-runs N] [-v]` shrinks a failing armed record's
  fault schedule only. Every candidate reruns the record's own command in a fresh process with the
  same seed, pins, environment and scheduler and a changed resolved schedule (`DSTFAULTS_RESOLVED`),
  and is accepted only when the rerun has the same outcome and the same FAIL check names. The
  search drops faults (ddmin), clears targets, lowers rates/counts/scales/offsets/jitter/bandwidth,
  moves windows earlier and narrows them to the millisecond; its order is fixed, so two shrinks of
  one record agree. `-max-runs` bounds the reruns, a wedged candidate is killed at twice the source
  run's wall time (capped by replay's budget-plus-grace), and `-v` prints rejected candidates. The
  accepted candidate's own record, `shrink.json` and its timeline land in `<record dir>/shrunk` (or
  `-o`), and `go tool godes replay` reruns it. A schedule cannot shrink to zero faults: an empty
  schedule runs the quiet arm, a different cell. The workload and the seed never change.
- `go tool godes view <sweep root>` writes `atlas.html` and `atlas.json`: one sweep axis (the
  strongest varying trigger-like world key or pin; `-axis` names one, including `profile` and
  `faults`) against seed, each cell coloured recovered, late, stuck or failed check from its
  record, and every cell links to that run's own page. The threshold sweep is
  `bench/etcd/experiments/showcase/metastable-threshold.json` (burst_writes 0, 250, 500, 1000,
  1500 x seeds 1-3).
- A bench or `godes` test that reads the host environment reads it through `runner.Getenv` (or
  `godes.Getenv`) and declares the name in `Bench.Env` / `Options.Env`. `Run` captures those values
  outside the synctest bubble, records them in `inputs.env`, and refuses a set variable that was not
  declared; a direct `os.Getenv` in bench code fails `cmd/godes`'s environment test. A read inside
  the bubble is served from the captured snapshot when the name is declared (or runner-owned), and
  fails loudly otherwise instead of seeing the node's empty environment. `runner.Pins` and
  `runner.ApplyPins` likewise answer from the pre-bubble snapshot inside the bubble. Replay removes
  the ambient `GODES_EXPERIMENT`, every `DST*` name and every declared name, then restores exactly
  the recorded values (`GODES_EXPERIMENT`, `DSTWINDOW` and the `DST_*` world knobs are captured
  without a declaration). This is why a pinned cell such as `TEMPORAL_PINS` or the etcd metastable
  cluster replays from a bare command instead of skipping.
- Before a bench run, `go tool godes bench check <bench|dir> [--run]` inspects the `runner.Bench`
  fields, builds both arms, and (with `--run`) runs one 60s cell. `go tool godes bench build [<dir>]
  [--full]` vets or compiles the bench modules.
- `go tool godes bench determinism <bench|dir> -n N [-seeds 1,2,3] [-run REGEX] [-faults PROFILE]`
  runs the same cell in N separate processes for each seed and compares the canonical record
  digest (every record field except `runner.VolatileRecordFields`), the `SEAMTRACE` event streams,
  and the `timeline.ndjson` bytes. Run a crash proof with `-run` and `-seeds`; the `crash-proofs`
  CI job does exactly that.
- `go tool godes sweep -spec FILE` runs a declared sweep: seeds x fault profiles x pin sets x
  scheduler policies (`fifo` default, `seeded`, `lifo`, `priority`, `randprio:K`, `pct:d`), one
  process and one record per run, in a deterministic order (bench, pin set, quiet-first profile,
  fifo-first policy, ascending seed). A spec naming `pct:d` states `pct_steps` (or the
  `-pct-steps` flag); a spec naming the old `pct:K` without `pct_steps` is refused and told to use
  `randprio:K`.
  It is resumable: a cell is skipped only when every expected arm is present and
  its record passes `godes record check`; otherwise it is rerun. The etcd experiments are specs:
  `bench/etcd/experiments/metastable/t1-2mib.json`, `t1-16mib.json` and
  `bench/etcd/experiments/recovery/storm.json`.
- `go tool godes record check <root> [--strict]` validates the rows under a record root: checks,
  fingerprint, series or a stated `"samples": "n/a: <reason>"`, and a unit per series measure.
  Budget-aborted, transcript and sweep-driver rows are counted as their own classes.
- `go tool godes calibrate` measures the CPU ledger's rates on this machine (syscall, byte and message
  timed outside a bubble; dispatch fitted to an etcd seed-1 run's real bubble CPU) and prints the
  four constants to commit in `internal/seam/cpu.go`. The `cpu-calibration` workflow runs it five
  times on a GitHub ubuntu runner (weekly and on demand) and reports the median per class as the job
  summary, so the committed rates say which runner they came from. A run overrides them with the
  runner-owned pins `-pin cpu.dispatch_ps=N` (also `cpu.syscall_ps`, `cpu.byte_ps`,
  `cpu.message_ps`), which a bench's world never sees.

## Reading output

- `checks=pass:N fail:N na:N`: `NA` means no evidence, it is not a pass.
- `timeline.ndjson` is one line per node per 100 ms virtual-time step plus a meta line and event
  lines; it runs to the run's span or 200 s, whichever is shorter. The CPU and goroutine ledgers
  keep the same 200 s of 100 ms buckets, and `cpu_span_ms` states where the CPU evidence ends if a
  run outlives that. A sample carries `cpu_busy_ms`, transport `messages`/`bytes`/`drops` (and
  `links` detail), `dials`, `resets` and `fsyncs`; an event carries a fault-window, crash, restart,
  pause or phase boundary. It is filled only from hooks that already run in the bubble (the CPU and
  goroutine ledgers, the transport observer, the disk's sync observer), so it adds no goroutine or
  timer and is outside the fingerprint.
- A sample's `runnable` is the most goroutines the node had in `_Grunnable` in the step, not a
  point sample: synctest cannot advance virtual time while one is runnable. `blocked` is the count
  at the end of the step by wait reason (`chan`, `select`, `mutex`, `net`, `timer`, `other`), and
  `timers_fired` is the timers that fired in it, counted on the node that armed them. The counters
  are maintained by `casgstatus` and the timer hooks; the fake transport marks its socket waits, so
  a network read or write is `net` rather than `chan`. No goroutine is walked after the run.
- `record.json`'s `syscalls` block counts the raw syscalls the seam did not virtualise, by number.
  Address-space management (`mmap`, `munmap`, `mremap`, `mprotect`, `madvise`, `brk`, the mlock
  family, `remap_file_pages`, `migrate_pages`) is reported apart in `runtime_memory` and is not
  charged to a node's CPU: an allocator trims its own mapping alignment, so that call count follows
  the address the host kernel returned, not a decision the run made. The canonical record digest
  leaves `syscalls.runtime_memory` out for that reason (`runner/golden.go`'s host-only list);
  `-strict` only judges the unvirtualised list; without it the block is informational.
- `record.json`'s `vfs` block is present when a bench mounted a node's disk (`env.Mount(node)`
  returns its root; etcd's data directory is one). The root is the logical `/tmp/godes-disk-<node>`
  in every process: the host mirror keeps its unique directory, which never reaches the bubble, so
  a system that records its data path writes the same bytes. A `statfs` (`syscall.Statfs`, and
  `unix.Statfs` through the x/sys copy) on a mount path, or an `fstatfs` on a descriptor opened
  there, reports a fixed ext4 filesystem of 128 GiB and 8Mi inodes; its used blocks are each
  file's bytes rounded up to 4 KiB plus one block per directory. On a mount path `os.Chmod`,
  `os.Truncate` and `syscall.Access` act on the mount and `os.Readlink` is EINVAL (it keeps no
  links), while `Chown`, `Lchown`, `Link`, `Symlink` and `Chdir` fail with EPERM and are counted
  by operation in `vfs_refused`; a direct `*at` syscall and x/sys path calls other than `Statfs`
  are not routed and fail with ENOENT on the logical name. `vfs_bypass` counts, by os operation, the
  bubble's path calls under no mount (they reached the host). `proc_denied` counts, by normalized
  path below `/proc`, the reads the synthetic view refused with ENOENT: `self/maps` and other
  unknown self entries, `pid/fd/<n>` for another simulated pid, and top-level paths such as
  `sys/kernel/hostname` or `net/tcp`. `/proc/self`, `/proc/<the node's pid>`, `/proc/cpuinfo`,
  `/proc/meminfo` and `/proc/diskstats` are synthesized; every other path under `/proc` is denied.
  Reads, including bbolt's mmap reads, go to the kernel object and are neither charged nor faulted.
- `/proc/cpuinfo` has one `processor` block per the node's declared `NumCPU` (default 4), and
  `/proc/meminfo`'s `MemTotal` is the node's declared `NodeOptions.MemBytes` (default 4 GiB;
  `mem_bytes` in the record's node identity). `/proc/diskstats` has one kernel-format line per
  disk mounted on the calling node, or is empty without a mount: its major:minor is the synthetic
  `st_dev` a stat of a path on the mount reports (0:0), writes and flushes are the mount's own
  counts, and the other counters are zero. `os.Executable`, `os.Readlink("/proc/self/exe")` and a
  stat of the target all name `/usr/local/bin/godes` for the unlabelled harness or
  `/usr/local/bin/<node>` for a named node (a name outside `[A-Za-z0-9._-]` is sanitized, and a
  name that had to change gets `-<index>` appended). The virtual executable stats as an empty
  regular 0555 file. While a bubble runs, `os.Args[0]` is `/usr/local/bin/godes` too (restored
  after it); the launch digest records the real argv.
- `record.json`'s `sched` block states the policy (`fifo`|`seeded`|`lifo`|`priority`|`randprio`|`pct`),
  `k` for randprio, `depth`/`steps`/`step_count`/`change_points` for pct, the node `classes` for
  priority, the P count and async preemption the runtime used, and whether the seam had to override
  the host to get them.
- `priority` runs the goroutines of the highest-class node first (`runner.Bench.NodePriority`, node
  name -> class). `randprio:K` is the older randomized-priority policy: a seeded class over K
  levels per goroutine plus one promotion/demotion draw with probability 1/K. `randprio` without K,
  or K outside 1..254, is refused. `pct:d` is real PCT (Burckhardt et al., ASPLOS 2010): every
  goroutine gets a distinct seeded 64-bit initial priority above d (a key tie is broken by spawn
  order), the d-1 change points are drawn uniformly from [1,k], and at a change point the goroutine
  the single P is about to run is demoted below every initial priority. One step is one `execute`
  of a goroutine, so k and the change points share the scheduling-decision unit. k comes from
  `-pct-steps N`/`DSTPCTSTEPS` or a record's `sched.steps` on replay; a pct run with no known k is
  refused. The old `pct:K` spelling is now `randprio:K`: a record with `policy:"pct"` and only a
  `k` is refused by `godes replay`, and a sweep spec naming `pct:K` without `pct_steps` is refused,
  so neither silently gets the new meaning.
- A pct run's `sched` block records the drawn `change_points` and the actual `step_count`. The
  standard `pct_change_points_reached` check fails if any change point is greater than the step
  count, because that point never fired and the run did not exercise the policy it named; it is NA
  when the scheduler is not pct.
- `record.json`'s `cpu` block is a deterministic cost model, not a measurement: per node, busy =
  dispatches, syscalls, bytes and messages times `cpu.model`'s rates; `util_pct` is busy / (the
  node's declared NumCPU x `horizon_ms`), a negative `idle_ms` means the model over-subscribed the
  node, and `series` is busy per 100 ms of virtual time. The syscall count is the funnel's
  non-address-space charges only (see the `syscalls` bullet). It is not part of `fingerprint`.
- The ledger never moves virtual time unless a run opts in with `DSTCPUCLOCK=1` or `-pin cpu.clock=1`:
  then charged CPU delays the bubble's clock (timers fire late, never early) and the `cpu` block states
  `"charged_to_clock": true`, a field omitted when the mode is off.
- Automatic GC is dropped under the seam unless a run sets `DST_AUTOGC=1` (recorded in
  `inputs.env`; inert with `DSTSEED=0`). Then a cycle starts each time the bubble's goroutines have
  allocated another `DST_AUTOGC_STEP_MIB` (default 64) since the last one (`dstAutoGCAlloc` in
  `runtime_overlay/_seam/cpu.go`), and it runs stop-the-world with an eager sweep
  (`gcForceBlockMode`). The count never sees the runtime's live-heap total, which counts pre-bubble
  and non-bubble bytes and moves with host timing, and no program goroutine runs while the mark
  worker, assists or sweep could follow host clocks, so the cycle points are a function of the
  program and do not change with the launch (`-budget`, say), as long as the program's allocations do
  not follow pointer addresses. The knob is experimental: protobuf's pointer-keyed `sync.Map` makes
  the etcd metastable cell's seed 2 split in about one run in three under host load, because
  addresses still follow the pre-bubble heap; the bubble arena is the fix. The runtime's lazy interface caches
  (`iface.hook`) are allocated uncounted, because whichever goroutine first needs an entry builds
  it. A mark worker's idle parks are left out of the trace (`dstTraceParkEvent`). The `SEAMGC
  auto=1 cycles=N` line states the process's cycle count (explicit `runtime.GC` included).
  `TestContractAutoGC` covers the trigger and the stop-the-world mode, and `make check-autogc`
  (kvstore determinism with a 2 MiB step, run in CI) is the cross-process check.
- `faults=declared/reached/fired`: a fault with `fired=0` fails `fault_delivered_the_dose`.
- A `delay` draws its extra latency from `Fault.Jitter`. `Dist` selects the draw: `uniform` (the
  zero value, spread evenly over [0, Jitter]) or `exp` (an exponential with mean Jitter, rounded to
  whole milliseconds and capped at 20× the mean, `faults.ExpJitterCap`). A `Dist` is valid only on
  a Delay with Jitter > 0. The record's resolved schedule states it, replay rebuilds it, and shrink
  may lower Jitter but never changes Dist. The base policy's `SimpleNetworkConfig.LatencyDist` is
  `normal` (the zero value, Box-Muller with LatencyJitter as the standard deviation) or `exp` under
  the same cap and rounding, drawn from its existing substream. The `explatency` profile declares
  the exp shape on `transport.write` (2 ms base, 10 ms mean) for the whole run, so `-faults
  explatency` and sweep specs select it.
- `record.json`'s `wedge` block is present only when a run stopped making progress: `reason` is
  `deadlock` (synctest found every goroutine in the bubble durably blocked with no timer while the
  body was still running) or `budget` (the wall budget expired while the bubble was still live). Each
  node lists its stuck goroutines with `state` (waiting/runnable/running), the runtime `wait` reason,
  `on` (channel, mutex, select, net, ...), the park function in `in`, `blocked_ms` and `blocked_at_ms`
  in virtual time, and the `spawn` go statement. A detected wedge fails the run through the
  `no_wedge` check; a bench that declares `Bench.ExpectsStall` records the same evidence as NA
  instead. The block is absent on a healthy run.
- A deadlock whose main goroutine has exited is **not** a wedge: the body returned, so the goroutines
  still parked were idle when the bubble closed (a dependency's process-lifetime resources, for
  example). The same block is recorded under `teardown_leaks` with `reason` `teardown` and the same
  per-goroutine fields; `no_wedge` passes and the separate `no_teardown_leak` check records NA. This
  keeps the evidence without failing a run that finished; a live deadlock or a budget abort still
  fails `no_wedge`. The block is absent when nothing was left behind.
- `record.json`'s `faults` block carries a row per plane: `transport`, `machine`, and `vfs` when a
  disk fault was declared. Disk faults are the `vfs.disk` site: `drop` on `fsync` or `syncdir`,
  `torn` on `write` (the first half takes effect), and `enospc` on `write`. Profiles `lostfsync`,
  `tornwrite` and `enospc` declare the single-fault versions. They act only on a mounted disk, so a
  bench that declares one and never calls `Env.Mount` is refused.
- The Temporal downstream arm (`TestBenchZombie`) records per-100 ms `offered` (workflow starts),
  `goodput` (workflows completed successfully) and `attempts` (activity attempts, retries included)
  buckets beside `downstream_inflight`, `zombie_slots` and `downstream_p99_ms`. `ds_service=exp`
  draws each service time from the run seed's `temporal.downstream.service` substream with the
  in-flight latency as the mean; the default is exact. The instrument windows (`TEMPORAL_RUN_MS`,
  `TEMPORAL_DRAIN_MS`, `TEMPORAL_SAMPLE_MS`, `TEMPORAL_STORE_SETTLE_MS`) are captured before the
  synctest bubble, because inside it `os.Getenv` sees only the node's environment (empty for the
  harness).
- A fault may name `Node` and, at a link site, `Peer`. The machine and disk planes judge the calling
  goroutine's node, the transport judges the sender's, and an untargeted fault acts on every node.
  Declare the names with `faults.NewFor(seed, t0, names, fs...)` (or `Bench.NodeNames`); a target the
  run did not declare, or a `Peer` at a site with no destination, fails at schedule construction.
  `record.json`'s `faults.targeted` has one armed/reached/fired row per targeted fault.
- The `node` site carries three windowed events on one named node: `crash.process` keeps the
  unsynced data (the page cache survives the process) and gives peers `ECONNRESET`; `crash.host`
  rolls the disk back to the durable image and leaves peers silent (no FIN, no RST) until their own
  timeouts; `pause` freezes the node's goroutines with no restart, holding runnable work off the run
  queue and making timers that fire in the window wait until it closes. All three need a finite
  `End` and `Rate: 1000`; crashes also need `Bench.NodeControl` (`Stop`/`Start`, the 4E callbacks)
  and a mounted disk, while a pause needs neither. `Env.CrashProcess` and `Env.CrashHost` are the
  runner's crash primitives; `Env.Restart` closes a host crash's silent endpoints and releases its
  addresses. Windows may be anchored, and the record's `faults.node` plus `faults.targeted` rows
  state armed/reached/fired. A paused node is reported by the wedge detector only if a real
  deadlock remains after its thaw.
- A directed partition is a node/peer-targeted `drop` at `transport.write`; the reverse direction is
  not affected. A targeted `drop` at `transport.dial` drops the SYN and the dial waits out its
  context, as a real blackholed connect does (an untargeted drop there stays inert). `transport.conn`
  carries `reset`: at its window's start (must be > 0) every established connection on that link
  reports `ECONNRESET` on reads and writes at both ends, and a later dial is a new connection.
  `transport.write` also carries `bandwidth`: `Fault.Bandwidth` bytes per second, with each write
  queued FIFO behind the connection's earlier bytes in virtual time and the base latency added on
  top. A listener is owned by the node whose goroutine called `Listen`; that map (`Registry.NodeAt`)
  is how a link fault resolves a real `host:port` bench's source and destination nodes.
- A node-targeted clock (`machine.clock` with `Node`) is a view on the shared bubble time, never a
  second clock: `Skew` with `Offset` is a forward step at the window's start (a step at 0 is the
  node's constant offset), and `Delay` with `Scale` is a drift window in permille (2000 is twice the
  bubble's rate; below 1000 is slower). Drift changes the node's `time.Now` wall and monotonic
  readings and stretches timers and tickers armed on that node by the rate in force at arming; a
  step moves wall only, as `settimeofday` does on a real host. A drift window's accumulated offset
  persists after it closes. `record.json`'s `clocks` states each node's offset, steps and drift (and
  the monotonic rule) when at least one clock fault targets a node.
- Compare runs by `fingerprint` in `record.json`, and by `inputs.trace` when a record must be
  reproducible; a byte-identical trace is not claimed. `SEAMTRACE events=N hash=N` is printed for a
  failed run too, from the bubble's defer, and the record's trace digest is taken at that same
  point, so the two agree.
- A finding cell can exit non-zero by design (for example the etcd quota cell and the Temporal armed cell).

## Checks before a change

- `make all` (needs the pinned Go; it covers root and nested modules: build, vet, lint, unit tests
  and the tagged bench compile). It includes `TestXSysCopyPristine`, so a hand edit or a pruner
  change to `third_party/x-sys` fails the normal test path. `make test-race` runs the race
  detector over `seed`, `faults` and `net`. `make check-scripts` fails if a `.sh` or `.py` file
  exists outside `runtime_overlay`.
- `go test ./cmd/godes -run '^TestGodesTestSampleModule$'` (part of `make all`) builds an external
  module in a temp dir with its own `go.mod`, no x/sys replace, runs 3 seeds through `godes test`,
  checks each seed's trace across 3 processes, byte-identical `go.mod`/`go.sum`, the stock-build
  refusal, that a failing seed replays from its record, and that a perturbed rerun names the first
  divergent event. Add to it when the user surface grows; do not replace it with an in-repo test.
- `make check-record-goldens` checks the record table and replays every cell's nominal record, so a
  digest that still agrees while the row stopped being replayable fails. The probe digests run in
  the overlay workflow; `make goldens` is the deliberate way to change either table, and the diff
  must be reviewed.
- `make check-conformance` runs the host half with a plain `go test` and the simulated half through
  `go tool godes test`, on the same cases. CI runs it on both supported toolchains.
- `make check-crash-proofs` runs the two etcd crash/restart proofs in 3 processes for each of seeds
  1, 2 and 3, comparing records and traces; the `crash-proofs` CI job executes it. It also runs the
  scheduled node cells on the registered `etcd` bench (which carries `dstfault` even for quiet):
  `crash.host` of the elected leader and a pause longer than the election timeout, each requiring
  the window reached and fired, leadership to move, every acknowledged key to survive, and (for the
  pause) the resumed leader to step down. A crash cell's `details.vfs_digest` is the per-seed disk
  state, so the cross-process comparison covers it.
- `make check-fsync-window` runs the dropped-fsync window proof on a single member, a three-member
  leader and a three-member follower, seeds 1-10 in 3 processes each: a 100% `vfs.disk` drop on
  `fsync` for 200ms, writes acknowledged inside it, then `crash.host`. The single member loses every
  in-window acknowledgement and its `acked_keys_survived` check FAILS in the record; the quorum keeps
  every acknowledged key for the leader and follower cells. Restarting the crashed follower
  (`-pin restart_crashed=1`) panics raft with `tocommit(N) is out of range [lastIndex(M)]`, so the
  committed follower cell leaves it down.
- `make check-bootstrap-crash` runs the bootstrap crash probe with the pre-sync off (`-pin
  bootstrap_presync=0..4` stages it), seeds 1-10 in 3 processes each: a single member loses the data
  dir's `member/` entry and the initial WAL file's name, refuses to start and loses every acknowledged
  key; a three-member cluster rejoins with the same member ID and catches up from the quorum. These
  are finding cells: their checks FAIL by design and `godes bench determinism` compares the rows
  anyway.
- `make check-net-faults` runs the transport's directed-partition, reset and bandwidth contracts
  through plain `net.Conn` calls, plus the same cells in 3 processes per seed. It needs the overlay
  because the node labels come from the seam.
- `make check-etcd-partition` runs the three-member etcd directed partition (the leader's outbound
  links dropped) as a determinism cell: three processes for each of seeds 1, 2 and 3. The record's
  targeted rows say both links reached and fired; `fault_partition_reached` requires both links
  reached AND at least one message dropped (a reached link with no dose is not a partition); the
  bench's checks say whether leadership moved and every acknowledged key survived; and the compared
  `SEAMTRACE` covers the faulted drive and etcd's own `Close`. Pointer-keyed maps range by the
  runtime seam's virtual pointer identity, not by the address, so the order in which Close releases
  its server chains is a function of the seed; the record, checks and `Stop` run in full.
- `make check-overlay` runs the recipe contract suite; `make mutation-gate` proves every recipe is
  caught by a contract. Both need the overlay, and CI runs them on every supported toolchain.
- A new check needs a failing control in the bench's `checks_test.go`.
- Do not edit generated files under `runtime_overlay/patch/` by hand.
- Commit style: imperative mood with a scope, for example `docs: ...`, `fix(etcd): ...`.
