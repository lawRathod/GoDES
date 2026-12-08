---
description: "Reference for the godes command, its flags, targets and error messages, the environment variables the runner and the etcd and Temporal benches read, fault profiles, and the record.json fields."
---

# CLI and environment reference

This page is the lookup table for the `go tool godes` command and for the environment variables
the runner, the fault vocabulary, and the etcd and Temporal benches read. Each row names the
source it was taken from. Where another page disagrees, the source named here is what the code
does.

`godes` is a Go tool of this module, so `go tool godes` works from anywhere inside the checkout.
From another module, install the binary (`GOBIN=$HOME/bin go install ./cmd/godes` in the checkout)
and run `godes`; see [Run your Go service](../get-started/bench.md).

## 1. The `go tool godes` CLI

### 1.1 Commands

| Form | What it does | Source |
|---|---|---|
| `godes` | Prints the usage text to stderr and exits 2. | `cmd/godes/main.go:83-87` |
| `godes help`, `-h`, `--help` | Prints the usage text to stdout and exits 0. | `cmd/godes/main.go:100-102` |
| `godes bench list [--json]` | Lists the registered benches and prints a hint that any package directory works. `--json` emits only the `benchSpec` array. | `cmd/godes/main.go:140-170` |
| `godes bench run <bench\|dir> [flags] [-- go-test-flags]` | Runs one bench; the target is a registered name or a package directory (section 1.2). | `cmd/godes/main.go:224-429` |
| `godes bench <bench\|dir> [flags]` | Shorthand for `bench run`: a first word that is not `list`, `run` or `check` is passed to `bench run`. | `cmd/godes/main.go:113-129` |
| `godes bench check <bench\|dir> [flags]` | Runs `scripts/bench_check.sh` from the checkout root. For a directory, the path is made absolute first. The script accepts `<bench\|dir> [--run] [-faults PROFILE]`. | `cmd/godes/main.go:452-480`; `scripts/bench_check.sh:1-30` |
| `godes bench` | Prints the usage text to stderr and fails with `bench: want list, run or check`. | `cmd/godes/main.go:113-117` |
| `godes overlay gen [-goroot DIR]` | Regenerates the runtime overlay for a GOROOT. | `cmd/godes/main.go:496-523` |
| `godes overlay verify` | Checks that the generated patch matches the installed Go toolchain. | `cmd/godes/main.go:525-551` |
| `godes profiles [--compact]` | Runs `go run ./cmd/dstprofiles`, which prints every fault profile and its dose. | `cmd/godes/main.go:553-562`; `cmd/dstprofiles/main.go:12-33` |
| `godes docs [make-args]` | Runs `make docs` from the checkout root: it installs the docs dependencies and serves the site with `mkdocs serve -o`. | `cmd/godes/main.go:564-575`; `Makefile:96-101` |

### 1.2 Targets: a registered name or a directory

The first argument after `bench run` is classified in this order
(`cmd/godes/main.go:191-222`):

1. A registered bench name (section 1.4) wins, even if a directory with the same name exists.
2. Otherwise the argument is a path if it starts with `./`, `../` or `/`, or if it names an existing
   directory.
3. Anything else fails with `bench run: unknown bench "<arg>" (try `godes bench list`, or pass a
   directory such as ./mybench)`.

A path target runs `go test` inside that directory with the package `.`. The tags are `dstseam`, or
`dstseam,dstfault` when `-faults` names a profile other than quiet. The overlay is the checkout's
`runtime_overlay/patch/overlay.json` and the toolchain is the `go` on `PATH`
(`cmd/godes/main.go:216-222`, `361-367`, `584-609`). A bench that needs other tags or a pinned
toolchain must be run by registered name.

The directory may be inside the checkout or in any other Go module. The checkout that supplies the
overlay is found in this order (`cmd/godes/main.go:660-698`):

1. `$GODES_ROOT`, which must be an existing directory.
2. The nearest directory above the current one that holds both `go.mod` and `spotlight/`.
3. For a path target, `go list -m -f '{{.Dir}}' github.com/lawRathod/GoDES/spotlight/runner`
   run in the target directory; the checkout is two levels above that module directory. A module
   from the module cache does not qualify, so the target module must `replace` the runner to a
   checkout.

### 1.3 `bench run` flags

| Flag | Value | What it sets or does | Source |
|---|---|---|---|
| `-seed N` | decimal | Sets `DSTSEED=N`. `0` means "no seed" and leaves the bench's own seed list in force. | `cmd/godes/main.go:263-268`; `seed/seed.go:64-80` |
| `-faults PROFILE` | profile name, optionally `@N` | Sets `DSTFAULTS`. Unless the value is `""`, `0`, `off`, `false`, `no`, `none` or `quiet`, the fault tags are used instead of the quiet tags. | `cmd/godes/main.go:269-274`, `797-803` |
| `-pin K=V` | repeatable | Sets `DSTPIN=K=V,...` in the order given. | `cmd/godes/main.go:293-298`, `620-624` |
| `-pinfile FILE` | repeatable | Sets `DSTPINFILE`. A missing file is exit code 6. | `cmd/godes/main.go:299-304`, `341-358`, `625-634` |
| `-pins` | flag | Sets `DSTPINS=1`: the bench prints its pinnable knobs for seed 1 and returns. | `cmd/godes/main.go:305-306`, `635-637` |
| `-budget DUR` | Go duration | Sets `DSTBUDGET`, the wall-clock limit for one run. | `cmd/godes/main.go:275-280`, `640-642` |
| `-record DIR` | directory | Sets `DST_RECORD`, plus `DST_RECORD_TAGS` and, with an overlay, `DST_RECORD_OVERLAY`. | `cmd/godes/main.go:281-286`, `644-654` |
| `-cover PKG` | package pattern | Adds `-cover -coverpkg PKG -covermode atomic -coverprofile`, writing under `out/cov/` in the checkout (registered name) or the current directory (path). | `cmd/godes/main.go:287-292`, `368-388` |
| `-h`, `--help` | flag | Prints the usage text. | `cmd/godes/main.go:307-309` |
| `--` | separator | Everything after it goes to `go test`, for example `-run` and `-timeout`. | `cmd/godes/main.go:245-252` |
| anything else | | Goes to `go test` as well. | `cmd/godes/main.go:310-311` |

The default test selection is `-run ^TestBench$ -count=1 -v` (`cmd/godes/main.go:390`). A `-run` after
`--` overrides it; the Temporal and etcd examples use that to pick a test.

Relative `-record` and `-pinfile` paths resolve against the current directory for a path target and
against the checkout root for a registered name (`cmd/godes/main.go:331-364`, `641-654`).

`-pin` and `-pinfile` reach only benches whose world runs through `runner.ApplyPins`. Temporal's
`TEMPORAL_PINS` is a separate parser, so neither reaches it (section 2.3).

### 1.4 Environment the CLI supplies

| Variable | Value | Source |
|---|---|---|
| `GOMAXPROCS` | `1` | `cmd/godes/main.go:614` |
| `GODEBUG` | `asyncpreemptoff=1` | `cmd/godes/main.go:615` |
| `GOMEMLIMIT` | the caller's value, else `2GiB` | `cmd/godes/main.go:616` |
| `GOTOOLCHAIN` | the caller's value, else `local` | `cmd/godes/main.go:617` |
| `DSTSEED`, `DSTPIN`, `DSTPINFILE`, `DSTPINS`, `DSTFAULTS`, `DSTBUDGET`, `DST_RECORD`, `DST_RECORD_TAGS`, `DST_RECORD_OVERLAY` | set only when the matching flag is present | `cmd/godes/main.go:620-654` |

