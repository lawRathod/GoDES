---
description: "The workerpool example bench: run it, read record.json, replay a seed, arm the degraded fault profile and read faults declared/reached/fired, and sweep seeds."
---

# Example bench: workerpool

`examples/workerpool` is the smallest complete bench. It hosts a bounded worker pool: a queue of
fixed capacity, a number of workers, a per-job retry budget, and a workload where every few jobs
fail their first attempt. There are no sockets and no external modules, so the whole run takes a
second once built.

This page runs it, reads the record, arms a fault, and sweeps seeds. To write a bench like it for
your own code, see [Run your Go service](../get-started/bench.md). Setup is on
[Install and check](../get-started/install.md).

## Run it

```sh
go tool godes bench ./examples/workerpool -seed 1 -record out
```

```text
BENCH workerpool@seed1 arm=quiet profile=quiet checks=pass:4 fail:0 na:1 workers=1 jobs=32 queue=1 service_ms=1 retries=0 fail_every=3 arrival=every=2ms
BENCH workerpool@seed1 arm=quiet-again profile=quiet checks=pass:4 fail:0 na:1 workers=1 jobs=32 queue=1 service_ms=1 retries=0 fail_every=3 arrival=every=2ms
```

Seed 1 drew one worker, a queue of 1, no retries, and a job every 2 ms; every third job fails once
and, with no retries, ends failed. The four checks are `every_job_settled`,
`single_terminal_outcome`, `attempts_within_budget` and `queue_drained`. The `NA` is the
runner's own `fault_delivered_the_dose`, which has nothing to judge until a fault is armed.

## Read the record

`-record out` wrote two records under `out/workerpool/quiet/`, one per arm. The one ending `-s1` is
`quiet`:

```sh
f=$(find out -path '*-s1/record.json')
jq -r 'keys|join(" ")' $f
```

```text
arm at bench checks commit deadlines describe details envelope exp faults fingerprint outcome overlay profile regime schema_version seed series tags toolchain wall_ms world
```

```sh
jq -r '"world: \(.world|to_entries|map("\(.key)=\(.value)")|join(" "))",
"checks: \([.checks[].state]|join(","))",
"faults: \(.faults.declared)/\(.faults.reached)/\(.faults.fired)",
"details: offered=\(.details.offered) succeeded=\(.details.succeeded) failed=\(.details.failed) virtual_ms=\(.details.virtual_ms)"' $f
jq -c '.series[]|{name,unit,points:(.points|length),last:.points[-1]}' $f
```

```text
world: Workers=1 Jobs=32 QueueCap=1 ServiceMs=1 Retries=0 FailEvery=3 ArrivalEveryMs=2
checks: PASS,PASS,PASS,PASS,NA
faults: 0/0/0
details: offered=32 succeeded=21 failed=11 virtual_ms=66
{"name":"queue_depth","unit":"count","points":64,"last":{"at_ms":64,"v":0}}
```

`world` is what the seed drew, taken from the seed alone. `details` is the bench's own measurement.
`series` holds the plot-shaped numbers; here one series, queue depth in `count`, sampled at
the points where the run already changes it. The fingerprint (`b7ce3709ecb926df`) digests the check
verdicts and the envelope. The envelope lists each job's attempts and outcome, and leaves out
the clock and completion order, which the pool does not promise.

## Replay

The same command into a second root gives the same fingerprint:

```text
quiet	1	b7ce3709ecb926df	5
quiet	1	b7ce3709ecb926df	4
```

The last column is `wall_ms`, which is real time and not part of the identity.

## Arm a fault

```sh
go tool godes bench ./examples/workerpool -seed 1 -faults degraded -record out/f
```

```text
FAULTSTATS profile=declared armed=2 reached=1 fired=67
BENCH workerpool@seed1 arm=armed profile=degraded checks=pass:5 ... net=absent faults=2/1/67 transport=0/0/0 machine=2/1/67 no_plane=2 [transport.write/drop transport.write/delay]
BENCH workerpool@seed1 arm=control profile=degraded checks=pass:4 fail:0 na:1 ...
BENCH workerpool@seed1 arm=control-again profile=degraded checks=pass:4 fail:0 na:1 ...
```

(Trimmed: the world description is repeated on every line.) A faulted cell runs three arms: `armed`
with the faults, `control` with the same seed and none, and `control-again` to check the control
replays.

`faults=2/1/67` is declared, reached, fired. The `degraded` profile declares four faults, but this
bench has no network, so the two `transport.write` faults have no plane and are listed in
`no_plane=2` instead of being dropped silently. Of the two machine faults, one reached its site and
fired 67 times: it scales timer deadlines to 80%, so the pool's sleeps end early. The other, a clock
leap in `[2000,4000) ms`, never opens because the run ends first.

```sh
jq -r '[.arm,.details.virtual_ms,.fingerprint]|@tsv' $(find out/f -name record.json) | sort
```

```text
armed	52	67ce32c996b87c67
control	65	b7ce3709ecb926df
control-again	66	b7ce3709ecb926df
```

The armed run finishes in 52 virtual ms instead of 65, and its fingerprint differs from the control's
because the dose check changed from `NA` to `PASS`. All five checks still pass, so a fired fault is
not automatically a failure. The control and control-again fingerprints agree even though
`virtual_ms` differs by one poll tick (65 and 66); that is why duration is a detail and not part of
the envelope.

## Sweep seeds

```sh
for s in 1 2 3; do go tool godes bench ./examples/workerpool -seed $s 2>&1 | grep 'BENCH workerpool@.*arm=quiet '; done
```

```text
BENCH workerpool@seed1 arm=quiet profile=quiet checks=pass:4 fail:0 na:1 workers=1 jobs=32 queue=1 service_ms=1 retries=0 fail_every=3 arrival=every=2ms
BENCH workerpool@seed2 arm=quiet profile=quiet checks=pass:4 fail:0 na:1 workers=2 jobs=16 queue=8 service_ms=3 retries=1 fail_every=3 arrival=every=2ms
BENCH workerpool@seed3 arm=quiet profile=quiet checks=pass:4 fail:0 na:1 workers=4 jobs=16 queue=1 service_ms=6 retries=1 fail_every=4 arrival=every=1ms
```

(The grep keeps the `BENCH` line of each quiet arm and drops the log prefix.) Each seed draws a
different world: workers, jobs, queue capacity, service time, retry budget and arrival spacing all
move. The same seed always draws the same world. Pin one knob and keep the rest of the draw with
`-pin`; `-pins` lists what a bench lets you pin.

## Where to go next

- [Run your Go service](../get-started/bench.md): put a bench like this in your own module.
- [How GoDES works](../learn/how-it-works.md): what the arms, planes and fingerprint mean.
- [CLI and environment](../reference/cli.md): every flag and variable used above.
- [Limits](../learn/limits.md): what a run does not claim.
