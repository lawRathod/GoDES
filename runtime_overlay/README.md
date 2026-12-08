# runtime_overlay — a GOROOT overlay seam for deterministic goroutine scheduling

Makes goroutine **ordering** inside a `testing/synctest` bubble a reproducible function of
a seed, by patching **only the Go runtime**, on a **stock toolchain**.

Synctest gives you virtual time and quiescence detection and nothing about *who runs next* —
and since Go 1.25 upstream randomises the remaining order decisions on purpose
([#73850](https://github.com/golang/go/issues/73850), CL 677276 / CL 678075). This directory
replaces those decisions with a pure function of an address.

Two artifacts live here: `mkpatch.py` (the generator) and `patch/goroot.patch` (its
committed output). Everything else under `patch/` is regenerated in ~100 ms and gitignored.

**Full story, evidence and citations:** `.agents/research/2026-09-17-runtime-seam-scheduling-determinism.md`.
Rejected approaches:
`GoDES/.agents/experiments/2026-09-17-{ast-go-rewrite,decision-replay-table}-refuted.md`.
Retired instruments (and what they took with them):
`GoDES/.agents/experiments/2026-09-24-overlay-instruments-retired.md`.

## The design in one paragraph

Every ordering decision is a pure function of `(actor, site, ordinal)`:
`dstDraw = splitmix64(actor ^ salt(site) ^ salt(ordinal))`. `actor` is a goroutine's
spawn-path hash, assigned in `newproc1` from its parent; `site` names the decision; `ordinal`
counts that goroutine's visits to it. Because a decision is *addressable* rather than the next
value of a stream, it can be recomputed — which is why the seed **is** the replay and no
decision-recording table is needed. This is the sharpest difference
[gct](https://github.com/focs-lab/gct), whose monitor must record a decision sequence.

## Use it

```bash
python3 mkpatch.py                      # regenerate patch/ + overlay.json from $GOROOT
go build -overlay=patch/overlay.json ./...        # or GOFLAGS=-overlay=$PWD/patch/overlay.json
go test -run MyTest ./...               # seam ON, seeded 42: an overlay build is never stock
DSTSEED=0 go test -run MyTest ./...     # the explicit off switch (stock-behaving scheduling)
GODEBUG=asyncpreemptoff=1 GOMAXPROCS=1  # both required
```

Every instrument is **on by default** in an overlay build and switched off one at a time; see
*Feature gates* below. `-stock` needs no gate at all: it carries no patched runtime, so every
feature is absent rather than off.

`mkpatch.py` is **fail-closed**: every substitution must match exactly once, and a file may
appear only once in the edit table (entries apply to the pristine original, so a duplicate
would silently discard the earlier one — a guard that caught exactly that bug).

The patch is generated from the **installed** GOROOT and is not portable across Go releases.
It is pinned to **go1.27.3**: `mkpatch.py` refuses any other toolchain, and `overlay verify`
refuses a committed patch generated for another version.
Build with `GOTMPDIR`/`TMPDIR` on a real disk (`/tmp` is a 4.9 GB tmpfs here, and a 141 MB
Temporal test binary plus `modernc.org/sqlite`'s compile output fills it).

`GOTOOLCHAIN=local` is load-bearing wherever `mkpatch.py` runs: it reads `go env GOROOT`, so a
pinned toolchain would generate the patch from the *other* Go's sources.

### One command for any scenario: `GoDES/scripts/experiment.sh`

Regenerates the overlay, applies the env tags the seam requires, builds once, then runs the
**binary** N separate processes per seed and collapses the result lines. A seed sweep is just
`-seeds`; `-stock` skips the overlay entirely. It defaults to this directory (`-seam-dir` to
override) and is the only supported entrypoint:

```bash
cd GoDES
scripts/experiment.sh -seeds 42,7,1234 -runs 3 ./spotlight/temporal/experiments TestControl
scripts/experiment.sh -stock                      ./spotlight/temporal/experiments TestControl
```

Both legs set `GOTOOLCHAIN=local`, `GOMAXPROCS=1`, `GODEBUG=asyncpreemptoff=1`, `DSTSEED=<seed>`,
no `-race`, no `-test.v`; the only difference is the overlay plus its `dstseam` tag. Run `-h`
for the flags. Tier-A oracle (`scripts/sweep_oracle.py`) reads the per-run artifacts; tier-B
invariant producers are the `spotlight/*/experiments` probes.

Profiling was removed from this entrypoint on 2026-09-17: a sampling profiler perturbs the run
it measures, and its output is a share of snapshots rather than a cost. See
`GoDES/.agents/experiments/2026-09-17-profiler-cost-attribution-refuted.md` (Manager-written).

**Reading the output.** A repeated digest is *the* result; the trace `hash=` and the `stamped=`
draw count differ between runs *by design* — they cover the end-relative teardown tail (0.07%
of events, the last ~1.5%), and the sweep says so on the line rather than calling it a failure.
`digest=` and the event count are the determinism claim. A digest that repeats *across* seeds
is warned about: either the outcome converged, or the seed never reached the run.

## Traces (insight only — never the canonical sweep)

**Two different traces, and this section is about the second one.** The *seam's* schedule trace
(`DSTTRACE`, on by default) is an in-runtime buffer of spawn/ready/park events, written by the
patched runtime into fixed arrays: it takes no lock and starts no goroutine, so it does not
perturb the run, and its cost is 6.5 MB of BSS. `runtime/trace` — what `experiment.sh -trace`
turns on — is the one below, and it *is* perturbing.

`experiment.sh -trace` writes one `runtime/trace` per run. A **traced run is a different,
non-reproducible execution**: `runtime/trace` takes locks, records every goroutine state
change, and its own goroutine interleaves at `GOMAXPROCS=1`, adding schedule events the seam
does not control. Measured on the (since-retired) Temporal probe, same binary: `ev=245929`
untraced, twice, identical — versus **`ev=248843` and `243409` traced**, different from the
baseline *and from each other*. So under `-trace` the identical/DIVERGED verdict is suppressed
(it would be a false alarm every time) and the sweep fails only on a crashed run or a
missing/empty trace file. Never quote traced numbers in the canonical sweep or in a
stock-vs-overlay comparison.

## `check/` — the cheap runnable check

The live instrument verification the 2026-09-24 retirement left unpaid: a
mkpatch.py change otherwise has no way to be checked short of a full spotlight
sweep. It is a `testing/synctest` package with its own module and a `check.sh`
that builds it twice — stock, and with `-overlay` + `-tags dstseed` — runs each
arm in several separate processes, and **asserts** the seam's contract:

```bash
cd check && RUNS=5 ./check.sh     # exit non-zero if any assertion fails
```

* `patched, DSTSEED=42` → one signature across processes (the claim)
* `stock`/`DSTSEED unset` → many signatures (the seam is off / absent)
* decision addresses identical across processes
* per-feature certificates, each in its own test file: **A** reach off vs on gives
  the same SELECT/ORDER; **C+F** survivors attributed to parent + spawn site +
  blocking site, and a goroutine freed on exit; **B** a pure bubble gives zero
  escapes and a real read gives nonzero; **D** `k=0` is byte-identical and `k>=1`
  fires the injector; **lock accounting** an uncontended lock records nothing and
  a contended one records slow path, block, and failed tries

Neutrality is asserted **across processes**, never across bubbles in one
process: the second bubble inherits the first's run queue, so the same seed
gives a different ORDER in bubble 2 with no seam change at all.

## `audit/` — static coverage

Marks every root of nondeterminism (PRNG state, host clock, run-queue mutation), computes
taint, and reports what the seam intercepts and what it does not, with callers.

```
cd audit && go run . -goroot "$(go env GOROOT)" -patched ../patch   # audit the built tree
cd audit && go run . -dir <tree> -mode program                      # audit a target tree (a service, an SDK)
```

`-patched` takes the patch **root** (`../patch`), not the package subdirectory: it is joined
with the package name internally, so `-patched ../patch/runtime` resolves to
`../patch/runtime/runtime`, finds nothing, and used to fall through to the **pristine**
runtime silently -- reporting a seam that intercepts nothing. It now fails closed instead, and
the report names which seam-ADDED modules the census covered:

It answers the coverage question in one run, and it is why the seam is believed complete: it
found a second unrouted PRNG state (`mp.cheaprand64`, invisible to a call-site grep because it
is a struct field) and proved `cputicks` inert (guarded by `blockprofilerate > 0`).

Three instruments were needed because the obvious one is not enough:

1. a **result digest is order-erased by construction** (`model/monitor/monitor.go`) and is
   confounded by the software's own content differences — it can neither certify nor refute
   schedule determinism;
2. the **schedule trace** (spawn + ready + park, each carrying the **caller PC** of the wake)
   with event-by-event diffing says *where* runs diverge, and recorded caller PCs are what
   named `gcSweep` readies `sweep.g`;
3. the **audit** answers the coverage question.

The audit is *static* — it enumerates sources and interception up front. The
reach map is its *dynamic* complement: the audit says the seam can intercept a
site, reach says whether a given config actually visits it (`REACH site=<n>
actors=<k> draws=<n>`). Counts are process-wide, so they include background
system goroutines; use the reach **set** (which sites/paths were visited), not
the exact counts, which are not pinned across processes.

**Reach, as measured.** Both counters are **on by default** for every overlay run — switch one
back off with `DSTREACH=0` / `DSTLOCKS=0` for an off/on comparison — and the report is emitted by
the **shared bench driver**
(`spotlight/runner.Drive`), so every bench gets it with no per-bench wiring. The
first live runs (Temporal control bench, `calm` and `soak`): all 8
sites reached in both; `soak` reached 2.0 M draws
across ~43 k distinct (actor, site) pairs, dominated by the runtime-internal
randomness site (1.1 M) and map iteration (635 k). The table is sized from that
measurement — a 4,096-slot table overflowed a real run by 21,794, which made the
per-site actor counts a silent lower bound; it is now 65,536 slots (1 MB BSS).
`overflow` counts probe-window misses at high occupancy, not just capacity
exhaustion: `soak` reports 2 out of 2.0 M, which is expected at ~66 % load. The
**reach set is unaffected** by a small overflow — every site is still reported —
only the per-site actor counts are a lower bound by that amount.

The reach **set** is the triage signal, and the Tasqueue bench shows it working:
`under-capacity` reaches 6 of the 8 sites (no batch shuffle, no entropy), so that
config cannot expose anything that depends on those two decisions — which is a fact
about the config, measured rather than argued.

**Lock accounting, as measured.** The same runs report `LOCKTOTAL try=0 cont=0
block=0`. That is the expected result at `GOMAXPROCS=1` with async preemption off:
a goroutine holding a `sync.Mutex` runs to its `Unlock` before the scheduler
switches, so the fast path always wins and contention cannot arise — a calm run
showed one contention at process startup. The counter therefore fires on the
pattern that actually matters: **a lock held across a blocking wait**, where the
holder parks and another goroutine tries to take it. Near-zero on a healthy
config is a result (locks are exonerated), not a broken instrument; it is a sparse
signal by construction, not a busy one.

## Feature gates — on by default, one env var each

The overlay build is the outer gate: a `-stock` build carries no patched runtime, so every feature
is **absent** rather than off, and no env var can bring one back. Inside an overlay build the inner
gate is one environment variable per feature, read once in `schedinit` and parsed **fail-closed** —
a malformed value throws, because a gate that silently did nothing would leave a comparison wrong
about what a run carried.

| gate | default | what it controls |
|---|---|---|
| `DSTSEED=n` | `42` (`seed.DefaultRunSeed`) | the seam itself; `0` = off, stock-behaving scheduling |
| `DSTREACH=0` | `1` | site/actor reach map (65,536 slots) |
| `DSTLOCKS=0` | `1` | lock-acquisition accounting (1,024 locks) |
| `DSTIDENT=0` | `1` | actor identity + spawn/blocking site + leak table (8,192) |
| `DSTESC=0` | `1` | in-bubble syscall/clock escape counter (256 PCs) |
| `DSTTRACE=0` | `1` | schedule trace (262,144 events) |
| `DSTREPLAY=n` | `1` | decision table: 0 off, 1 record, 2 replay |
| `DSSWEEP=k` | `0` | switch-delay yields before each park |
| `DSTFAULTS=<profile>` | unset = `quiet` | fault profiles |

**Not gated, and why: the durability counter.** `SEAMIO fsyncs=N` counts every fsync/fdatasync that
reaches the seam, armed or not — the amplification instrument (`export.SeamIORead`, moved in
`runtime.dstIOFaultSys`, which only the syscall-layer hooks call so one `Sync()` counts once). It is one
add on a path that is already a syscall: no allocation, no lock, no clock read, so it cannot move a
schedule under `GOMAXPROCS=1` and needs no on/off comparison. Adding it caught a real double count (799
vs 95 for the same run) — see `.agents/experiments/2026-10-29-etcd-disk-ladder-and-ghost-writes.md`.

**Why the upper block is safe to default on, and the last two are not on at all.** Every gate in
the upper block draws nothing, so switching one off moves no decision — `check/check.sh`
asserts an off/on pair per gate with an identical `SELECT`/`ORDER`, and that certificate is what
lets "on" be the default. `DSSWEEP` yields and an armed fault changes the world: neither is
neutral, so both stay off, and neither is called an instrument. The default seed is
`seed.DefaultRunSeed` so that an overlay run with no `DSTSEED` and a workload with no seed are on
the *same* number.

The one instrument that had a real cost on the way to being default was the replay table's record
mode: its insert probed every slot looking for a free one, so once the table filled, every later
draw scanned all 262,144 of them (real runs make millions of draws). It now stops at capacity and
counts `dstReplayOverflow`, so the record is a **prefix** and the count says how much of the run it
covers. Record mode is a record *of* a run, not the reproducibility mechanism — the seed
is, because decisions are address-pure.

**Reporting.** The driver prints the gate set once per run, so a reader never has to assume the
defaults held:

```
SEAMFEAT seed=42 reach=1 locks=1 ident=1 esc=1 trace=1 replay=1 sweep=0 replay_over=0
```

It comes from `export.SeamFeatureWrite`, which reads the runtime's own gate word (`dstGateMask`),
and the driver no longer force-enables the reach and lock counters — so `DSTREACH=0` now reaches
the run instead of being turned back on underneath it. `seed=0` means the seam is off (`DSTSEED=0`):
the flags then describe configuration rather than activity — nothing draws, and every counter reads
zero.

**`experiment.sh -off` / `-feat`.** The two flags apply gates to every run process, after the run
line's own `DSTSEED=<seed>` (so `-off seam` really switches the seam off) and into the printed
replay command:

```bash
scripts/experiment.sh -off ident,esc           ./spotlight/nats/experiments TestControl
scripts/experiment.sh -feat sweep=3            ./spotlight/raft/experiments TestControl
scripts/experiment.sh -feat replay=0,faults=quiet ./spotlight/etcd/experiments TestControl
```

An unknown feature name is an error, not a flag that quietly did nothing. This is a *different*
axis from `-net-only`, which filters the overlay to `net/` so the runtime files are not in the
build at all and the scheduler stays native — which files are overlaid (build) and which
instruments are on (runtime) are independent, and the two compose.

## What the patch touches (27 GOROOT files, ~2,150 added lines)

19 stock files are replaced and 8 seam modules are added. `†` marks the fault-plane rows, which
`mkpatch.py --no-faults` omits entirely (the neutrality baseline `check.sh` builds).

| file | change |
|---|---|
| `runtime/rand.go` | the seam: pure draws, all 8 decision funnels, the replay table, the coverage counters, seed state |
| `runtime/runtime2.go` | per-goroutine identity + per-site ordinals + identity-table slot + switch-delay counter |
| `runtime/proc.go` | `DSTSEED`/`DSSWEEP`/the feature gates in `schedinit`, child stamping + identity registration, runqput coin flip, batch shuffles, sysmon inert under the seam, trace/block/delay hooks in `gopark`, identity free in `gdestroy`, escape count in `entersyscall` |
| `runtime/proc.go`† | the runqput selective fault hook (dropped scheduling decisions) |
| `runtime/select.go` | `selectgo` pollorder, and bubble adoption before the "outside bubble" fatal |
| `runtime/time.go` | bubbled same-instant timer tie-break — the 5 lines that made Tasqueue exact |
| `runtime/time.go`† | the deadline/timer-drop hook at `t.modify` (covers Sleep, After, NewTimer, Reset, Ticker) |
| `runtime/time_nofake.go` | virtual `nanotime` inside bubbles, including the `g.m.curg` fallback for g0 |
| `runtime/synctest.go`† | the fault window gate rides the bubble clock advance (`bubble.now = dstFaultAdvance(...)`) |
| `runtime/sema.go`† | lost-wakeup and stranded-goroutine selective hooks |
| `runtime/lock_spinbit.go` | contention sampling off, `antiStarve` pinned off |
| `runtime/mgc.go` | automatic GC triggers refused; `bgsweep` wake pinned |
| `runtime/mgcscavenge.go` | scavenger parked, `ready`/`wake` inert |
| `runtime/chan.go` | pre-bubble channel adoption |
| `internal/sync/mutex.go` | lock-acquisition accounting: failed `TryLock` attempts, slow-path entries, blocks |
| `crypto/internal/sysrand/rand.go` | UUID / run-ID hook (covers all 139 production UUID sites) |
| `math/rand/rand.go` | private-generator seed override (the server's time-seeded jitter source) |
| `math/rand/rand.go`† | the seed-collapse hook on `NewSource` |
| `net/dial.go` | `(*Dialer).DialContext` and `(*ListenConfig).Listen` routed to a registered simulator; stock path with none |
| `internal/poll/fd_unix.go`, `fd_fsync_posix.go`† | the machine.io site: Read/Pread/Write/Pwrite/Fsync faults |
| `syscall/zsyscall_linux_amd64.go`† | Fdatasync/Fsync at the syscall layer — etcd's WAL and bbolt bypass `internal/poll` |
| **added** `runtime/zz_seam_base.go` | seed + feature gates + the gate word |
| **added** `runtime/zz_seam_trace.go` | schedule trace + decision replay table |
| **added** `runtime/zz_seam_instruments.go` | reach map, identity table, escape counter, lock accounting |
| **added** `runtime/zz_seam_faults.go`† | the fault window gate, selective decisions, I/O action |
| **added** `runtime/zz_seam_adopt.go` | `dstAdopt` for pre-bubble channels |
| **added** `net/zz_seam_net.go` | the dial/listen hook seam |
| **added** `syscall/zz_seam_io.go`, `internal/poll/zz_seam_io.go`† | the two I/O hook bridges, same op codes |

## Honest limitations

* **Not full schedule determinism.** The teardown tail (~0.1% of events, end-relative) does not
  reproduce. Goroutine exits are not yet traced; that is the next instrument.
* **The host runtime is modified.** "Stock runtime" is no longer true; the *target system's*
  source is untouched, so "we run the real server" survives.
* **A compiler patch is impossible via overlay** (a build uses the installed `compile`).
* **Assumes `GOMAXPROCS=1`.** At >1 P the schedule is not a decision at all, and `-race`
  randomises the run queue by design.
* **Automatic GC is refused**, so a run has no GC pressure (473 MB peak at burst 50 on the
  retired probe, but unbounded in principle) — a fidelity note, not just a cost.
* **`-test.v` once perturbed a measurement.** A first measurement taken with verbose output on
  was wrong. `go tool godes bench` runs `go test -v`, and repeated runs of one seed still give the
  same fingerprint; the SEAMTRACE counts of the `quiet` and `quiet-again` arms within one run do
  differ, so compare fingerprints, not traces.
* **Dependencies cannot be overlaid** (`go help build`: files under `GOMODCACHE` may not be
  replaced), which is why the design funnels through runtime entry points instead of patching
  call sites — an SDK's retry jitter is not otherwise reachable.
* **Lock accounting counts attempts, not cycles.** The unit is failed `TryLock`
  calls, slow-path entries, and blocks — there is no cycle or time number, and the
  report must not be read as one. The mutex's own adaptive spin is **unreachable**
  at `GOMAXPROCS=1` (Go gates it on more than one processor), so no spin kind
  exists. `sync.RWMutex` and the runtime's own internal locks are out of scope.
  The seam also pins the mutex anti-starvation wake off, so these counts describe a
  world without the runtime's own mitigation — an open confound.
* **DSSWEEP is armed, not yet demonstrated to reorder.** The switch-delay yields
  fire (`delay_total>0`) and `k=0` is byte-identical, but a park-time yield does
  not reorder a workload with no concurrent runnable goroutine, and the seam's
  trace does not observe the `gosched` path, so `k` does not reliably move the
  schedule hash. The injection point is the open question: `gopark` is
  legal but weak; `ready`/`runqput` are stronger but run under locks or on g0.
* **The reach/identity/escape counters are diagnostics and draw nothing.** Their
  counts include background system goroutines, so use the reach **set**, not the
  exact counts, which are not pinned across processes.
* **External probes were retired 2026-09-24, and the cheap check was restored**
  as `check/` because a `mkpatch.py` change otherwise had no verification short
  of a full spotlight sweep (the cost that retirement recorded).