To run a bench with a bare `go test`, set the same variables yourself and pass
`-tags dstseam[,dstfault] -overlay <checkout>/runtime_overlay/patch/overlay.json -count=1 -v`.

### 1.5 Registered benches

`godes bench list --json` encodes this table with the fields `name`, `dir`, `quietTags`, `faultTags`,
`toolchain` and `overlay` (`cmd/godes/main.go:73-81`). Only [etcd](../examples/etcd.md) and
[Temporal](../examples/temporal.md) are documented on this site; the others are code only.

| Name | Directory | Quiet tags | Fault tags | Toolchain | Overlay | Source |
|---|---|---|---|---|---|---|
| `nats` | `spotlight/nats` | `dstseam` | `dstseam,dstfault` | host `go` | repo | `cmd/godes/main.go:74` |
| `tasqueue` | `spotlight/tasqueue` | `dstseam` | `dstseam,dstfault` | host `go` | repo | `cmd/godes/main.go:75` |
| `raft` | `spotlight/raft` | `dstseam` | `dstseam,dstfault` | host `go` | repo | `cmd/godes/main.go:76` |
| `etcd` | `spotlight/etcd` | `dstseam` | `dstseam,dstfault` | host `go` | repo | `cmd/godes/main.go:77` |
| `temporal` | `spotlight/temporal` | `integration,dstseam` | `integration,dstseam,dstfault` | host `go` | repo | `cmd/godes/main.go:78` |
| `cockroach` | `spotlight/cockroach` | `dstnet` | `dstnet,dstfault` | pinned `$HOME/toolchains/go1.26.6/bin/go` | `$HOME/.cache/godes/ov126full/overlay.json` | `cmd/godes/main.go:79`, `600-609` |
| `asynq` | `spotlight/asynq` | `dstseam` | `dstseam,dstfault` | host `go` | repo | `cmd/godes/main.go:80` |

A registered bench whose directory has its own `go.mod` runs from that directory with package
`./...`; otherwise it runs from the checkout root (`cmd/godes/main.go:361-367`). Only `cockroach`
uses the pinned toolchain, and the CLI fails if it is missing.

### 1.6 Messages worth recognising

| Message | Cause | Source |
|---|---|---|
| `bench run: unknown bench "x" (try `godes bench list`, or pass a directory such as ./mybench)` | `x` is neither a registered name nor a path | `cmd/godes/main.go:196` |
| `bench run: no directory at <path>: ...` | a `./`, `../` or `/` argument that does not exist | `cmd/godes/main.go:204` |
| `bench <name>: go test ran no TestBench in <dir>; either the package has no func TestBench(t *testing.T), or its file is excluded by -tags <tags> (add //go:build dstseam to the bench file)` | the package built but nothing ran | `cmd/godes/main.go:423` |
| `bench <name>: the package is excluded by build constraints; ...` and `... has no Go files; a bench needs a _test.go file with func TestBench(t *testing.T)` | `go test` found no files to build | `cmd/godes/main.go:431-441` |
| `overlay missing at <path>; run `go tool godes overlay gen` for this bench's toolchain` | the overlay was not generated | `cmd/godes/main.go:595` |
| `overlay verify: patch was generated for go1.27.3, this toolchain is <v>; run `go tool godes overlay gen`` | wrong Go version | `cmd/godes/main.go:547` |
| `GODES_ROOT=<dir> is not a directory; point it at the GoDES checkout` | bad `$GODES_ROOT` | `cmd/godes/main.go:676` |
| `cannot find the GoDES checkout from <cwd>: set GODES_ROOT, run from inside the checkout, or make the target module require and replace github.com/lawRathod/GoDES/spotlight/runner (go list: ...)` | no root by any of the three routes | `cmd/godes/main.go:695` |
| `not inside the GoDES repository (no go.mod + spotlight/ above); set GODES_ROOT or run from inside the checkout` | `profiles` or `docs` run outside a checkout | `cmd/godes/main.go:697` |
| `pinfile "<path>" does not exist` | a missing `-pinfile`, exit code 6 | `cmd/godes/main.go:352` |

### 1.7 `overlay`, `profiles`, `docs`

| Command | Detail | Source |
|---|---|---|
| `overlay gen` | Runs `python3 mkpatch.py --goroot <DIR>` with the working directory `runtime_overlay` and `GOTOOLCHAIN=local`. Without `-goroot`, the directory comes from `go env GOROOT`. `-goroot` and `--goroot` are both accepted; other arguments are ignored. The default output is `runtime_overlay/patch/overlay.json` and `runtime_overlay/patch/goroot.patch` (`runtime_overlay/mkpatch.py:234`, `358-362`); it does not populate a bench-specific cache path such as `cockroach`'s. | `cmd/godes/main.go:496-523`; `runtime_overlay/mkpatch.py:234`, `358-362` |
| `overlay verify` | Reads `runtime_overlay/patch/goroot.patch`, extracts the `against goX.Y.Z` version, normalises it by cutting at the first `-`, compares it with `go env GOVERSION`, and prints `overlay: <version> matches this toolchain` on success. | `cmd/godes/main.go:525-551`, `577-582` |
| `profiles` | Delegates to `cmd/dstprofiles`. Default output is one block per profile, `name: first fault` then indented continuation lines; `--compact` prints one `name<TAB>fault` line per fault. `-h`/`--help` prints its own usage. | `cmd/godes/main.go:553-562`; `cmd/dstprofiles/main.go:12-33` |
| `docs` | Delegates to `make docs`, forwarding arguments to `make`. The target installs `docs/requirements.txt` into `.venv` and runs `mkdocs serve -o`. | `cmd/godes/main.go:564-575`; `Makefile:96-101` |

### 1.8 Exit codes

| Code | Meaning | Source |
|---|---|---|
| 0 | Success, help, or a child command that exited 0. | `cmd/godes/main.go:100-102` |
| 1 | Any other returned error: unknown bench, a failed `go test`, a missing overlay, a root that cannot be found. | `cmd/godes/main.go:107-110`, `767-773` |
| 2 | No top-level command, or an unknown one. `bench` with no subcommand prints the usage and returns 1, not 2. | `cmd/godes/main.go:83-87`, `103-106`, `113-117` |
| 6 | A `-pinfile` path does not exist. | `cmd/godes/main.go:352` |
| child's code | `go test`, `make`, `python3` or `scripts/bench_check.sh` exited non-zero; the CLI returns its code. | `cmd/godes/main.go:748-757` |

## 2. Environment variables

The runner reads its variables from the process environment; `godes bench` only translates
its flags into them. Running a bench with a bare `go test` therefore skips all the CLI
translation and uses only what the shell exports.

### 2.1 Variables read by the runner and the fault vocabulary

