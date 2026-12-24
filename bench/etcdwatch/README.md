# etcdwatch bench

A reproduction of [etcd issue #20221](https://github.com/etcd-io/etcd/issues/20221)
("Watch on future revision might receive old events or notifications, happens when
client connects to multiple members") on etcd **v3.6.1**, with the same world,
workload and checks run against the fixed **v3.6.2** control.

The bench has two modules:

| Module | etcd version | Registered name |
|---|---|---|
| `bench/etcdwatch` | v3.6.1 | `etcdwatch` |
| `bench/etcdwatch/fixed` | v3.6.2 (`replace` of the parent) | `etcdwatch-fixed` |

All of the world, workload and checks live in this package; `fixed` only imports
`etcdwatch.Bench("etcdwatch-fixed")`. `client/pkg` is the upstream v3.6.1/v3.6.2
module with the same keepalive-over-seam patch as `bench/etcd`, copied into each
module's `third_party/etcd/client/pkg`.

## World

Three embedded etcd members (`etcd-0`, `etcd-1`, `etcd-2`) run in-process on
separate GoDES nodes with mounted simulated disks, configured with
`SnapshotCount=10`, `SnapshotCatchUpEntries=10` and a 10 ms
`WatchProgressNotifyInterval` (the server clamps it to 100 ms). Leadership is
moved to `etcd-0` so `etcd-2` is a follower. A fourth node, `client`, holds the
`clientv3` clients. `lifecycle.SetupComplete` runs once the cluster is healthy.

Eight watchers follow `/registry/pods/`: six on single-member clients (two per
member) and two on clients with all three endpoints. Each session mirrors etcd
robustness's `WatchDefault` traffic: get the current revision, open a watch at
`current + rand(50..100)` with `WithPrefix`, `WithProgressNotify` and
`WithPrevKV`, request progress every ~100 ms, then reopen after 500 ms. Eight
writer clients (six single-member, two cluster) put at 1000 QPS under the same
prefix.

## Properties

The Antithesis SDK assertions are the bench's watch checks, reported as
`property: <id>` checks:

- **resumable**: an event's `ModRevision` is at least the requested start revision.
- **bookmarkable**: a progress notification is at least the requested start revision minus one
  and at least the last event revision; progress revisions never decrease; and no
  event arrives at or below a progress revision already received.
- **ordered**: event revisions never decrease within a watch.
- **unique**: no `(revision, key)` repeats within a watch.
- **sometimes**: a watch response came from a different member than the previous
  response on the same watch (judged across seeds).
- **reachable**: a reopened watch receives a response (judged across seeds).

Every assertion's details include the response's `member_id` and member name,
plus the watch, session, start, event and progress revisions.

## Faults

The trigger is selected from the command line with `ETCDWATCH_FAULTS`
(declared in `Bench.Env`, so it is recorded and restored by replay):

| Value | Node-targeted schedule |
|---|---|
| `quiet` (default) | no faults |
| `handoff` | bi-directional `transport.write` drops between follower `etcd-2` and both peers from the `arm` anchor for 575 ms, plus `transport.conn` resets of the client→member links while the follower lags |
| `blackhole` | only the directed peer blackhole |
| `resets` | only the client→member connection resets |
| `pause` | a `pause` of `etcd-2` for the same window |

Values may be comma-separated. `handoff` makes the multi-endpoint watchers
fail over to the lagging follower before a snapshot heals it, exercising both
Fix A (PR #20229, `progressIfSync` in v3.6.1) and Fix B (PR #20281,
`syncWatchers` after `Restore`). `ETCD_VERIFY` is never set, so v3.6.2's
server-side verification cannot panic the control.

## Running

```sh
# quiet v3.6.1 and v3.6.2
go tool godes bench etcdwatch -seed 1
go tool godes bench etcdwatch-fixed -seed 1

# deterministic across processes
go tool godes bench determinism etcdwatch -n 3 -seeds 1,2

# handled handoff arm, one seed
ETCDWATCH_FAULTS=handoff go tool godes bench etcdwatch -seed 1
ETCDWATCH_FAULTS=handoff go tool godes bench etcdwatch-fixed -seed 1

# handoff arm, seeds 1-10, with cross-seed property tables
go tool godes sweep -spec bench/etcdwatch/experiments/handoff.json
```

The handoff arm on v3.6.1 is a finding cell: a false `Always` fails the seed
with the exact member, revision and watch in the details, while the v3.6.2
control should pass.
