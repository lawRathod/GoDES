# etcd bench

A real embedded etcd node — its own raft, its own bbolt store on a real directory — driven by the real
clientv3 over the simulated network, inside a synctest bubble. Start with doc.go for what had to be true for
that to work; run it with `go tool godes bench etcd`.

## What is what

Brings the world up (this is what a reader needs to run the bench at all):

| file | |
|---|---|
| `config.go` | the world a seed draws, and the knobs a pin can force |
| `system.go` | the node, the client, the run's record — Build/Drive/Stop |
| `observation.go`, `checks.go` | the run's numbers and its invariants |
| `bench_test.go` | `TestBench`: the one experiment any drawn world goes through |
| `doc.go` | why it can run in a bubble, and what a finding here is worth |
| `third_party/etcd/client/pkg` | upstream `client/pkg` v3.7.2 with the one-hunk transport patch; this is the module the bench builds against |
| `patch/` | the diff and applier used to regenerate the vendored module |

Experiments — one arm each, in this package because they are methods on `*System` and Go keeps a package in one
directory. Move them out only by giving them their own package (and exporting the state they share):

`arrival churn cluster disk lease lifecycle metrics peerdown quota recovery` (+ `metastable_bench`,
`metastable_cluster_bench`), with the worlds they run in `experiments.go` and the recovery driver in `storm/`.

## pins/

A pin file is a named world: one `knob=value` per line, `#` comments. The thesis worlds are
`thesis-churn-g.pins`, `thesis-lifecycle-l-2mib.pins`, `thesis-duty.pins` and `thesis-c3.pins`;
`metastable-l13.pins` is the world C1 cycle. The mapping is `../THESIS.md`. A cell supplies only its own axis and the
pin file supplies the rest, so the world an experiment ran in is a file a reader can open rather than a string
in a shell script.

```
go tool godes bench etcd -pinfile spotlight/etcd/pins/metastable-t1-2mib.pins -pin rate=36
```

`-pin` beats `-pinfile` (see `spotlight/runner/pins.go` for the precedence and the refusals). Auto-compaction
stays an environment knob (`DST_AUTOCOMPACT`) because it was measured that way.

## experiments/

Scratch space: the shell drivers that sweep a pin file (`metastable/`, `recovery/`). Nothing here is needed to
bring the node up.

## Not here

The writeup is [`docs/case-studies/etcd.md`](../../docs/case-studies/etcd.md) (as for raft). `cmd/` holds the drivers that talk to a REAL member —
`recoverystorm`, `storyclient`, `quotaops` — run by the k8s scripts under `k8s/systems/etcd/`;
they are not part of the bubble.