| Variable | Meaning | Accepted values | Default | Source |
|---|---|---|---|---|
| `DSTSEED` | The one global run seed. When set and non-zero it replaces the bench's whole seed list with a single seed. | Positive decimal. `0` and the empty string mean "not set"; any other non-number, or a value above `math.MaxInt64`, panics. | Unset: the bench's own `Seeds`, or `42` if the bench declares none. | `seed/seed.go:13-16`, `28-42`, `64-80`; `spotlight/runner/bench.go:152-162` |
| `DSTFAULTS` | The fault profile for the run. | A profile name (section 3), optionally suffixed `@N` to arm only fault index `N`; `1`, `on`, `true`, `yes` mean `adversarial`; `0`, `off`, `false`, `no` mean `quiet`. A comma inside the value is **not** a list here: the runner treats it as part of one name and refuses it. Unknown names are errors. | Unset: `quiet`, unless the bench sets `Faults: true`, in which case `adversarial`. None of the seven registered benches sets `Faults: true`. | `spotlight/runner/bench.go:164-201`, `425-449`; `faults/profile.go:44-203` |
| `DSTPIN` | A pin list for a runner-pinned world. Pins from `DSTPINFILE` are applied first, then `DSTPIN` on top; a later pin for the same knob wins. | Comma-separated `name=value`. A duplicate name, a missing `=`, an empty name or an empty value is refused. The value must parse into the world field's own type. | Empty: no pins. | `spotlight/runner/pins.go:11-12`, `27-65`, `107-126`, `210-270` |
| `DSTPINFILE` | One or more named worlds. | Comma-separated paths, applied in order, so a later file overrides an earlier one. Each file is one `name=value` entry per line; blank lines and lines starting with `#` are ignored. | Empty: no files. | `spotlight/runner/pins.go:14-15`, `67-105` |
| `DSTPINS` | Turns a bench into a listing of its pinnable knobs for seed 1, then returns without running. | Any non-empty value, including `0`. The bench must declare a `World` hook or the run fails. | Unset. | `spotlight/runner/pins.go:17-19`; `spotlight/runner/bench.go:112-122` |
| `DSTWORLDS` | Turns a bench into a world index: one `WORLD <bench>@seed<N> <json>` line per seed, then returns. | `1`, `1,7,42`, `1-64`, or a mix such as `1-3,9,20-22`. A reversed range or a non-number is an error. The bench must declare `World`. | Unset: a run. | `spotlight/runner/worlds.go:11-56`, `58-90`; `spotlight/runner/bench.go:123-130` |
| `DSTBUDGET` | Wall-clock limit for one run. | A Go duration string with a positive value, e.g. `200s`, `10m`. An unparsable or non-positive value is silently ignored and the bench's own `Budget` is used. | The bench's `Budget`. | `spotlight/runner/bench.go:142-150` |
| `DSTDOSE` | Multiplies the magnitude of every armed fault. For a non-zero `Scale`, the new value is `1000 + (Scale-1000)*dose`; for an `Offset`, it is `Offset*dose`. It does not change rates, counts, repeats or windows. | A positive finite float. Zero, negative, NaN and Inf are refused. A dose that rounds a magnitude to no effect is refused. If nothing armed carries a magnitude, the dose is refused. | `1` (the profile as declared). | `spotlight/runner/bench.go:313-349`, `353-365` |
| `DSTANCHOR` | Anchors every armed fault that carries a window but no anchor to the runner's drive mark. Machine-plane windows are skipped, not anchored. | Exactly `drive`. The code rejects every other spelling; it also refuses the value when there is no anchorable window left (a window on a machine-plane fault is skipped and does not count). | Empty: no anchoring. | `spotlight/runner/bench.go:366-384` |
| `DSTRATE` | Replaces the rate of every armed fault that carries one. | Integer permille, `1..1000` (`1000` means every eligible event). A value with no armed rate is refused. | Empty: declared rates kept. | `spotlight/runner/bench.go:385-400` |
| `DSTWINDOW` | Replaces the window of every armed fault that carries one. | `start,end` in milliseconds; `start >= 0`, and `end == 0` (open-ended) or `end > start`. A value with no armed window is refused. | Empty: declared windows kept. | `spotlight/runner/bench.go:401-421` |
| `DST_RECORD` | Root of the record directory layout. When unset, no `record.json` is written at all. | A directory path. | Unset. | `spotlight/runner/record.go:146-150`, `251-256` |
| `DST_RECORD_TAGS` | The build tags stamped into every row. | Any string. | Empty when the runner is invoked directly; `godes bench -record` sets `stock` when the chosen tag set is empty. | `spotlight/runner/record.go:207-217`; `cmd/godes/main.go:649`, `812-817` |
| `DST_RECORD_OVERLAY` | The overlay file whose SHA-256 is stamped into every row. | A file path. | Empty: the stamped hash is `none`. An unreadable file stamps `unreadable`. | `spotlight/runner/record.go:213`, `228-240` |
| `DST_SCHED_TRACE` | Dumps the runtime seam's scheduler trace after the run. | A file path, or a directory (then the file is `<dir>/run-<pid>.trace`). | Unset. | `spotlight/runner/runner.go:207-214` |
| `RUNNER_DUMP_DEADLOCK` | On a recovered bubble deadlock, prints `DEADLOCK-DUMP` and all goroutine stacks to stderr. | Any non-empty value. | Unset. | `spotlight/runner/runner.go:175-180` |
| `DSTNET_REPORT` | Prints each address that escaped the simulated network, once. | Any non-empty value. | Unset. | `net/seam/seam.go:280-284` |

A `DSTDOSE`, `DSTANCHOR`, `DSTRATE` or `DSTWINDOW` override is applied by `runner.Run` when it
builds a schedule from `DSTFAULTS`. A bench that installs its own schedule (the etcd cluster
driver is one) never passes through that path and ignores them.

`DSTRATE` is intentionally named without an underscore; it is not `DST_RATE`. Several etcd
drivers use `DST_RATE` for a different quantity, an arrival rate in writes per second
(`spotlight/etcd/experiments.go:604`).

### 2.2 Fault-carrier variables

These are the `faults` package's other environment vocabulary. The runner refuses them when
they are set: `runner.Drive` calls `faults.CarriersSetFromEnv` and aborts with a refusal row
naming the variables, because a carrier alongside the runner's resolved schedule arms nothing
(`spotlight/runner/runner.go:118-130`). They are read by `faults.FromEnv` and by
the runtime overlay's self-checks, not by `godes bench`.

| Variable | Site and primitive | Accepted value | Source |
|---|---|---|---|
| `DSTCLOCK` | `machine.clock`, `delay` (a clock-scale magnitude) | `startMs:endMs:permille` | `faults/fromenv.go:27-34`, `123-158` |
| `DSTDEADLINE` | `machine.timer`, `delay` (a deadline-scale magnitude) | `startMs:endMs:permille` | `faults/fromenv.go:27-34` |
| `DSTTIMERDROP` | `machine.timer`, `drop` | `startMs:endMs:permille` | `faults/fromenv.go:27-34` |
| `DSTSTRAND` | `machine.sched`, `drop` with key `runq` | `startMs:endMs:permille` | `faults/fromenv.go:31` |
| `DSTLOSTWAKE` | `machine.sched`, `drop` with key `sem` | `startMs:endMs:permille` | `faults/fromenv.go:32` |
| `DSTSEEDCOLLAPSE` | `machine.rand`, `collapse` | `startMs:endMs:permille` | `faults/fromenv.go:33` |
| `DSTFAULTSEED` | Seed of the fault schedule built by `machine.InstallFromEnvWith` | Unsigned decimal; empty means 0 | `faults/fromenv.go:83-101`; `faults/machine/machine.go:166-188` |
| `DSTFAULTACTOR` | Actor id of that schedule | Unsigned decimal; empty means 0 | `faults/fromenv.go:103-121`; `faults/machine/machine.go:166-188` |

