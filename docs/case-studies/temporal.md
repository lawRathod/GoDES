# Temporal: two states a short slowdown leaves behind

**System:** Temporal 1.32 with the Go SDK, one workflow per arrival, one activity per workflow,
one call to a downstream service whose latency grows with the number of in-flight requests.

**Cells:** [`EXPERIMENTS.md` §1](https://github.com/lawRathod/GoDES/blob/main/EXPERIMENTS.md).

## Mechanism

A worker slot is held by the code that is running, not by the attempt's status on the server. The
server can time an attempt out and schedule a retry, but it cannot stop the code. An activity that
ignores the cancelled context keeps its slot until its downstream call returns — and the result
is thrown away.

That gives two degraded states:

| state | condition | symptom |
|---|---|---|
| **timeout loop** | downstream latency at full occupancy `L(s)` is above the activity deadline `StC` | most attempts time out and are retried; completions fall to a few per cent |
| **congestion** | `L(s)` is below `StC`, but the rate a full worker can serve `s/L(s)` is below the arrival rate | completions stay near normal, the backlog and the queue wait grow |

The sustaining condition is one comparison:

```text
lambda + r  >=  s / h_sat
```

where `r` is the retry rate and `h_sat` is the slot hold at full occupancy (`L(s)` for a zombie
activity, `StC` for one that stops at the deadline).

## One cell

```sh
TEMPORAL_RUN_MS=195000 TEMPORAL_DRAIN_MS=5000 \
TEMPORAL_PINS="workload=downstream,every_ms=833,act_conc=16,stc_ms=10400,ds_c=14,ds_l0_ms=8000,ds_slow_at_ms=30000,ds_slow_ms=15000" \
  ./scripts/bench.sh temporal -seed 1 -record out/thesis/temporal/latch-z060 \
  -- -run '^TestBenchZombie$' -timeout 10m
```

## Measured

The latch map, nine seeds per load, base world (`s=16`, `c=14`, `L0=8 s`, `StC=10.4 s`,
trigger ×3 for 15 s):

| load | zombie | aware |
|---|---|---|
| 0.20 | 0/9 | 0/9 |
| 0.28 | 8/9 | 0/9 |
| 0.35 | 9/9 | 0/9 |
| 0.45 | 9/9 | 9/9 |
| 0.60 | 9/9 | 9/9 |

Controls at 0.60 and 0.70 were healthy in 195 s. Only capping the slots at the downstream's knee
removed both states; a longer deadline removes the timeout loop but not the congestion deficit.
The full tables are in [`EXPERIMENTS.md`](https://github.com/lawRathod/GoDES/blob/main/EXPERIMENTS.md) §1.
