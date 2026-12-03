# etcd: the quota is a latch

**System:** etcd 3.7.2, one embedded member on bbolt files, real clientv3 over the seam.

**Cells:** [`EXPERIMENTS.md` §2](https://github.com/lawRathod/GoDES/blob/main/EXPERIMENTS.md).

## Mechanism

etcd enforces its space quota on the **allocated backend file**, not on the live data. Every write
leaves a version behind; compaction frees pages inside the file, but bbolt grows in chunks and
only defragmentation shrinks the file. A workload whose every request succeeds can therefore fill
the quota while the live data stays tiny.

When the quota is crossed, the member raises `NOSPACE`. That alarm is a second gate: even after a
defragmentation below the quota, writes stay refused until someone disarms. Recovery is ordered:

```text
delete (if new keys) -> compact -> defrag -> disarm
```

A correct repair is not the end. A client that releases the writes it queued during the refusal
re-crosses the quota as soon as the repair frees space. With automated repair and a retrying
client, a short burst can leave the member cycling at a load it otherwise serves.

## One cell

```sh
GODES_EXPERIMENT=churn ./scripts/bench.sh etcd -seed 1 \
  -pinfile spotlight/etcd/pins/thesis-churn-g.pins \
  -pin quota_bytes=2097152 -pin every_ms=2 \
  -record out/thesis/etcd/tlatch-q2097152 -- -run '^TestChurn$' -timeout 15m
```

Run one cell with `go tool godes bench etcd`; the commands below are the thesis cells. See
[Experiments](../experiments.md).

## Measured

| quantity | thesis | measured |
|---|---|---|
| t_latch at 64 KiB, 500 writes/s | 99 writes, 201 ms | 99, 201 ms |
| t_latch at 2 MiB, 500 writes/s | 5 447 writes, 10 902 ms | 5 439, 10 901 ms |
| t_latch under exponential gaps, 512 KiB | 2 601 ms | 2 601 / 2 602 / 2 601 ms |
| repair window / re-latch at 2 MiB | 375 ms, 375–379 over 3 seeds | 375 ms |
| C1 cycle at 9 writes/s with burst | 96 repairs, alarm up | 96 repairs, alarm 100 % of last 300 s |

The gauges disagree exactly when it matters: after compaction the allocated file can still read
~102 % of quota while the in-use gauge reads ~30 %, and writes are still refused.