`machine.InstallFromEnvWith` is only called by `runner.Drive` when the run has no schedule and
is not marked `Unfaulted` (`spotlight/runner/runner.go:135-144`). `runner.Run` passes
`Unfaulted: sched == nil` (`spotlight/runner/bench.go:530-534`), so none of the registered
benches reaches that path; on those benches `DSTFAULTSEED` and `DSTFAULTACTOR` have no effect.
The six carriers are still the fault vocabulary's public env form and are exercised by
`runtime_overlay/check/check.sh` (for example `DSTDEADLINE=0:0:500` at line 301).

### 2.3 Per-bench variables

Only the Temporal and etcd benches are documented here. `nats`, `asynq` and `cockroach` read no
bench-specific variables, and `raft` and `tasqueue` have their own (`LB_*`, `LD_*`, `SC_*`, `SL_*`,
`TQ_PINS`) that are described in their package docs, not here. They read only the runner variables
in section 2.1. The `cmd/faultlab-*` binaries are Kubernetes-side drivers, not `godes`
subcommands, and are outside this page.

#### temporal

`TEMPORAL_PINS` is the world's pin vocabulary. It is read by `PinsFromEnv` and applied by
`benchFor`, so it reaches every Temporal arm, not only the zombie arm
(`spotlight/temporal/bench_test.go:138-186`). Its grammar is a comma-separated `key=value`
list; a duplicate key is not refused, the last occurrence wins; an unknown key is refused.
The value is a comma-separated list, so the whole pin set must be quoted in the shell.

| Key group | Keys and accepted values | Source |
|---|---|---|
| Workload and load | `workload` = one of `program`, `heartbeat`, `bystander`, `charge`, `fanout`, `poison`, `nested`, `timer`, `downstream`; `max_runs` (integer `>= 0`); `every_ms`, `activity_ms` (integer `>= 0`); `ops` (integer `>= 0`); `wft_timeout_ms` (integer `>= 0`); `arrivals` = `const` or `poisson` | `spotlight/temporal/config.go:1085-1111`; `spotlight/temporal/workloads.go:32-115` |
| Activity and workflow deadlines | `stc_ms` (`> 0`); `sts_ms`, `s2s_ms` (`>= 0`); `sts_s2c_ms`, `s2c_ms` (`>= 0`); `sticky_s2s_ms` (`>= 0`); `act_max_attempts` (`>= 0`; `0` is the server default) | `spotlight/temporal/config.go:1227-1255`, `1339-1345` |
| Concurrency | `act_conc` (`> 0`); `wft_conc` (`> 0`); `pollers` (`>= 2`); `pollers_window` = `at_ms/dur_ms/pollers` entries separated by `;` (`at_ms >= 0`, `dur_ms > 0`, `pollers >= 1`); `conc_window` = `at_ms/dur_ms/pct` entries separated by `;` (`at_ms >= 0`, `dur_ms > 0`, `pct > 0`) | `spotlight/temporal/config.go:1325-1337`, `1445-1486` |
| Heartbeat and bystander | `hb_timeout_ms` (`>= 0`); `bystander_hb` (`>= 0`); `hb_blackout_at` (`>= 0`); `hb_blackout_ms` (`>= 0`); `bystander_every_ms` (`>= 0`) | `spotlight/temporal/config.go:1161-1190` |
| Downstream service | `ds_c` (a non-negative number, truncated to an integer that must be `>= 1`); `ds_l0_ms`, `ds_slow_at_ms`, `ds_slow_ms`, `ds_kill_at_ms` (non-negative numbers); `ds_growth`, `ds_slow_factor` (non-negative floats); `ds_variant` = `zombie` or `aware` | `spotlight/temporal/config.go:1191-1225`; `spotlight/temporal/downstream.go:21-24` |
| Retries and caller | `wf_retry` = `max_attempts/initial_ms/backoff` (attempts and initial `>= 0`, backoff `>= 1`); `retry_backoff` (`>= 0` ms); `retry_patience` (`>= 0` ms); `retry_jitter` (`0..100` percent); `retry_failed` (`>= 0`); `caller_timeout_ms` (`>= 0`); `caller_max` (`>= 1`); `caller_uncapped` = `1`/`true` or `0`/`false`; `caller_id_reuse` = `1`/`true` or `0`/`false`; `kill_switch_ms` (`>= 0`) | `spotlight/temporal/config.go:1272-1318`, `1367-1391`, `1433-1443` |
| Storage and transport | `store=disk`; `shards` (`> 0`); `transport` = `sim` or `real` | `spotlight/temporal/config.go:1121-1126`, `1257-1262`, `1392-1400` |
| Restarts | `restart` = `none`, or one or more `at_ms/pause_ms` entries separated by `;`; `server_restart` = `at_ms/pause_ms` | `spotlight/temporal/config.go:1347-1366` |
| Other | `gap` = `at_ms/pause_ms` (both positive); `no_wait` = `1`/`true`; `ns_rps` (`> 0`); `backlog_emit_ms` (`> 0`); `max_idle_ms` (`> 0`); `schedule_every` = `every_ms` or `every_ms/catchup_ms`; `r2_retry` = `attempts/sleep_ms` (attempts `>= 1`, sleep `>= 0`); `dc_window` = `key/at_ms/value`; `dc_<key>` = an integer, bool or duration; `vocabulary` = comma-separated subset of `activity`, `timer`, `fail` | `spotlight/temporal/config.go:1127-1160`, `1319-1324`, `1401-1432`, `1488-1521`, `1543-1559` |

Temporal's other environment variables are instrument bounds rather than world pins:

| Variable | Meaning | Accepted values | Default | Read by | Source |
|---|---|---|---|---|---|
| `TEMPORAL_RUN_MS` | Length of the offering window, in virtual ms. | Positive integer; an invalid value silently falls back. | `10000` | All arms (through `runWindowMs`). | `spotlight/temporal/config.go:17-30`, `38-49` |
| `TEMPORAL_DRAIN_MS` | Length of the drain window, in virtual ms. | Positive integer; invalid falls back. | `5000` | All arms. | `spotlight/temporal/config.go:17-30` |
| `TEMPORAL_SAMPLE_MS` | Drain sampling cadence, in virtual ms. | Positive integer; invalid falls back. | `100` | All arms. | `spotlight/temporal/config.go:21-33` |
| `TEMPORAL_STORE_SETTLE_MS` | Extra wait before re-reading the durable store. | Positive integer; invalid falls back. | `0` | Arms that read the durable store. | `spotlight/temporal/config.go:35-49` |
| `TEMPORAL_ARRIVAL` | Legacy arrival-process switch. `exp` and `poisson` select Poisson; anything else selects the bounded constant process. A world `arrivals` pin wins over it. | `exp`, `poisson`, anything else | constant | All arms through `arrivalMode`. | `spotlight/temporal/vocabulary.go:10-30` |
| `TEMPORAL_ZOMBIE_EXP` | Overrides the `exp` name (the cell directory) of the zombie arm. | Any string | `zombie-activities-2026-11-10` | `TestBenchZombie`. | `spotlight/temporal/bench_test.go:291-301` |
| `TEMPORAL_BUDGET_MS` | Overrides the zombie arm's wall budget. | Positive integer milliseconds; invalid is ignored. | `5m` | `TestBenchZombie`. | `spotlight/temporal/bench_test.go:302-309` |
| `TEMPORAL_R5_EXPECT` | Names what the impatient-caller cell asserts. Required by that arm. | `control`, `timeout`, `reuse`, `kill` | None; the test fails if unset. | `TestBenchImpatientCaller`. | `spotlight/temporal/bench_test.go:78-135` |
| `TEMPORAL_DUMP_HISTORY` | Dumps one workflow's full history into the test log. | Any non-empty value | Unset | Any arm that polls history. | `spotlight/temporal/server.go:1741-1747` |
| `TEMPORAL_DUMP_OPENERS` | Prints the stacks of `connectionOpener` goroutines at stop. | Any non-empty value | Unset | Any arm that stops the server. | `spotlight/temporal/server.go:2080-2087` |
| `TEMPORAL_DUMP_METRICS` | Prints the captured metric names at the first check. | Any non-empty value | Unset | Any arm that captures metrics. | `spotlight/temporal/checks.go:1247-1253` |
| `GODES_EXPERIMENT` | Selects the `bystander` driver. | The single value `bystander` | Unset: `TestBenchBystander` skips. | `TestBenchBystander`. | `spotlight/temporal/bench_test.go:201-205` |

