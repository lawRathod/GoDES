---
description: "The etcd example bench: a real embedded etcd member under a space quota. Command, measured time and memory, how to read the record, and one verified variation."
---

# Example: the etcd bench

The etcd bench hosts an embedded etcd **v3.7.2** member — its own raft, its own bbolt **v1.5.0**
store in a real temporary directory — and a real `clientv3` whose transport crosses the GoDES
network seam. The member and client run in one process inside a `synctest` bubble, so the clock and
network are virtual while the bbolt file, WAL and fsyncs are real.

**What you will learn from this page**

- how a real system and its client are hosted in one bench;
- how a cell is pinned with `-pin`, and what each pin changes;
- how to read the checks and the record a run writes;
- how to compare a run with a variation of the same cell.

## Before you run

Go **1.27.3** and the generated runtime overlay are required; a stock clone has neither. Run `go tool godes overlay gen` once and check it with `go tool godes overlay verify`; the full setup is in [Install and check](../get-started/install.md).

On this host (16 vCPUs, 9.7 GiB RAM) the cold first run took **2:55.26**, almost all of it compiling
etcd. With the build cache warm the same command took **5.86 s**, and the test itself **1.93 s**.
Peak RSS was **399,676 KB**. Reserve 1 GB, and run one etcd cell at a time so the memory and timing
numbers mean something.

The quota cell is an experiment driver: it skips unless `GODES_EXPERIMENT=quota` is set. The command below sets it.

## Run the quota cell

The cell fills a 512 KiB member with 4 KiB values until a write is refused, then walks a fixed
episode — delete everything and compact, disarm the alarm, defrag — probing a write after each step.
`order` decides which remedy comes first. At 512 KiB the run shows both gates: a file over quota
while live data is under it, and an alarm that outlives a defrag.

```sh
GODES_EXPERIMENT=quota /usr/bin/time -v go tool godes bench etcd \
  -pin order=disarm-first -pin quota_bytes=524288 -pin value_bytes=4096 \
  -record out/etcd-quota -- -run '^TestQuota$' -timeout 15m
```

Trimmed of etcd's own log lines and the passing checks:

```text
BENCH etcd@seed1 arm=quiet profile=quiet checks=pass:3 fail:1 na:1
CHECK etcd@seed1 one_remedy_recovers_the_member FAIL 4 write after that disarm was still refused ("etcdserver: mvcc: database space exceeded") with db_size=540672 db_in_use=479232 alarms=NOSPACE
Elapsed (wall clock) time (h:mm:ss or m:ss): 0:05.86
Maximum resident set size (kbytes): 399676
```

The command exits non-zero: a `FAIL` here is the measurement, not a broken harness. `na:1` is the fault-dose check, which recuses because no fault is armed; recusal is not a pass ([Limits](../learn/limits.md)).

## Read the record

`-record out/etcd-quota` writes a timestamped directory below `out/etcd-quota/etcd/quota-disarm-first/`. Use `find` rather than guessing the stamp:

```sh
f=$(find out/etcd-quota -name record.json)
jq -r '.checks | map("\(.state) \(.name)") | join("; ")' "$f"
```

```text
FAIL one_remedy_recovers_the_member; PASS both_remedies_in_either_order_recover_the_member; PASS reads_available_while_writes_are_refused; PASS refused_write_is_not_kept; NA fault_delivered_the_dose
```

`one_remedy_recovers_the_member` is the failure this cell was built to expose: disarm alone leaves
the member refusing writes. `both_remedies_in_either_order_recover_the_member` passes after defrag
and a second disarm. The read path stayed up, and the refused write was not kept.

`details.steps` is the episode, one row per probe. `db_size` is the allocated bbolt file, `db_in_use` the live pages, and `layer` the bench's attribution of a refusal:

```sh
jq -r '.details.steps[] | [.step,.ok,.db_size,.db_in_use,.alarms,.layer]|@tsv' "$f"
```

```text
fill	false	528384	0	NOSPACE	refused over quota
1 after the refusal	false	528384	512000	NOSPACE	refused over quota
2 delete everything + compact	true	540672	503808	NOSPACE	
2 after delete+compact	false	540672	503808	NOSPACE	refused over quota
3 disarm (file still over quota)	true	540672	479232	none	
4 write after that disarm	false	540672	479232	NOSPACE	refused over quota
5 defrag	true	24576	16384	NOSPACE	
6 write after defrag	false	24576	16384	NOSPACE	refused below quota
7 disarm again	true	24576	20480	none	
8 write after both	true	24576	20480	none	accepted
```

