# etcd bench

A real embedded etcd member — its own raft, its own bbolt store — driven by the real `clientv3`
over the simulated network, inside a `synctest` bubble. The member's data directory is a per-node
**simulated disk**: the WAL, fsync, torn writes and crash roll-back are modelled, not a host
filesystem. Start with `doc.go` for what had to be true for that to work.

```sh
go tool godes bench etcd -seed 1
go tool godes bench etcd -pinfile bench/etcd/pins/thesis-duty.pins -pin rate=180
```

## What is what

| File | Role |
|---|---|
| `config.go` | The world a seed draws, and the knobs a pin can force. |
| `system.go` | The member, the client and the run's `Build`/`Drive`/`Stop`. |
| `observation.go`, `checks.go` | The run's numbers and its invariants. |
| `bench_test.go` | `TestBench`: the one experiment any drawn world goes through. |
| `doc.go` | Why it can run in a bubble, and what a finding here is worth. |
| `third_party/etcd/client/pkg` | Upstream `client/pkg` v3.7.2 with the one-hunk transport patch. |
| `patch/` | The diff used to regenerate the vendored module. |

Experiment drivers are tests selected by `GODES_EXPERIMENT`: `churn`, `cluster`, `disk`, `lease`,
`lifecycle`, `metrics`, `peerdown`, `quota`, `recovery-bench`, `metastable-bench`,
`metastable-cluster`, `crash-bootstrap`. The metastable cluster, partition, scheduled node, crash
and fsync-window proofs are their own tests; the Makefile targets are the supported way to run the
heavy ones.

`cmd/` holds drivers that talk to a **real** member outside the bubble (`recoverystorm`,
`storyclient`, `quotaops`). They are not part of a bench run.

## pins/

A pin file is a named world: one `knob=value` per line, `#` comments. The current worlds are
`metastable-showcase.pins`, `metastable-t1-2mib.pins`, `metastable-t1-16mib.pins`,
`metastable-l13.pins`, `thesis-churn-g.pins`, `thesis-lifecycle-l-2mib.pins`, `thesis-duty.pins` and
`thesis-c3.pins`. A cell supplies only its own axis and the pin file supplies the rest.

```sh
go tool godes bench etcd -pinfile bench/etcd/pins/metastable-showcase.pins -pin burst_writes=500
```

`-pin` beats `-pinfile`; a later pin for the same knob wins. Auto-compaction stays an environment
knob (`DST_AUTOCOMPACT`) because the specs measured it that way. The `DST_*` world knobs a spec or
the shell sets are captured in the record and restored by replay.

## experiments/

| Spec | What it runs |
|---|---|
| `showcase/metastable-pair.json` | Armed 1,500-write burst and no-burst control, seed 1 |
| `showcase/metastable-threshold.json` | Burst 0, 250, 500, 1,000 and 1,500 × seeds 1–3 |
| `metastable/t1-2mib.json` | The 2 MiB T1 ladder, six cells × seeds 1–20 |
| `metastable/t1-16mib.json` | The 16 MiB T1 ladder, sixteen cells × seeds 1–20 |
| `recovery/storm.json` | Sync, backoff and jitter retry disciplines |

```sh
go tool godes sweep -spec bench/etcd/experiments/showcase/metastable-pair.json
go tool godes view out/showcase/etcd-metastable
```

The showcase pair takes about 3.5 minutes of wall time. The armed cell fails
`state_outlasts_the_trigger` by design; the control passes. The exact numbers and the unverified
`member/` fsync observation are on the [etcd page](../../docs/examples/etcd.md).

## What a finding is worth

The disk is simulated and `crash.host` follows POSIX strictly, so it is harsher than a journaled
Linux filesystem. A crash result is a statement about that model, not automatically about ext4, XFS
or btrfs. The network is simulated. A quota or metastable result is a property of the declared
world.