`TestBenchDeadlineCollapse` and `TestBenchZombie` also require `TEMPORAL_PINS` to be set at
all; they skip with a message when it is empty (`spotlight/temporal/bench_test.go:33-37`,
`270-278`).

#### etcd

`GODES_EXPERIMENT` selects an etcd driver. It does nothing unless the driver's test is also
selected with `-- -run <test>`; the default `^TestBench$` is not gated by it. The following
values are the complete set found in the package:

| `GODES_EXPERIMENT` | Test | Source |
|---|---|---|
| `churn` | `TestChurn` | `spotlight/etcd/churn_test.go:16-21` |
| `quota` | `TestQuota` | `spotlight/etcd/quota_test.go:16-21` |
| `lease` | `TestLease` | `spotlight/etcd/lease_test.go:19-24` |
| `disk` | `TestDisk` | `spotlight/etcd/disk_test.go:17-22` |
| `metrics` | `TestMetrics` | `spotlight/etcd/metrics_test.go:21-26` |
| `lifecycle-bench` | `TestLifecycle` | `spotlight/etcd/lifecycle_bench_test.go:21-27` |
| `recovery-bench` | `TestRecovery` | `spotlight/etcd/recovery_bench_test.go:15-19` |
| `metastable-bench` | `TestMetastable` | `spotlight/etcd/metastable_bench_test.go:23-28` |
| `metastable-cluster` | `TestMetastableCluster` | `spotlight/etcd/metastable_cluster_bench_test.go:186-194` |
| `cluster` | `TestClusterExperiment` | `spotlight/etcd/cluster_test.go:26-30` |
| `peerdown` | `TestPeerDownExperiment` | `spotlight/etcd/peerdown_test.go:12-16` |

The etcd drivers read these `DST_*` variables. Defaults are the value in the source; a
`-pin name=value` can override any exported field of the driver's world after the
environment has been read (`spotlight/etcd/experiments.go:74-76`, `244-246`).

| Driver | Variables and defaults | Source |
|---|---|---|
| `churn` | `DST_KEYS=200`, `DST_VALUE=256`, `DST_OVER=20`, `DST_QUOTA=0`, `DST_SAMPLE=200`, `DST_EVERY=0`, `DST_PERIOD=""` (auto-compaction retention), `DST_DEFRAG=0` (seconds), `DST_ARRIVAL=""` (`const` or `exp`; `exp` requires `DST_EVERY>0`) | `spotlight/etcd/experiments.go:44-88` |
| `quota` | `DST_QUOTA=524288`, `DST_VALUE=4096`, `DST_ORDER=disarm-first` (or `defrag-first`) | `spotlight/etcd/experiments.go:142-161` |
| `lease` | `DST_TTL=2` (seconds), `DST_LEASED=1`, `DST_LOAD=8`, `DST_RUN_MS=8000` | `spotlight/etcd/experiments.go:202-208` |
| `disk` | `DST_PUTS=150`, `DST_EVERY=20`, `DST_WRITERS=1`, `DST_VALUE=256`, `DST_TIMEOUT=0` | `spotlight/etcd/experiments.go:249-257` |
| `metrics` | `DST_QUOTA=524288`, `DST_KEYS=200`, `DST_VALUE=256`, `DST_OVER=10`, `DST_METRICS=127.0.0.1:40020` | `spotlight/etcd/experiments.go:337-345` |
| `lifecycle-bench` | `DST_QUOTA=2097152`, `DST_VALUE=4096`, `DST_QUEUE=1500`, `DST_HOLD=3` (seconds), `DST_STORM=10` (seconds), `DST_WORKERS=8` | `spotlight/etcd/experiments.go:405-411`; `spotlight/etcd/lifecycle_bench_test.go:41` |
| `recovery-bench` | `DST_QUEUE=1500`, `DST_STORM=10` (seconds), `DST_HOLD=3` (seconds), `DST_HOLD_EVERY_MS=20`, `DST_BUCKET_MS=250`, `DST_WORKERS=8`, `DST_VALUE=4096`, `DST_STORM_RETRY=sync` (arm label) | `spotlight/etcd/recovery_bench_test.go:20-25`, `53-55`, `61-87` |
| `metastable-bench` | `DST_QUOTA=2097152`, `DST_VALUE=4096`, `DST_RATE=350`, `DST_WORKERS=8`, `DST_OPERATOR_DELAY_MS=1000`, `DST_HORIZON_MS=120000`, `DST_RETRY=sync` (also `backoff`, `drop`, `budget5`), `DST_ARRIVAL=""` (`exp` selects Poisson; anything else is constant), `DST_KEYS=200`, `DST_STOP_LOAD_MS=0`, `DST_QUEUE=0`, `DST_KILL_SWITCH_MS=0`, `DST_AUTOCOMPACT=""`, `DST_BURST_AT_MS=0`, `DST_BURST_WRITES=0`, `DST_KILL_AT_MID` (exactly `1`), `DST_QUEUE_CAP=-1`; `DST_ARRIVAL_MODE=schedule` is the default, and any other value uses the tick path | `spotlight/etcd/experiments.go:600-618`; `spotlight/etcd/metastable_bench_test.go:99`, `293-305`, `702-710` |
| `metastable-cluster` | `DST_QUOTA=1900000`, `DST_RATE=12`, `DST_KEYS=200`, `DST_WORKERS=8`, `DST_HORIZON_MS=1000000`, `DST_QUEUE_CAP=4096`, `DST_BURST_WRITES=0`, `DST_BURST_AT_MS=0`, `DST_BURST_WINDOW_MS=0`, `DST_PARTIAL=0`, `DST_AUTOCOMPACT=1s`, `DST_RETRY=retryall`, `DST_ORDER=followers-first` (a `leader-first` value is preserved; every other value becomes `followers-first`), `DST_ARRIVAL=exp` | `spotlight/etcd/metastable_cluster_bench_test.go:49-103` |
| `cluster` | `DST_SEED=1`, `DST_DOSE=0`, `DST_START=500`, `DST_END=3500`, `DST_RUN_MS=6000`, `DST_WRITERS=2`, `DST_KILL_AT=0`, `DST_RESTART_AT=0`, `DST_DOWN_MS=500`, `DST_TTL=0`, `DST_CATCHUP=0` | `spotlight/etcd/cluster_test.go:26-30`, `151`, `214-222`, `324` |
| `peerdown` | `DST_DOWN=2000` (ms) | `spotlight/etcd/peerdown_test.go:16` |