The summary fields that are easy to miss:

```sh
jq -c '{placed:.details.placed,payload_bytes:.details.payload_bytes,refused_present:.details.refused_present,refused_moved_raft:.details.refused_moved_raft}' "$f"
```

```text
{"placed":68,"payload_bytes":279072,"refused_present":false,"refused_moved_raft":true}
```

`refused_moved_raft=true` means the raft index advanced across the refused put; `refused_present=false`
means its key was not readable. Do not read the raft index alone as proof of a write. The series
(`[name, min, max]`, sizes in bytes, flags `0/1`) reaches `db_size` 540,672 and back to 24,576, and
`db_size` falls only at defrag.

## What this run shows

- etcd compares `quota_bytes` with the allocated bbolt file (`db_size`), not live data (`db_in_use`).
- 68 keys filled the file to 528,384 B; delete+compact left it at 540,672 B with 503,808 B live, and the next write was still refused with `NOSPACE`. Disarm freed a little more (479,232 B live) and the write after it was refused too.
- Delete+compact frees live pages but leaves the file at 540,672 B, so the alarm stays up.
- Disarm alone re-raises `NOSPACE` on the next write; defrag alone shrinks the file to 24,576 B but the alarm still refuses, and the working order is delete, compact, defrag, disarm.
- A quota below the empty member's floor cannot be recovered by this sequence.

## Vary it

The quota world reads three pins: `quota_bytes`, `value_bytes` and `order` (`disarm-first` or `defrag-first`). `-pin` beats `-pinfile`. Other tests in `spotlight/etcd` declare their own worlds with their own knobs; this page stays on the quota cell.

Lower the quota below the member's floor and the same sequence cannot recover it:

```sh
GODES_EXPERIMENT=quota /usr/bin/time -v go tool godes bench etcd \
  -pin order=disarm-first -pin quota_bytes=16384 -pin value_bytes=4096 \
  -record out/etcd-quota-16k -- -run '^TestQuota$' -timeout 15m
```

```text
BENCH etcd@seed1 arm=quiet profile=quiet checks=pass:1 fail:2 na:2
CHECK etcd@seed1 one_remedy_recovers_the_member FAIL 4 write after that disarm was still refused ("etcdserver: mvcc: database space exceeded") with db_size=28672 db_in_use=24576 alarms=NOSPACE
CHECK etcd@seed1 both_remedies_in_either_order_recover_the_member FAIL 8 write after both was refused ("etcdserver: mvcc: database space exceeded") even after both remedies
Elapsed (wall clock) time (h:mm:ss or m:ss): 0:11.96
Maximum resident set size (kbytes): 407028
```

The fill placed no key (`details.placed` is 0), the first refusal came at `db_size=28672`, and a
defrag bottomed out at 20,480 B — both above the 16,384 B quota. No order of disarm and defrag can
make the file fit. The checks flip from `pass:3 fail:1` to `pass:1 fail:2`; the read check becomes
`NA` because there was nothing to read. This is a quota to avoid, not a repair to try.

## Adapting this to your system

- **Build** starts the member in a temporary directory and returns a handle with a client. In your bench, this is the code that starts your service and returns the handle `Drive` and `Checks` use.
- **Drive** (`DriveQuota`) runs the fill and the remedy episode and records one row per probe. In your bench, this is the workload plus the trigger you want to observe.
- **Checks** (`QuotaChecks`) turn those observations into `PASS`, `FAIL` or `NA`. In your bench, these are the invariants you can state over the handle after `Drive`.
- **World/pins** (`quotaWorld`) holds the three knobs a seed draws and `-pin` overrides. In your bench, this is the struct that describes the world before anything starts.

[Write a bench](../get-started/bench.md) builds the same four pieces in a module of your own; [the bench standard](../learn/writing-benches.md) states the contract each one must meet.

## Gotchas

- **A finding cell exits 1.** `go tool godes bench` returns the test's status; the `one_remedy_recovers_the_member` `FAIL` is expected.
- **etcd logs at debug level.** This quota run wrote about 1,300 lines; redirect stdout to a file and search for `BENCH` rather than scrolling.
- **The record directory carries a timestamp.** Use `find ... -name record.json` in scripts instead of hard-coding the path.

For the vocabulary (world, arm, record, check) see [How GoDES works](../learn/how-it-works.md); the driver table and `DST_*` defaults are in [Reference](../reference/cli.md); what a run does not claim is in [Limits](../learn/limits.md).