The two cluster-quorum tests are not gated by `GODES_EXPERIMENT`; they read their variables
whenever their test name is selected:

| Test | Variables and defaults | Source |
|---|---|---|
| `TestClusterPoissonFillRaisesNoSpace` | `DST_VALUE_BYTES=1536`, `DST_HORIZON_S=60`, `DST_RATE=27` (arrivals/s; `0` = unpaced), `DST_SEED=1`, `DST_KEYS=0`, `DST_ARRIVAL=exp` (any other value is the constant process), `DST_AUTOCOMPACT=""`, `DST_QUOTAS` = comma-separated byte counts for the three members, `DST_REQUIRE_FIRE=1`, `DST_ARRIVAL_MODE=schedule` (the default; `channel` selects the channel path), `DST_CSV` and `DST_TRACE_CSV` = output paths | `spotlight/etcd/cluster_quorum_write_test.go:78-116`, `356`, `369-374`, `376-402` |
| `TestClusterOneWriteFromThirdMember` | No bench-specific variables. | `spotlight/etcd/cluster_quorum_write_test.go:21-76` |

`DST_SEED` and `DST_DOSE` above belong to the etcd cluster driver's own simulation and fault
schedule; they are not `DSTSEED` and not the runner's `DSTDOSE`. The cluster driver builds
`core.NewSimulation(seed, ...)` directly (`spotlight/etcd/cluster_test.go:228-236`) and
installs an I/O delay fault itself (`spotlight/etcd/cluster_test.go:267-282`).

### 2.4 Adjacent variables

`GOEXPERIMENT` is read only by the export metadata stamp (`export/types.go:63`); it is
recorded in an artifact's metadata and does not change a run. The runtime overlay's
self-checks also use `DSTFAULT_GO`, `DSTFAULT_IO`, `DSTFAULT_SKEW`, `CHECK_GOMAX`,
`CHECK_LOCK`, `CHECK_REACH` and `DSTSCHED_FIFO` (`runtime_overlay/check/*.go`); those are
checks of the overlay, not knobs of a bench.

## 3. Fault profiles, planes and sites

The profile vocabulary is `faults.Profile`, and the list an error prints is
`faults.Profiles` (`faults/profile.go:44-210`). A fault has nine primitives (`faults/faults.go:11-34`):
`delay` (adds or scales latency), `drop` (loses the event), `fail` (completes it with an
error), `duplicate`, `reorder`, `stall`, `skew` (offsets a clock forward), `collapse` (makes
independent jitter sources identical) and `overload` (turns a capacity limit into refusals).

Rates are permille of eligible events: `20` is 2 %, `1000` is every event. `scale` is a
permille magnitude: `800` is 0.8x, `1500` is 1.5x. `offset`, `jitter`, `start` and `end` are
milliseconds. A window is half-open `[start,end)`; a missing end, or `end=0`, is open-ended.

### 3.1 Named profiles

| Profile | What it declares | Source |
|---|---|---|
| `quiet` | Nothing. | `faults/profile.go:94-95` |
| `degraded` | `transport.write/drop` rate 20; `transport.write/delay` rate 1000 offset 5 ms; `machine.timer/delay` rate 1000 scale 800 (every deadline 20 % early); `machine.clock/delay` rate 1000 scale 1500 on `[2000,4000)` (a 1.5x clock speed-up). | `faults/profile.go:96-105` |
| `adversarial` | Everything `degraded` declares, plus `transport.write/drop` rate 1000 on `[1000,3000)`; `machine.sched/drop` key `runq` rate 5 on `[3000,5000)`; `machine.rand/collapse` rate 1000 on `[1000,3000)`; `machine.sched/drop` key `sem` rate 50 on `[1000,3000)`. | `faults/profile.go:156-167` |
| `slowdisk` | `machine.io/delay` key `fsync` rate 1000 offset 200 ms on `[500,2500)`. | `faults/profile.go:114-117` |
| `stalleddisk` | `machine.io/delay` key `fsync` rate 1000 offset 800 ms on `[500,20000)`. | `faults/profile.go:110-113` |
| `repeater` | `transport.write/duplicate` rate 300 on `[5000,15000)`. | `faults/profile.go:106-109` |
| `latepartition` | `transport.write/drop` rate 1000 on `[0,4000)`, anchored at drive. | `faults/profile.go:137-140` |
| `lateloss` | `transport.write/drop` rate 20 anchored at drive; `machine.timer/delay` rate 1000 scale 800 from 5000 ms, open-ended. | `faults/profile.go:132-136` |
| `slowlink` | `transport.write/delay` rate 200 offset 500 ms on `[1000,4000)`. | `faults/profile.go:118-121` |
| `turbulent` | Everything `degraded` declares, plus `transport.write/drop` rate 1000 on `[1000,3000)`. | `faults/profile.go:122-127` |
| `loadedhost` | `machine.timer/delay` rate 1000 scale 5000 on `[3000,11000)`. | `faults/profile.go:128-131` |
| `partition` | `transport.write/drop` rate 1000 on `[5000,9000)`. | `faults/profile.go:141-144` |
| `hoststress` | `machine.timer/delay` rate 1000 scale 800; `machine.clock/delay` rate 1000 scale 1500 on `[2000,4000)`. | `faults/profile.go:145-150` |
| `earlyloss` | `transport.write/drop` rate 20; `machine.timer/delay` rate 1000 scale 800. | `faults/profile.go:151-155` |
| `herd` | `machine.clock/skew` rate 1000 offset 250 ms on `[1000,2000)`; `machine.rand/collapse` rate 1000 on `[1000,3000)`. | `faults/profile.go:168-172` |
| `flakydisk` | `machine.io/fail` key `read` rate 100 on `[1000,4000)`. | `faults/profile.go:173-176` |
| `peerdown` | `transport.write/drop` rate 1000 on `[500,1500)` anchored at drive; `transport.dial/fail` rate 1000 on `[0,3000)` anchored at drive. | `faults/profile.go:177-184` |
| `hiccup` | `transport.write/delay` rate 1000 jitter 40 ms on `[1000,4000)`. | `faults/profile.go:196-199` |
| `replayed-transfer` | `message.rpc/duplicate` rate 1000 repeat 2 key `timeout-now`; `message.rpc/delay` rate 1000 offset 100 ms key `timeout-now`. | `faults/profile.go:185-191` |
| `slow-transfer` | `message.rpc/delay` rate 1000 offset 400 ms key `timeout-now`. | `faults/profile.go:192-195` |

`faults.Profiles()` returns the names in this order: `quiet`, `degraded`, `adversarial`,
`slowdisk`, `stalleddisk`, `repeater`, `latepartition`, `lateloss`, `slowlink`,
`turbulent`, `loadedhost`, `partition`, `hoststress`, `earlyloss`, `herd`, `flakydisk`,
`peerdown`, `hiccup`, `replayed-transfer`, `slow-transfer` (`faults/profile.go:205-210`).

### 3.2 Parameterised profile forms

`faults.Profile` also accepts two forms that `faults.Profiles()` does not list, and the
alias `none` for `quiet` (`faults/profile.go:44-203`):

| Form | What it declares | Source |
|---|---|---|
| `stale-control:<dups>:<offset>[:<link>]` | `message.rpc/delay` rate 1000 offset `<offset>` key `timeout-now`. If `<dups> > 0`, also `message.rpc/duplicate` rate 1000 repeat `<dups>+1` key `timeout-now`; `<dups>=0` declares no duplicate, so it is a control with a fully armed schedule. If `<link> > 0`, also `transport.write/delay` rate 1000 offset `<link>` anchored at drive. All three fields must be non-negative integers. | `faults/profile.go:45-76` |
| `iodelay:<dose>:<start>:<end>` | `machine.io/delay` key `fsync` rate 1000 offset `<dose>` ms on `[start,end)`. `dose >= 0`, `start >= 0`, `end > start`. | `faults/profile.go:78-91` |

`faults.ProfileFromEnv` separately reads `DSTFAULTS` as a comma-separated list of profile
names (`faults/profile.go:212-234`). That is the fault package's own reader; the runner's
`DSTFAULTS` reader accepts one profile (optionally `@N`), as noted in section 2.1.

### 3.3 Planes and sites

A fault is a primitive at a site (`faults/faults.go:56-83`). The runner's record has counters
for the machine and transport planes only (`spotlight/runner/record.go:79-99`); when the
transport plane is installed, every non-machine declared fault, including a `message.rpc`
fault, is counted in the transport section by `coverageOf`
(`spotlight/runner/record.go:413-439`).

The site's prefix names its plane: `machine.` is the patched runtime, `transport.` is
`net/seam`, and `message.` is read by a bench itself.

| Site | What the plane honours, and who installs or reads it | Source |
|---|---|---|
| machine.clock | `delay` (scale), `skew` (forward offset); installed by the patched runtime with `-tags dstfault`. | `faults/faults.go:63-69`; `faults/machine/machine.go:47-86` |
| machine.timer | `delay` (scale), `drop`; patched runtime. | `faults/faults.go:66-67`; `faults/machine/machine.go:70-73` |
| machine.sched | `drop` with key `runq` (stranded) or `sem` (lost wakeup); patched runtime. | `faults/faults.go:68-69`; `faults/machine/machine.go:76-82` |
| machine.io | `delay`, `fail`; `overload` is refused. Registered as an I/O action by the patched runtime. | `faults/faults.go:70-71`; `faults/machine/io.go:97-127` |
| machine.rand | `collapse`; patched runtime. | `faults/faults.go:72-73`; `faults/machine/machine.go:74-75` |
| transport.write | `delay`, `drop`, `duplicate`; `net/seam`. | `faults/faults.go:77-78`; `net/seam/schedule.go:27-45`, `79-84` |
| transport.dial | `delay`, `drop`, `duplicate`, `fail`; `net/seam`. | `faults/faults.go:75-76`; `net/seam/schedule.go:27-45`, `79-84` |
| transport.accept | Validation accepts `delay`, `drop`, `duplicate`, but no accept view is installed; only write and dial are consulted. | `faults/faults.go:79-80`; `net/seam/schedule.go:27-45`, `79-81` |
| message.rpc | `delay`, `duplicate` keyed `timeout-now`; read by the raft bench's `messageTransport` (`TimeoutNow`). | `faults/faults.go:82`; `spotlight/raft/system.go:743-785` |

`machine.Owns` is the set `clock`, `timer`, `sched`, `io`, `rand`
(`faults/machine/machine.go:210-216`). The transport validator refuses a `fail` on
`transport.write` or `transport.accept`, and refuses `reorder` everywhere on the transport
(`net/seam/schedule.go:27-45`).

## 4. The record and the run line

### 4.1 The `BENCH` line

Every arm prints one line to the test log (`spotlight/runner/bench.go:701-719`). The fixed
prefix is:

```text
BENCH <bench>@seed<seed> arm=<arm> profile=<profile> checks=pass:<n> fail:<n> na:<n>
```

The rest is appended in this order:

```text
[ setup=failed detail="<error>"] [ <describe>] [ net=<on|absent> faults=<d>/<r>/<f> transport=<d>/<r>/<f> machine=<d>/<r>/<f> [unreached=<n> [<site>/<kind> ...]] [no_plane=<n> [...]]]
```

| Part | Meaning | Source |
|---|---|---|
| `<bench>@seed<seed>` | The label is the bench name and the run seed. | `spotlight/runner/bench.go:507` |
| `arm` | `quiet`, `quiet-again`, `armed`, `control` or `control-again`. A quiet run emits `quiet`; a determinism gate adds the `-again` arm; an armed run emits `armed` and its `control`. | `spotlight/runner/bench.go:236`, `250`, `264`, `269-271`, `290` |
| `profile` | The `DSTFAULTS` spelling, including an `@N` suffix when one was given. | `spotlight/runner/bench.go:178-201` |
| `checks` | The counts of `PASS`, `FAIL` and `NA` verdicts. `NA` is a recusal, not a pass. | `spotlight/runner/bench.go:704-706`, `754-766` |
| `setup=failed` | Present when `Build` returned an error; `detail` quotes it. | `spotlight/runner/bench.go:707-709` |
| `<describe>` | The bench's `Describe` string, when it has one. | `spotlight/runner/bench.go:710-712` |
| `net=` | Only printed when a schedule is non-nil. `on` when the transport plane is installed, `absent` otherwise. A quiet run prints no `net=` field at all. | `spotlight/runner/bench.go:713-718`, `746-751` |
| `faults=`, `transport=`, `machine=` | Declared/reached/fired counts, overall, for the transport plane and for the machine plane. | `spotlight/runner/record.go:444-451` |
| `unreached=` | Names of declared non-machine faults whose window was never observed open. | `spotlight/runner/record.go:413-451` |
| `no_plane=` | Declared faults whose plane was not installed in this run (for example a transport fault on a build without the net seam). | `spotlight/runner/record.go:419-451` |

The runner also prints adjacent evidence lines: `SEAMTRACE events=... hash=...`,
`SEAMNET hook_skips=...`, `FAULTSTATS profile=... armed=... reached=... fired=...`, and
`RUNBUDGET ... phase=...` when the wall budget fires (`spotlight/runner/runner.go:95-98`,
`198-222`).

### 4.2 Where `record.json` goes

When `DST_RECORD` is set, each arm writes a pretty-printed JSON object to:

```text
<DST_RECORD>/<bench>/<exp>/<stamp>-s<seed>/record.json
```

`<exp>` is the bench's `Exp`, or its profile when `Exp` is empty. `<stamp>` is the UTC start
time in `20060102T150405Z` format; a second run in the same second gets `-2`, `-3`, and so
on. `DST_RECORD` is a root: the runner always appends `<bench>/<exp>/...`
(`spotlight/runner/record.go:148-193`, `251-284`; `spotlight/runner/bench.go:848-853`).
Consequently, `-record out/workerpool` writes to `out/workerpool/workerpool/<exp>/...`: pass the
root (`-record out`) to get `out/workerpool/<exp>/...`.

### 4.3 Top-level `record.json` fields

The field list is `Record` in `spotlight/runner/record.go:31-77`. "Omitted" means the JSON tag
has `omitempty` and the value was empty.

| Field | JSON type | Meaning | Source |
|---|---|---|---|
| `bench` | string | Bench name. | `spotlight/runner/record.go:35` |
| `seed` | number | Run seed. | `spotlight/runner/record.go:36` |
| `schema_version` | number | Row schema; `1` on a normal run. It is absent on `refused`, `run-failed` and `budget-aborted` rows because those constructors do not set it. | `spotlight/runner/record.go:37`; `spotlight/runner/bench.go:861-863`; `spotlight/runner/record.go:296-312`, `337-353`, `376-398` |
| `exp` | string | Experiment or cell name: the bench's `Exp`, or its profile when `Exp` is empty. | `spotlight/runner/record.go:38`; `spotlight/runner/bench.go:848-853` |
| `arm` | string | `quiet`, `quiet-again`, `armed`, `control`, `control-again`. | `spotlight/runner/record.go:39` |
| `profile` | string | The `DSTFAULTS` spelling. | `spotlight/runner/record.go:40` |
| `outcome` | string | `ran`, `setup-failed`, `run-failed`, `refused`, `wedged` or `budget-aborted`. | `spotlight/runner/record.go:41` |
| `phase` | string | The lifecycle step reached: `install`, `build`, `drive`, `checks`, `stop`, `settle` or `teardown`. Set on a budget-aborted row. | `spotlight/runner/record.go:42`; `spotlight/runner/runner.go:50-65`, `spotlight/runner/runner.go:85`; `spotlight/runner/bench.go:552-636` |
| `failure` | string | The error that ended the run, when one did. | `spotlight/runner/record.go:43` |
| `commit` | string | `git rev-parse --short HEAD` at run time, or empty when git cannot answer. | `spotlight/runner/record.go:44`, `spotlight/runner/record.go:219-226` |
| `toolchain` | string | `runtime.Version()`. | `spotlight/runner/record.go:45`, `spotlight/runner/record.go:210` |
| `tags` | string | `DST_RECORD_TAGS`. | `spotlight/runner/record.go:46`, `spotlight/runner/record.go:211` |
| `overlay` | string | First 12 hex characters of the overlay file's SHA-256; `none` when no path, `unreadable` when it cannot be read. | `spotlight/runner/record.go:47`, `spotlight/runner/record.go:228-240` |
| `at` | string | RFC3339 UTC timestamp of the run. | `spotlight/runner/record.go:48`, `spotlight/runner/record.go:242-249` |
| `world` | object | The world the bench's `World(seed)` hook returns. | `spotlight/runner/record.go:50`; `spotlight/runner/bench.go:877-886` |
| `describe` | string | The bench's `Describe` string. | `spotlight/runner/record.go:51` |
| `horizon_ms` | number | The virtual length the bench declared in `Bench.Horizon`; omitted when zero. | `spotlight/runner/record.go:54`; `spotlight/runner/bench.go:874` |
| `pinned` | array of strings | Names of the pins applied to this run, in world order. Values are not included. | `spotlight/runner/record.go:55`; `spotlight/runner/pins.go:128-140` |
| `details` | object | The bench's own `Details` payload. | `spotlight/runner/record.go:56` |
| `deadlines` | object of numbers | The bench's deadline values, in milliseconds. | `spotlight/runner/record.go:57` |
| `regime` | object | The regime verdict: samples, window, per-metric movement, `metastable`, `recovery_ms`, tolerance and policy. | `spotlight/runner/record.go:58`; `spotlight/runner/regime.go:94-114` |
| `series` | array of objects | One entry per sampled measure: `name`, `unit`, `points` (`at_ms`, `v`), and `folded` when points were capped. | `spotlight/runner/record.go:59`; `spotlight/runner/measure.go:5-24` |
| `phases` | array of objects | Named intervals: the armed fault windows and any the bench declared, as `name`, `start_ms`, `end_ms`. | `spotlight/runner/record.go:60`; `spotlight/runner/phase.go:10-16` |
| `wedge` | string | Why the world did not quiesce when the checks had already completed. | `spotlight/runner/record.go:61`; `spotlight/runner/bench.go:646-665` |
| `faults` | object | The fault account; see section 4.4. | `spotlight/runner/record.go:63`, `spotlight/runner/record.go:79-99` |
| `checks` | array of objects | One `name`, `state` (`PASS`, `FAIL`, `NA`) and optional `detail` per invariant. | `spotlight/runner/record.go:65`, `spotlight/runner/record.go:101-106` |
| `envelope` | string | The bench's declared identity for the run. | `spotlight/runner/record.go:67` |
| `fingerprint` | string | 16 hex characters over the check names and states, plus the envelope when non-empty. | `spotlight/runner/record.go:68`; `spotlight/runner/bench.go:897-906` |
| `fingerprint_control` | string | The control arm's fingerprint, set on the armed row. | `spotlight/runner/record.go:69`; `spotlight/runner/bench.go:276` |
| `wall_ms` | number | Wall-clock duration of the run. | `spotlight/runner/record.go:71` |
| `wall_ms_unread` | string | Why the wall time could not be read; set on failure and abort rows written where the clock is virtual. | `spotlight/runner/record.go:72`; `spotlight/runner/record.go:311` |
| `network` | object | The transport account: `links`, `series`, `bypasses`, `folded`. | `spotlight/runner/record.go:74`, `spotlight/runner/record.go:114-125` |
| `run_dir` | not serialized | The run's directory is carried in memory (`json:"-"`) and is not part of the JSON. | `spotlight/runner/record.go:76` |

### 4.4 The `faults` object

| Field | JSON type | Meaning | Source |
|---|---|---|---|
| `declared` | number | Declared faults across both planes. | `spotlight/runner/record.go:80` |
| `reached` | number | Faults whose window was observed open at least once. | `spotlight/runner/record.go:81` |
| `fired` | number | Decisions the faults took. | `spotlight/runner/record.go:82` |
| `decisions` | number | Fault decisions the schedule answered; omitted when zero. | `spotlight/runner/record.go:83` |
| `transport` | object | `declared`, `reached`, `fired` for the transport plane. | `spotlight/runner/record.go:84`, `spotlight/runner/record.go:94-99` |
| `machine` | object | The same three counters for the machine plane, plus `file_io` when the bench declared a file cost. | `spotlight/runner/record.go:85`, `spotlight/runner/record.go:108-112` |
| `armed` | array of strings | `faults.Describe` strings for what was armed: site/kind, key, rate, scale, offset, jitter, count, repeat, draw, anchor and window where present. | `spotlight/runner/record.go:86`; `faults/faults.go:262-303` |
| `no_plane` | array of strings | Declared faults whose plane was never installed. | `spotlight/runner/record.go:89` |
| `unreached` | array of strings | Declared faults the owning plane never reached. | `spotlight/runner/record.go:90` |
| `unread` | string | Why the counters could not be read; set on refusal, run failure and budget abort. | `spotlight/runner/record.go:91`; `spotlight/runner/record.go:305`, `spotlight/runner/record.go:347`, `spotlight/runner/record.go:390-393` |

### 4.5 Record shape notes

`series` points are `{"at_ms": <number>, "v": <number>}`, with one `Series` per measure name,
sorted by name (`spotlight/runner/measure.go:5-24`, `26-40`). A measure absent from one
sample is a gap, not a zero.

`phases` includes a `fault/<site>/<kind>` entry for every armed fault with a window, plus a
single `fault` entry for the schedule's resolved episode, plus whatever the bench declares
(`spotlight/runner/phase.go:18-40`).

`checks` is the only input to the fingerprint besides `envelope`; `details`, `series`,
`wall_ms` and the fault counters are measurements and are not hashed
(`spotlight/runner/bench.go:897-906`).
