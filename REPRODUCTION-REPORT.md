# Reproduction report — cell-level status

Generated from `THESIS.md` and `cmd/godes/repro_cells.json` on 2026-12-03. Only experiments with at least one runnable cell are listed; `etcd-cluster` and `godes-cost` are omitted. `Reported verdict` is the experiment-level result of the 2026-12-01 and 2026-12-03 campaigns on Linux x86-64 (release commit `c9c5245` for the 2026-12-03 runs). A cell is *reproduced* when the record shows the result the thesis reports, *reproduced, number differs; claim holds* when the result is the same but a printed number moved, and *not re-run in this campaign* when the thesis value comes from the original record under `out/thesis/`. A failing check is not a failed reproduction when the failure is the thesis's result (a cluster that stays stalled, a refusal that returns). `numbers` is per-cell and is `not assessed` where the thesis states no per-cell value. `findings` reports the record checks, not an inferred verdict.

`etcd-cluster` is cluster-only; its bounded-queue arm is `world-k-r93-queue3000-burst` (93 writes/s, 20 000-write burst, `-queue-cap 3000`, two runs).

| column | meaning |
|---|---|
| evidence | record path found in this repo, a group directory, or `—` |
| outcome | `ran` (with the seeds or repetitions run) or *not re-run in this campaign* |
| numbers | the result against the thesis or the original record; `not assessed` means neither gives a per-cell number |
| findings | check counts and failing check names from the record |

A cell marked *not re-run in this campaign* keeps the value of its original record; it is not a failure.


## temporal-loop

**Claim.** The timeout loop begins between load 0.25 and 0.28 and is certain at 0.33.

**Thesis.** Ignores cancellation: 0/9 at 0.20, 3/9 at 0.25, 8/9 at 0.28, 8/9 at 0.30, 9/9 at 0.33, 0.35, 0.45 and 0.60, and 12/12 at 0.70. Stops at deadline: 0/9 up to 0.35, 9/9 at 0.45, 0.60 and 0.70. Controls were healthy at the same loads. The 0.20, 0.33 and 0.70 entries are from the first campaign.

**Reported verdict.** matches (latch map, controls, and trigger-duration sweep). A run is judged by `system_drained` (stuck = FAIL); `all_runs_finished` and `no_execution_left_open` depend on the 5 s drain and are ignored.

| cell | seeds | evidence | outcome | numbers | findings |
|---|---:|---|---|---|---|
| `ctrl-base020` | 9 | `out/repro/temporal-loop/ctrl-base020/` | ran (9/9 seeds) | reproduced — stuck 0/9 (thesis 0/9) | all_runs_finished 4/9 |
| `ctrl-base025` | 9 | `out/repro/temporal-loop/ctrl-base025/` | ran (9/9 seeds) | reproduced — stuck 0/9 (thesis 0/9) | all_runs_finished 9/9, no_execution_left_open 4/9 |
| `ctrl-base028` | 9 | `out/repro/temporal-loop/ctrl-base028/` | ran (9/9 seeds) | reproduced — stuck 0/9 (thesis 0/9) | all_runs_finished 9/9, no_execution_left_open 7/9 |
| `ctrl-base030` | 9 | `out/repro/temporal-loop/ctrl-base030/` | ran (9/9 seeds) | reproduced — stuck 0/9 (thesis 0/9) | all_runs_finished 9/9, no_execution_left_open 7/9 |
| `ctrl-base033` | 9 | `out/repro/temporal-loop/ctrl-base033/` | ran (9/9 seeds) | reproduced — stuck 0/9 (thesis 0/9) | all_runs_finished 9/9, no_execution_left_open 9/9 |
| `ctrl-base035` | 9 | `out/repro/temporal-loop/ctrl-base035/` | ran (9/9 seeds) | reproduced — stuck 0/9 (thesis 0/9) | all_runs_finished 9/9, no_execution_left_open 9/9 |
| `ctrl-base045` | 9 | `out/repro/temporal-loop/ctrl-base045/` | ran (9/9 seeds) | reproduced — stuck 0/9 (thesis 0/9) | all_runs_finished 9/9, no_execution_left_open 9/9 |
| `ctrl-base060` | 9 | `out/repro/temporal-loop/ctrl-base060/` | ran (9/9 seeds) | reproduced — stuck 0/9 (thesis 0/9) | all_runs_finished 9/9, no_execution_left_open 9/9 |
| `ctrl-base061` | 9 | `out/repro/temporal-loop/ctrl-base061/` | ran (9/9 seeds) | reproduced — stuck 0/9 (thesis 0/9) | all_runs_finished 9/9, no_execution_left_open 9/9 |
| `ctrl-base070` | 9 | `out/repro/temporal-loop/ctrl-base070/` | ran (9/9 seeds) | reproduced — stuck 0/9 (thesis 0/9) | all_runs_finished 9/9, no_execution_left_open 9/9 |
| `latch-a020` | 9 | `out/repro/temporal-loop/latch-a020/` | ran (9/9 seeds) | reproduced — stuck 0/9 (thesis 0/9) | all_runs_finished 4/9 |
| `latch-a025` | 9 | `out/repro/temporal-loop/latch-a025/` | ran (9/9 seeds) | reproduced — stuck 0/9 (thesis 0/9) | all_runs_finished 9/9, no_execution_left_open 4/9 |
| `latch-a028` | 9 | `out/repro/temporal-loop/latch-a028/` | ran (9/9 seeds) | reproduced — stuck 0/9 (thesis 0/9) | all_runs_finished 9/9, no_execution_left_open 7/9 |
| `latch-a030` | 9 | `out/repro/temporal-loop/latch-a030/` | ran (9/9 seeds) | reproduced — stuck 0/9 (thesis 0/9) | all_runs_finished 9/9, no_execution_left_open 7/9 |
| `latch-a033` | 9 | `out/repro/temporal-loop/latch-a033/` | ran (9/9 seeds) | reproduced — stuck 0/9 (thesis 0/9) | all_runs_finished 9/9, no_execution_left_open 9/9 |
| `latch-a035` | 9 | `out/repro/temporal-loop/latch-a035/` | ran (9/9 seeds) | reproduced — stuck 0/9 (thesis 0/9) | all_runs_finished 9/9, no_execution_left_open 9/9 |
| `latch-a045` | 9 | `out/repro/temporal-loop/latch-a045/` | ran (9/9 seeds) | reproduced — stuck 9/9 (thesis 9/9) | all_runs_finished 9/9, no_execution_left_open 9/9, system_drained 9/9 |
| `latch-a060` | 9 | `out/repro/temporal-loop/latch-a060/` | ran (9/9 seeds) | reproduced — stuck 9/9 (thesis 9/9) | all_runs_finished 9/9, no_execution_left_open 9/9, system_drained 9/9 |
| `latch-a070` | 9 | `out/repro/temporal-loop/latch-a070/` | ran (9/9 seeds) | reproduced — stuck 9/9 (thesis 9/9) | all_runs_finished 9/9, no_execution_left_open 9/9, system_drained 9/9 |
| `latch-z020` | 9 | `out/repro/temporal-loop/latch-z020/` | ran (9/9 seeds) | reproduced — stuck 0/9 (thesis 0/9) | all_runs_finished 4/9 |
| `latch-z025` | 9 | `out/repro/temporal-loop/latch-z025/` | ran (9/9 seeds) | reproduced — stuck 3/9 (thesis 3/9) | all_runs_finished 9/9, no_execution_left_open 5/9, system_drained 3/9 |
| `latch-z028` | 9 | `out/repro/temporal-loop/latch-z028/` | ran (9/9 seeds) | reproduced — stuck 8/9 (thesis 8/9) | all_runs_finished 9/9, no_execution_left_open 9/9, system_drained 8/9 |
| `latch-z030` | 9 | `out/repro/temporal-loop/latch-z030/` | ran (9/9 seeds) | reproduced — stuck 8/9 (thesis 8/9) | all_runs_finished 9/9, no_execution_left_open 9/9, system_drained 8/9 |
| `latch-z033` | 9 | `out/repro/temporal-loop/latch-z033/` | ran (9/9 seeds) | reproduced — stuck 9/9 (thesis 9/9) | all_runs_finished 9/9, no_execution_left_open 9/9, system_drained 9/9 |
| `latch-z035` | 9 | `out/repro/temporal-loop/latch-z035/` | ran (9/9 seeds) | reproduced — stuck 9/9 (thesis 9/9) | all_runs_finished 9/9, no_execution_left_open 9/9, system_drained 9/9 |
| `latch-z045` | 9 | `out/repro/temporal-loop/latch-z045/` | ran (9/9 seeds) | reproduced — stuck 9/9 (thesis 9/9) | all_runs_finished 9/9, no_execution_left_open 9/9, system_drained 9/9 |
| `latch-z060` | 9 | `out/repro/temporal-loop/latch-z060/` | ran (9/9 seeds) | reproduced — stuck 9/9 (thesis 9/9) | all_runs_finished 9/9, no_execution_left_open 9/9, system_drained 9/9 |
| `latch-z070` | 12 | `out/repro/temporal-loop/latch-z070/` | ran (12/12 seeds) | reproduced — stuck 12/12 (thesis 12/12) | all_runs_finished 12/12, no_execution_left_open 12/12, system_drained 12/12 |
| `trigger-t02-z061` | 9 | `out/repro/temporal-loop/trigger-t02-z061/` | ran (9/9 seeds) | reproduced — stuck 1/9 (thesis 1/9) | all_runs_finished 9/9, no_execution_left_open 9/9, system_drained 1/9 |
| `trigger-t04-z061` | 9 | `out/repro/temporal-loop/trigger-t04-z061/` | ran (9/9 seeds) | reproduced — stuck 9/9 (thesis 9/9) | all_runs_finished 9/9, no_execution_left_open 9/9, system_drained 9/9 |
| `trigger-t05-z061` | 9 | `out/repro/temporal-loop/trigger-t05-z061/` | ran (9/9 seeds) | reproduced — stuck 9/9 (thesis 9/9) | all_runs_finished 9/9, no_execution_left_open 9/9, system_drained 9/9 |
| `trigger-t06-z061` | 9 | `out/repro/temporal-loop/trigger-t06-z061/` | ran (9/9 seeds) | reproduced — stuck 9/9 (thesis 9/9) | all_runs_finished 9/9, no_execution_left_open 9/9, system_drained 9/9 |
| `trigger-t07-z061` | 9 | `out/repro/temporal-loop/trigger-t07-z061/` | ran (9/9 seeds) | reproduced — stuck 9/9 (thesis 9/9) | all_runs_finished 9/9, no_execution_left_open 9/9, system_drained 9/9 |
| `trigger-t08-z061` | 9 | `out/repro/temporal-loop/trigger-t08-z061/` | ran (9/9 seeds) | reproduced — stuck 9/9 (thesis 9/9) | all_runs_finished 9/9, no_execution_left_open 9/9, system_drained 9/9 |
| `trigger-t09-z061` | 9 | `out/repro/temporal-loop/trigger-t09-z061/` | ran (9/9 seeds) | reproduced — stuck 9/9 (thesis 9/9) | all_runs_finished 9/9, no_execution_left_open 9/9, system_drained 9/9 |
| `trigger-t10-z061` | 9 | `out/repro/temporal-loop/trigger-t10-z061/` | ran (9/9 seeds) | reproduced — stuck 9/9 (thesis 9/9) | all_runs_finished 9/9, no_execution_left_open 9/9, system_drained 9/9 |
| `trigger-t11-z061` | 9 | `out/repro/temporal-loop/trigger-t11-z061/` | ran (9/9 seeds) | reproduced — stuck 9/9 (thesis 9/9) | all_runs_finished 9/9, no_execution_left_open 9/9, system_drained 9/9 |
| `trigger-t12-z061` | 9 | `out/repro/temporal-loop/trigger-t12-z061/` | ran (9/9 seeds) | reproduced — stuck 9/9 (thesis 9/9) | all_runs_finished 9/9, no_execution_left_open 9/9, system_drained 9/9 |
| `trigger-t13-z061` | 9 | `out/repro/temporal-loop/trigger-t13-z061/` | ran (9/9 seeds) | reproduced — stuck 9/9 (thesis 9/9) | all_runs_finished 9/9, no_execution_left_open 9/9, system_drained 9/9 |
| `trigger-t14-z061` | 9 | `out/repro/temporal-loop/trigger-t14-z061/` | ran (9/9 seeds) | reproduced — stuck 9/9 (thesis 9/9) | all_runs_finished 9/9, no_execution_left_open 9/9, system_drained 9/9 |

## temporal-congestion

**Claim.** World A congests rather than latching when the deadline is above `L(s)`.

**Thesis.** The backlog grows and goodput is 0.93–0.96 of control.

**Reported verdict.** matches — world A goodput 0.94 of control with a growing backlog; the 1.277/1.313/1.354 ladder clears, drains, and holds 44–51 tasks (thesis 39–53).

| cell | seeds | evidence | outcome | numbers | findings |
|---|---:|---|---|---|---|
| `world-a-armed` | 9 | `out/repro/temporal-congestion/world-a-armed/` | ran (9/9 seeds) | reproduced — goodput 0.941 (thesis 0.93–0.96); backlog 37–57 at end (control 0) | all_runs_finished 9/9, system_drained 9/9, no_execution_left_open 9/9 |
| `world-a-aware` | 9 | `out/repro/temporal-congestion/world-a-aware/` | ran (9/9 seeds) | reproduced — goodput 0.947; backlog 34–52 at end | all_runs_finished 9/9, system_drained 9/9, no_execution_left_open 9/9 |
| `world-a-control` | 18 | `out/repro/temporal-congestion/world-a-control/` | ran (18/18 seeds) | reproduced — goodput 1.000; backlog 0 | no FAIL checks |
| `world-a-l1277` | 3 | `out/repro/temporal-congestion/world-a-l1277/` | ran (3/3 seeds) | reproduced — clears; backlog 0; 0 unfinished | no FAIL checks |
| `world-a-l1313` | 3 | `out/repro/temporal-congestion/world-a-l1313/` | ran (3/3 seeds) | reproduced — still draining; backlog 0; 0–10 unfinished | all_runs_finished 1/3, no_execution_left_open 1/3 |
| `world-a-l1354` | 3 | `out/repro/temporal-congestion/world-a-l1354/` | ran (3/3 seeds) | reproduced — backlog peak 44–51 (thesis 39–53); 23–38 unfinished | all_runs_finished 3/3, system_drained 3/3, no_execution_left_open 3/3 |

## temporal-interventions

**Claim.** Each intervention is judged by whether the same world still latches.

**Thesis.** One attempt with a zombie downstream recovers at 0.46 but not 0.71; an aware one recovers at both.

**Reported verdict.** matches the intervention pattern: aware recovers at 0.46/0.61/0.71, zombie recovers at 0.46 and fails at 0.71; 0.61 is the slow-clearing boundary (7/9 below one-fifth goodput, backlog drained).

| cell | seeds | evidence | outcome | numbers | findings |
|---|---:|---|---|---|---|
| `one-attempt-aware-z046` | 9 | `out/repro/temporal-interventions/one-attempt-aware-z046/` | ran (9/9 seeds) | reproduced — not stuck 9/9; goodput 0.916; 1–2 unfinished | all_runs_finished 9/9, no_execution_left_open 9/9 |
| `one-attempt-aware-z061` | 9 | `out/repro/temporal-interventions/one-attempt-aware-z061/` | ran (9/9 seeds) | reproduced — not stuck 9/9; goodput 0.920; 2–4 unfinished | all_runs_finished 9/9, no_execution_left_open 9/9 |
| `one-attempt-aware-z071` | 9 | `out/repro/temporal-interventions/one-attempt-aware-z071/` | ran (9/9 seeds) | reproduced — not stuck 9/9; goodput 0.863; 3–5 unfinished | all_runs_finished 9/9, no_execution_left_open 9/9 |
| `one-attempt-zombie-z046` | 9 | `out/repro/temporal-interventions/one-attempt-zombie-z046/` | ran (9/9 seeds) | reproduced — not stuck 9/9; goodput 0.775; 1–2 unfinished | all_runs_finished 9/9, no_execution_left_open 9/9 |
| `one-attempt-zombie-z061` | 9 | `out/repro/temporal-interventions/one-attempt-zombie-z061/` | ran (9/9 seeds) | partial — 7/9 below one-fifth goodput (0.209) but backlog drained; thesis: clears slowly, most requests lost | all_runs_finished 9/9, no_execution_left_open 9/9 |
| `one-attempt-zombie-z071` | 9 | `out/repro/temporal-interventions/one-attempt-zombie-z071/` | ran (9/9 seeds) | reproduced — stuck 9/9; goodput 0.155; backlog 17–30; 30–44 unfinished (thesis 30–44) | all_runs_finished 9/9, system_drained 9/9, no_execution_left_open 9/9 |
| `repair-z070` | 9 | `out/repro/temporal-interventions/repair-z070/` | ran (9/9 seeds) | reproduced — not stuck 9/9; goodput 1.000; backlog 0 | no FAIL checks |
| `world-a-armed` | 9 | `out/repro/temporal-interventions/world-a-armed/` | ran (9/9 seeds) | reproduced — congestion remains: goodput 0.920; backlog 55–78; 71–93 unfinished | all_runs_finished 9/9, system_drained 9/9, no_execution_left_open 9/9 |
| `world-b-cap` | 18 | `out/repro/temporal-interventions/world-b-cap/` | ran (18/18 seeds) | reproduced — not stuck 18/18; goodput 1.000; backlog 0 | all_runs_finished 18/18 |

## temporal-worlds

**Claim.** W1 and W2 do not latch; W3 and W4 do, all at load 0.60.

**Thesis.** W1/W2 healthy; W3/W4 latch.

**Reported verdict.** matches — W1/W2 healthy (W2 slow, 0–6 backlog), W3/W4 stuck with ~0.157 goodput.

| cell | seeds | evidence | outcome | numbers | findings |
|---|---:|---|---|---|---|
| `w1` | 3 | `out/repro/temporal-worlds/w1/` | ran (3/3 seeds) | reproduced — not stuck 3/3; goodput 0.993; backlog 0 | all_runs_finished 3/3, no_execution_left_open 3/3 |
| `w1-ctl` | 3 | `out/repro/temporal-worlds/w1-ctl/` | ran (3/3 seeds) | reproduced — not stuck 3/3; goodput 0.993; backlog 0 | all_runs_finished 3/3, no_execution_left_open 3/3 |
| `w2` | 3 | `out/repro/temporal-worlds/w2/` | ran (3/3 seeds) | reproduced — not stuck 3/3; goodput 0.927; backlog 0–6 (slow recovery) | all_runs_finished 3/3, system_drained 2/3, no_execution_left_open 3/3 |
| `w2-ctl` | 3 | `out/repro/temporal-worlds/w2-ctl/` | ran (3/3 seeds) | reproduced — not stuck 3/3; goodput 0.993; backlog 0 | all_runs_finished 3/3, no_execution_left_open 3/3 |
| `w3` | 3 | `out/repro/temporal-worlds/w3/` | ran (3/3 seeds) | reproduced — stuck 3/3; goodput 0.157; backlog 176–187; 191–200 unfinished | all_runs_finished 3/3, system_drained 3/3, no_execution_left_open 3/3 |
| `w3-ctl` | 3 | `out/repro/temporal-worlds/w3-ctl/` | ran (3/3 seeds) | reproduced — not stuck 3/3; goodput 0.993; backlog 0 | all_runs_finished 3/3, no_execution_left_open 3/3 |
| `w4` | 3 | `out/repro/temporal-worlds/w4/` | ran (3/3 seeds) | reproduced — stuck 3/3; goodput 0.157; backlog 174–185; 191–200 unfinished | all_runs_finished 3/3, system_drained 3/3, no_execution_left_open 3/3 |
| `w4-ctl` | 3 | `out/repro/temporal-worlds/w4-ctl/` | ran (3/3 seeds) | reproduced — not stuck 3/3; goodput 0.993; backlog 0 | all_runs_finished 3/3, no_execution_left_open 3/3 |

## temporal-exponent

**Claim.** The downstream exponent 2, 3 or 4 does not move the loop.

**Thesis.** At load 0.61 all 9/9 are stuck; at 0.20 all recover.

**Reported verdict.** matches — at 0.61 all exponents stuck 9/9; at 0.20 all recover 0/9.

| cell | seeds | evidence | outcome | numbers | findings |
|---|---:|---|---|---|---|
| `exp2-z020` | 9 | `out/repro/temporal-exponent/exp2-z020/` | ran (9/9 seeds) | reproduced — not stuck 9/9; goodput 1.000; backlog 0 | no FAIL checks |
| `exp2-z061` | 9 | `out/repro/temporal-exponent/exp2-z061/` | ran (9/9 seeds) | reproduced — stuck 9/9; goodput 0.157; backlog 174–187 | all_runs_finished 9/9, system_drained 9/9, no_execution_left_open 9/9 |
| `exp3-z020` | 9 | `out/repro/temporal-exponent/exp3-z020/` | ran (9/9 seeds) | reproduced — not stuck 9/9; goodput 1.000; backlog 0 | no FAIL checks |
| `exp3-z061` | 9 | `out/repro/temporal-exponent/exp3-z061/` | ran (9/9 seeds) | reproduced — stuck 9/9; goodput 0.157; backlog 176–189 | all_runs_finished 9/9, system_drained 9/9, no_execution_left_open 9/9 |
| `exp4-z020` | 9 | `out/repro/temporal-exponent/exp4-z020/` | ran (9/9 seeds) | reproduced — not stuck 9/9; goodput 1.000; backlog 0 | no FAIL checks |
| `exp4-z061` | 9 | `out/repro/temporal-exponent/exp4-z061/` | ran (9/9 seeds) | reproduced — stuck 9/9; goodput 0.157; backlog 180–191 | all_runs_finished 9/9, system_drained 9/9, no_execution_left_open 9/9 |

## temporal-validation

**Claim.** World N returns to its control's state at the lower rate and keeps a growing backlog above it; the cluster repeats the bench.

**Thesis.** At 1.438/s world N returns to its control's state; at 1.613/s the backlog grows at the horizon; the saturated rate is within 0.7% of predicted mu_sat. World A step sweep: the backlog clears below mu_sat and not above; one miss at 1.313/s (2% below mu_sat) is still draining at 690 s. Cluster: N's latency matched (10.4 s with 15 others in flight in N, 11.9 s in base); the timeout loop at 1.00/s served 7.4% on the bench and 7.5-7.7% on the cluster (3 runs each); congestion in N at 1.68/s (12-17 unserved 60 s after the last arrival, 6 runs) and 1.84/s (98 unserved at 195 s, 164 at 400 s, 3 runs); repairing the downstream ended the state in 9 bench and 3 cluster runs.

**Reported verdict.** matches — at 1.438/s the backlog returns to 0; at 1.613/s it holds 69–97 tasks at the horizon and serves 1.519/s against mu_sat 1.53 (0.7%); the world-A boundary reproduces (1.277 clears, 1.313 still draining, 1.354 holds); the 1.00/s timeout loop is stuck 3/3 at 5.2–8.2% served (thesis 7.4%).

| cell | seeds | evidence | outcome | numbers | findings |
|---|---:|---|---|---|---|
| `base-1000` | 3 | `out/repro/temporal-validation/base-1000/` | ran (3/3 seeds) | reproduced — 3/3 stuck; served 5.2–8.2% of ops (thesis 7.4%); backlog@690 140–149 | all_runs_finished 3/3, system_drained 3/3, no_execution_left_open 3/3 |
| `cluster-base-1000` | 3 | `—` | not re-run in this campaign (cluster) | thesis value from the original cluster record | — |
| `cluster-n-168` | 6 | `—` | not re-run in this campaign (cluster) | thesis value from the original cluster record | — |
| `cluster-n-168-ctl` | 3 | `—` | not re-run in this campaign (cluster) | thesis value from the original cluster record | — |
| `cluster-n-184` | 3 | `—` | not re-run in this campaign (cluster) | thesis value from the original cluster record | — |
| `cluster-repair-168` | 3 | `—` | not re-run in this campaign (cluster) | thesis value from the original cluster record | — |
| `world-a-l1277` | 3 | `out/repro/temporal-validation/world-a-l1277/` | ran (3/3 seeds) | reproduced — clears; backlog@690 0; 0 unfinished | no FAIL checks |
| `world-a-l1313` | 3 | `out/repro/temporal-validation/world-a-l1313/` | ran (3/3 seeds) | reproduced — still draining (the miss); backlog@690 8–21; 0–10 unfinished | all_runs_finished 1/3, no_execution_left_open 1/3 |
| `world-a-l1354` | 3 | `out/repro/temporal-validation/world-a-l1354/` | ran (3/3 seeds) | reproduced — backlog@690 35–49 (thesis 39–53); 23–38 unfinished | all_runs_finished 3/3, system_drained 3/3, no_execution_left_open 3/3 |
| `world-n-1438` | 3 | `out/repro/temporal-validation/world-n-1438/` | ran (3/3 seeds) | reproduced — returns to control: backlog@690 0; served = λ (1.39–1.41/s); end latency 10.4 s | no FAIL checks |
| `world-n-1438-ctl` | 3 | `out/repro/temporal-validation/world-n-1438-ctl/` | ran (3/3 seeds) | reproduced — healthy control: backlog@690 0; served = λ | no FAIL checks |
| `world-n-1613` | 6 | `out/repro/temporal-validation/world-n-1613/` | ran (6/6 seeds) | reproduced — backlog@690 69–97 (thesis 78/86/100); served 1.519/s vs mu_sat 1.53 (0.7%); 57–83 unfinished | all_runs_finished 6/6, system_drained 6/6, no_execution_left_open 6/6 |
| `world-n-1613-ctl` | 9 | `out/repro/temporal-validation/world-n-1613-ctl/` | ran (9/9 seeds) | reproduced — healthy 9/9; backlog@690 0 | no FAIL checks |

## temporal-arrivals

**Claim.** The latch survives exponential gaps of the same mean.

**Thesis.** Armed 8/9, 9/9, 9/9 stuck at 0.35/0.45/0.60; controls 0/9, 2/9, 8/9.

**Reported verdict.** matches — armed 8/9, 9/9, 9/9 stuck at 0.35/0.45/0.60; controls 0/9, 2/9, 8/9; exponential gaps leave world N congested 3/3 (backlog 33–90 at the horizon).

| cell | seeds | evidence | outcome | numbers | findings |
|---|---:|---|---|---|---|
| `poisson-control-z035` | 9 | `out/repro/temporal-arrivals/poisson-control-z035/` | ran (9/9 seeds) | reproduced — controls healthy 0/9; served 0.995λ; backlog 0 | all_runs_finished 5/9, no_execution_left_open 5/9 |
| `poisson-control-z045` | 9 | `out/repro/temporal-arrivals/poisson-control-z045/` | ran (9/9 seeds) | reproduced — 2/9 latched; served 0.904λ; backlog 0–115 | all_runs_finished 9/9, system_drained 2/9, no_execution_left_open 6/9 |
| `poisson-control-z060` | 9 | `out/repro/temporal-arrivals/poisson-control-z060/` | ran (9/9 seeds) | reproduced — 8/9 latched; served 0.555λ; backlog 0–196 | all_runs_finished 9/9, system_drained 8/9, no_execution_left_open 9/9 |
| `poisson-n-1613` | 3 | `out/repro/temporal-arrivals/poisson-n-1613/` | ran (3/3 seeds) | reproduced — congests 3/3; served 0.967λ; backlog@690 33–90 | all_runs_finished 3/3, system_drained 3/3, no_execution_left_open 3/3 |
| `poisson-z035` | 9 | `out/repro/temporal-arrivals/poisson-z035/` | ran (9/9 seeds) | reproduced — stuck 8/9; served 0.254λ; backlog 0–110 | all_runs_finished 9/9, system_drained 8/9, no_execution_left_open 9/9 |
| `poisson-z045` | 9 | `out/repro/temporal-arrivals/poisson-z045/` | ran (9/9 seeds) | reproduced — stuck 9/9; served 0.155λ; backlog 93–151 | all_runs_finished 9/9, system_drained 9/9, no_execution_left_open 9/9 |
| `poisson-z060` | 9 | `out/repro/temporal-arrivals/poisson-z060/` | ran (9/9 seeds) | reproduced — stuck 9/9; served 0.143λ; backlog 164–214 | all_runs_finished 9/9, system_drained 9/9, no_execution_left_open 9/9 |

## temporal-remedies

**Claim.** The remedies are judged one at a time against the base world.

**Thesis.** Deadline above L(s): the timeout loop is removed and congestion remains above mu_sat. Slots at the knee: both are removed; 1.75/s is served with 14 slots. One attempt: the loop is removed below 16/h_sat, congestion remains, and timed-out requests are lost. Activity stops at the deadline: the loop begins at 0.45 instead of 0.28 and congestion remains. Downstream repaired: both are removed. The congestion rows for one attempt and the repair rest on one run each; the others on at least nine.

**Reported verdict.** matches — one attempt removes the loop at 0.46 (0.775λ) but not 0.71 (stuck 9/9, 0.155λ); the aware arm recovers at 0.46/0.61/0.71; repair and the knee slot cap are healthy; world A still congests (0.920λ, backlog 61–85).

| cell | seeds | evidence | outcome | numbers | findings |
|---|---:|---|---|---|---|
| `one-attempt-aware-z046` | 9 | `out/repro/temporal-remedies/one-attempt-aware-z046/` | ran (9/9 seeds) | reproduced — not stuck 9/9; served 0.916λ; 1–2 unfinished | all_runs_finished 9/9, no_execution_left_open 9/9 |
| `one-attempt-aware-z061` | 9 | `out/repro/temporal-remedies/one-attempt-aware-z061/` | ran (9/9 seeds) | reproduced — not stuck 9/9; served 0.920λ; 2–4 unfinished | all_runs_finished 9/9, no_execution_left_open 9/9 |
| `one-attempt-aware-z071` | 9 | `out/repro/temporal-remedies/one-attempt-aware-z071/` | ran (9/9 seeds) | reproduced — not stuck 9/9; served 0.863λ; 3–5 unfinished | all_runs_finished 9/9, no_execution_left_open 9/9 |
| `one-attempt-zombie-z046` | 9 | `out/repro/temporal-remedies/one-attempt-zombie-z046/` | ran (9/9 seeds) | reproduced — not stuck 9/9; served 0.775λ; 1–2 unfinished | all_runs_finished 9/9, no_execution_left_open 9/9 |
| `one-attempt-zombie-z061` | 9 | `out/repro/temporal-remedies/one-attempt-zombie-z061/` | ran (9/9 seeds) | reproduced — loop removed but congestion remains: 7/9 low goodput; served 0.209λ; backlog@690 0–3; 2–11 unfinished | all_runs_finished 9/9, no_execution_left_open 9/9 |
| `one-attempt-zombie-z071` | 9 | `out/repro/temporal-remedies/one-attempt-zombie-z071/` | ran (9/9 seeds) | reproduced — stuck 9/9; served 0.155λ; backlog@690 22–36; 30–44 unfinished | all_runs_finished 9/9, system_drained 9/9, no_execution_left_open 9/9 |
| `repair-z070` | 9 | `out/repro/temporal-remedies/repair-z070/` | ran (9/9 seeds) | reproduced — both removed: not stuck 9/9; served 1.000λ; backlog 0 | no FAIL checks |
| `world-a-armed` | 9 | `out/repro/temporal-remedies/world-a-armed/` | ran (9/9 seeds) | reproduced — congestion remains: served 0.920λ; backlog@690 61–85; 71–93 unfinished | all_runs_finished 9/9, system_drained 9/9, no_execution_left_open 9/9 |
| `world-b-cap` | 18 | `out/repro/temporal-remedies/world-b-cap/` | ran (18/18 seeds) | reproduced — both removed: serves 1.000λ (1.4/s) with 14 slots; backlog 0; 2–4 unfinished | all_runs_finished 18/18 |

## etcd-first-refusal

**Claim.** The cost per write and the empty-file size predict the first refusal.

**Thesis.** 384 B per write at 256 B values; 4 120 B at 2 KiB values measured (the record's db_size / 40 000 writes); 4 116 B is the fitted coefficient used by the appendix table; a 3.06 MB file holding 52 kB live.

**Reported verdict.** matches the cost law: 378 B/write at 256 B values (thesis 384) and 4,116 B at 2 KiB (thesis 4,120); all seven quotas refuse within 6% of the prediction. The 512 KiB capacity cells fill the file to 101–191% of quota before refusing; the chapter's 49–63% payload band belongs to the new-key quota fill (`quota-disarm-first`, 53.2%), not to these fixed-200-key overwrite cells.

| cell | seeds | evidence | outcome | numbers | findings |
|---|---:|---|---|---|---|
| `arrival-law-cluster-256mib` | 1 | `—` | not re-run in this campaign (cluster) | thesis value from the original cluster record | — |
| `arrival-law-cluster-64mib` | 1 | `—` | not re-run in this campaign (cluster) | thesis value from the original cluster record | — |
| `capacity-512k-v1024` | 1 | `out/repro/etcd-first-refusal/capacity-512k-v1024/` | ran (1/1) | ran — first refusal at 388 writes; file 593,920 B (113% of quota); live set 205.8 kB; 23,612 refused | compaction_returns_space_to_the_file 1/1 |
| `capacity-512k-v256` | 1 | `out/repro/etcd-first-refusal/capacity-512k-v256/` | ran (1/1) | ran — first refusal at 1,340 writes; file 548,864 B (105% of quota); live set 52.2 kB; 22,660 refused | compaction_returns_space_to_the_file 1/1, writes_refused_only_past_the_quota 1/1 |
| `capacity-512k-v4096` | 1 | `out/repro/etcd-first-refusal/capacity-512k-v4096/` | ran (1/1) | ran — first refusal at 155 writes; file 999,424 B (191% of quota); live set 820.2 kB; 23,845 refused | compaction_returns_space_to_the_file 1/1 |
| `capacity-512k-v64` | 1 | `out/repro/etcd-first-refusal/capacity-512k-v64/` | ran (1/1) | ran — first refusal at 3,700 writes; file 528,384 B (101% of quota); 200-key live set 13.8 kB; 20,300 refused | compaction_returns_space_to_the_file 1/1, writes_refused_only_past_the_quota 1/1 |
| `churn-g` | 1 | `out/repro/etcd-first-refusal/churn-g/` | ran (1/1) | reproduced — 378 B/write; 24k writes → 9.08 MB, 52.2 kB live (thesis 384 B/write; 3.06 MB at 8k) | compaction_returns_space_to_the_file 1/1 |
| `churn-g-2kib` | 1 | `out/repro/etcd-first-refusal/churn-g-2kib/` | ran (1/1) | reproduced — 4,116 B/write; 24k writes → 98.8 MB (thesis 4,120 B/write) | compaction_returns_space_to_the_file 1/1 |
| `tlatch-q1048576` | 3 | `out/repro/etcd-first-refusal/tlatch-q1048576/` | ran (3/3) | reproduced — 2,644–2,645 writes, 5,301 ms (predicted 5,312, −0.2%); file 1,060,864 B | compaction_returns_space_to_the_file 3/3, writes_refused_only_past_the_quota 3/3 |
| `tlatch-q131072` | 3 | `out/repro/etcd-first-refusal/tlatch-q131072/` | ran (3/3) | reproduced — 248–249 writes, 501–502 ms (predicted 533, −6.0%); file 143,360 B | compaction_returns_space_to_the_file 3/3, writes_refused_only_past_the_quota 3/3 |
| `tlatch-q2097152` | 3 | `out/repro/etcd-first-refusal/tlatch-q2097152/` | ran (3/3) | reproduced — 5,439 writes, 10,901 ms (predicted 10,773, +1.2%); file 2,109,440 B | compaction_returns_space_to_the_file 3/3, writes_refused_only_past_the_quota 3/3 |
| `tlatch-q24576` | 3 | `out/repro/etcd-first-refusal/tlatch-q24576/` | ran (3/3) | reproduced — refusal immediate (0 writes, 4–5 ms); file 28,672 B | compaction_returns_space_to_the_file 3/3 |
| `tlatch-q262144` | 3 | `out/repro/etcd-first-refusal/tlatch-q262144/` | ran (3/3) | reproduced — 598–599 writes, 1,201 ms (predicted 1,216, −1.2%); file 274,432 B | compaction_returns_space_to_the_file 3/3, writes_refused_only_past_the_quota 3/3 |
| `tlatch-q524288` | 3 | `out/repro/etcd-first-refusal/tlatch-q524288/` | ran (3/3) | reproduced — 1,296–1,298 writes, 2,601 ms (predicted 2,581, +0.8%); file 532,480 B | compaction_returns_space_to_the_file 3/3, writes_refused_only_past_the_quota 3/3 |
| `tlatch-q65536` | 3 | `out/repro/etcd-first-refusal/tlatch-q65536/` | ran (3/3) | reproduced — 99 writes, 201 ms (predicted 192, +4.7%); file 73,728 B | compaction_returns_space_to_the_file 3/3 |

## etcd-latch

**Claim.** After compact, defrag and disarm, the released queue re-crosses the quota.

**Thesis.** Writes are accepted for 375–379 ms; a 3 s hold refused about 1 200 writes.

**Reported verdict.** matches — the repair window is 375–379 ms at 2 MiB and 1,512–1,530 ms at 8 MiB with a 4 ms disk; the in-use gauge reads 31% while the file reads 105% and writes stay refused; disarm-first does not recover. The lifecycle cell's 3 s hold attempts ~150 writes; the chapter's ~1,200 is the recovery cell's `hold_raft_delta` (1,145–1,176 here), not a lifecycle measurement.

| cell | seeds | evidence | outcome | numbers | findings |
|---|---:|---|---|---|---|
| `lifecycle-2mib` | 3 | `out/repro/etcd-latch/lifecycle-2mib/` | ran (3/3) | reproduced — re-latch 375/375/379 ms (thesis 375–379); fill refusal 501 ms; 3 s hold attempted ~150 writes (thesis 1,200) | relatch_lands_at_500ms 3/3 PASS, two_step_exit_order 3/3 PASS |
| `lifecycle-2mib-disk4ms` | 3 | `out/repro/etcd-latch/lifecycle-2mib-disk4ms/` | ran (3/3) | reproduced — first refusal 1.50 s (thesis ~1.5 s); re-latch 414–420 ms (thesis ~420) | relatch_lands_at_500ms 3/3 PASS, two_step_exit_order 3/3 PASS |
| `lifecycle-8mib` | 3 | `out/repro/etcd-latch/lifecycle-8mib/` | ran (3/3) | reproduced — re-latch 1,378–1,461 ms (thesis 1,250–1,500); fill refusal 1.80 s | relatch_lands_at_500ms 3/3 FAIL (this check expects the 2 MiB 500 ms), two_step_exit_order 3/3 PASS |
| `lifecycle-8mib-disk4ms` | 3 | `out/repro/etcd-latch/lifecycle-8mib-disk4ms/` | ran (3/3) | reproduced — re-latch 1,512–1,530 ms (thesis 1,512–1,530); first refusal 5.9–6.0 s | relatch_lands_at_500ms 3/3 FAIL (this check expects the 2 MiB 500 ms), two_step_exit_order 3/3 PASS |
| `metrics-512k` | 1 | `out/repro/etcd-latch/metrics-512k/` | ran (1/1) | reproduced — after compact, write refused with alloc 548,864 B (104.7% of quota) while in_use 163,840 B (31.2%); scraped gauges match 4/4 | quota_follows_the_guidance_metric 1/1 FAIL (expected inversion) |
| `quota-disarm-first` | 1 | `out/repro/etcd-latch/quota-disarm-first/` | ran (1/1) | reproduced — 68 writes placed, payload 279,072 B (53% of quota); disarm-first left the next write refused; both remedies in either order recovered | one_remedy_recovers_the_member 1/1 FAIL (expected), both_remedies_in_either_order_recover_the_member PASS, reads_available_while_writes_are_refused PASS, refused_write_is_not_kept PASS |

## etcd-queue-capacity

**Claim.** At etcd's default snapshot count, a repair leaves room for about 395 writes; a queue of 350 brought the refusal back in one of twenty runs, a queue of 400 in four of five, and 450 in all five.

**Thesis.** At the default snapshot count (10 000) a repair leaves room for about 395 writes (the records give about 394 at snapshot 10 000 and 397 at 1 000, five seeds per row). Queue 350 brought the refusal back in 1 of 20 runs; queue 400 did in 3 of 5 at snapshot 1 000 and 4 of 5 at 10 000; queue 450 did in 5 of 5 at both. The tick and election were 50 or 100 / 2 000 ms, so only the snapshot count is etcd's default.

**Reported verdict.** matches — queue 350 re-raised in 1/20, queue 400 in 4/5 at snapshot 10,000 (3/5 at 1,000), queue 450 in 5/5 at both; the repair admits ~387–407 writes.

| cell | seeds | evidence | outcome | numbers | findings |
|---|---:|---|---|---|---|
| `queue-350-snap10000` | 20 | `out/repro/etcd-queue-capacity/queue-350-snap10000/` | ran (20/20) | reproduced — 1/20 re-raised; admitted 346–350 writes | recovered_member_stays_readable 1/20 FAIL |
| `queue-400-snap1000` | 5 | `out/repro/etcd-queue-capacity/queue-400-snap1000/` | ran (5/5) | reproduced — 3/5 re-raised; admitted 389–400 writes | recovered_member_stays_readable 3/5 FAIL |
| `queue-400-snap10000` | 5 | `out/repro/etcd-queue-capacity/queue-400-snap10000/` | ran (5/5) | reproduced — 4/5 re-raised; admitted 387–400 writes | recovered_member_stays_readable 4/5 FAIL |
| `queue-450-snap1000` | 5 | `out/repro/etcd-queue-capacity/queue-450-snap1000/` | ran (5/5) | reproduced — 5/5 re-raised; admitted 389–404 writes | recovered_member_stays_readable 5/5 FAIL |
| `queue-450-snap10000` | 5 | `out/repro/etcd-queue-capacity/queue-450-snap10000/` | ran (5/5) | reproduced — 5/5 re-raised; admitted 387–407 writes | recovered_member_stays_readable 5/5 FAIL |

## etcd-cycle

**Claim.** A burst leaves the member cycling at 9 and 12 writes/s but not at 6.

**Thesis.** Recovered at 6; cycling at 9 and 12; backlog about 85 and 120.

**Reported verdict.** matches — the alarm is up in every sample of the last 300 s at 9 and 12 writes/s (backlog 85 and 119) and clear at 6; all controls healthy. The cycle is read from the 1 s alarm series; the check `state_outlasts_the_trigger` looks only at whether the first repair drained the queue, so it can pass while the member keeps cycling.

| cell | seeds | evidence | outcome | numbers | findings |
|---|---:|---|---|---|---|
| `c1-r12-burst` | 3 | `out/repro/etcd-cycle/c1-r12-burst/` | ran (3/3) | reproduced — alarm up 100% of last 300 s; backlog peak 119 (thesis ~120); accepts 12.1/s, refuses 30.6/s | state_outlasts_the_trigger 3/3 PASS is misleading (it calls the first drain "recovered"); the 1 s series holds the alarm up |
| `c1-r12-control` | 3 | `out/repro/etcd-cycle/c1-r12-control/` | ran (3/3) | reproduced — healthy: alarm 0% over last 300 s; backlog 0; accepts 12/s | state_outlasts_the_trigger 3/3 PASS |
| `c1-r6-burst` | 3 | `out/repro/etcd-cycle/c1-r6-burst/` | ran (3/3) | reproduced — recovered: alarm 0% over last 300 s, backlog 0; first latch at 32 s | state_outlasts_the_trigger 3/3 PASS |
| `c1-r6-control` | 3 | `out/repro/etcd-cycle/c1-r6-control/` | ran (3/3) | reproduced — healthy: alarm 0% over last 300 s; backlog 0 | state_outlasts_the_trigger 3/3 PASS |
| `c1-r9-burst` | 3 | `out/repro/etcd-cycle/c1-r9-burst/` | ran (3/3) | reproduced — alarm up 100% of last 300 s; backlog peak 85 (thesis ~85); accepts 9.1/s, refuses 28.5/s | state_outlasts_the_trigger 3/3 PASS is misleading (it calls the first drain "recovered"); the 1 s series holds the alarm up |
| `c1-r9-control` | 3 | `out/repro/etcd-cycle/c1-r9-control/` | ran (3/3) | reproduced — healthy: alarm 0% over last 300 s; backlog 0; accepts 9/s | state_outlasts_the_trigger 3/3 PASS |

## etcd-interventions

**Claim.** Halving the poll P ends the cycle at 12 writes/s, but not at 20/s; doubling P leaves 6/s persistent.

**Thesis.** P/2: 12/s recovers; 20/s stays in the cycle in all three runs (193 repairs vs 96 at the original interval), with healthy controls. 2P: 6/s is persistent. Three runs each. Predicted boundaries with b_eff about 7 kB are 18.2/s at P/2 and 4.5/s at 2P.

**Reported verdict.** matches — P/2 recovers 12/s (alarm clear, 6 repairs) but not 20/s (alarm up, 193 repairs, backlog 104); 2P leaves 6/s persistent (alarm up, 48 repairs); all controls healthy. The cycle is read from the 1 s alarm series, as in `etcd-cycle`.

| cell | seeds | evidence | outcome | numbers | findings |
|---|---:|---|---|---|---|
| `poll-20s-r6` | 3 | `out/repro/etcd-interventions/poll-20s-r6/` | ran (3/3) | reproduced — persistent: alarm 100% of last 300 s; accepts 6.0/s, refuses 30.6/s; 48 repairs (2P) | state_outlasts_the_trigger 3/3 PASS is misleading (it calls the first drain "recovered"); the 1 s series holds the alarm up |
| `poll-5s-r12` | 3 | `out/repro/etcd-interventions/poll-5s-r12/` | ran (3/3) | reproduced — recovers: alarm 0% over last 300 s, backlog 0, 6 repairs (P/2); accepts 12/s | state_outlasts_the_trigger 3/3 PASS |
| `poll-5s-r12-control` | 3 | `out/repro/etcd-interventions/poll-5s-r12-control/` | ran (3/3) | reproduced — healthy: alarm 0% over last 300 s; backlog 0; accepts 12/s | state_outlasts_the_trigger 3/3 PASS |
| `poll-5s-r20` | 3 | `out/repro/etcd-interventions/poll-5s-r20/` | ran (3/3) | reproduced — persistent: alarm 100% of last 300 s; accepts 20.1/s, refuses 31/s; 193 repairs (thesis 193); backlog 104 | state_outlasts_the_trigger 3/3 PASS is misleading (it calls the first drain "recovered"); the 1 s series holds the alarm up |
| `poll-5s-r20-control` | 3 | `out/repro/etcd-interventions/poll-5s-r20-control/` | ran (3/3) | reproduced — healthy: alarm 0% over last 300 s; backlog 0; accepts 20/s | state_outlasts_the_trigger 3/3 PASS |

## etcd-replication

**Claim.** Three members cycle under the same arrival law.

**Thesis.** Boundary 13.5/s; at 18/s the burst leaves C3 cycling 3/3; the cluster accepted about 14.8 writes per second, and the backlog reached more than 1 100 within the 180 s run.

**Reported verdict.** matches — 3/3 runs cycle at 18 writes/s, accepting 14.8/s with backlog 1,120–1,136 (>1,100); controls healthy.

| cell | seeds | evidence | outcome | numbers | findings |
|---|---:|---|---|---|---|
| `c3-r18-const-burst` | 3 | `out/repro/etcd-replication/c3-r18-const-burst/` | ran (3/3) | reproduced — cycles 3/3: alarm duty 0.831 over last 300 s, 14 episodes, backlog 1,120–1,136, accepts 14.8/s (thesis 14.8/s, backlog >1,100) | state_outlasts_the_trigger 3/3 FAIL (correct: still cycling) |
| `c3-r18-const-control` | 3 | `out/repro/etcd-replication/c3-r18-const-control/` | ran (3/3) | reproduced — healthy: alarm duty 0, backlog ~1, accepts 17.8/s | no FAIL checks |

## etcd-c3-cluster

**Claim.** World C3 repeats on three Kubernetes members at the cluster's 60 s repair interval.

**Thesis.** At 18 writes/s and a 60 s repair interval the burst left the members cycling, with the alarm up in 89 % of the samples over 300 s, while the control accepted every write. The bench at the same interval kept the alarm up in 90 % and accepted 5 % fewer writes than the cluster. One run and one control on each side (original records: cluster 1 276 accepted, duty 0.887; bench 1 212 accepted, duty 0.899).

**Reported verdict.** reproduced, number differs; claim holds. The cluster cycles again, with the alarm up in 88 % of the samples. It accepted 1 614 writes this time against 1 276 in the original run, so the bench's 1 212 is now about 25 % below the cluster rather than 5 %. A cluster run has no seed and varies from run to run; the thesis states this comparison for one run on each side. The bench cells keep their records from 2026-12-02.

| cell | seeds | evidence | outcome | numbers | findings |
|---|---:|---|---|---|---|
| `c3-bench-p60-burst` | 1 | `out/investigate/k8s-c3/bench-p60/etcd/metastable-cluster-retryall-r18-followers-first-burst600_30000ms-cap4096-poll60000ms/20261202T145703Z-s1/record.json` | ran | not assessed | 0P/2F/1NA; fail: state_outlasts_the_trigger, backlog_cap_not_reached |
| `c3-bench-p60-control` | 1 | `out/investigate/k8s-c3/bench-p60-ctl/etcd/metastable-cluster-retryall-r18-followers-first-cap4096-poll60000ms/20261202T145913Z-s1/record.json` | ran | not assessed | 2P/0F/1NA |
| `c3-cluster` | 1 | `out/repro/etcd-c3-cluster/c3-cluster/` | ran (1/1) | reproduced, number differs; claim holds — 1 614 accepted (original 1 276), 8 065 refused (original 8 340), alarm duty 0.883 (original 0.887, thesis 89 %), queue 4 096; 4 alarm rises and 282 dropped (original 5 and 620) | — |

## etcd-arrivals

**Claim.** The refusal law holds under exponential gaps, and a burst leaves C3 cycling above the boundary.

**Thesis.** Arrival law: twenty seeds per quota, within 10% at 128 KiB and 1% at 2 MiB. Burst table (world C3 on the bench, 600 writes over 2 s at 30 s, exponential arrivals, 3 seeds with and 3 without, 180 s horizon, 300 s at 9/s): 9/s recovered (backlog 0); 18, 40 and 90/s persistent (backlogs 1 111-1 185, 4 349-4 436, 11 616-11 878); at 168/s the control cycles too (one seed each). At 9/s in C3, 629 kB vs 947 kB.

**Reported verdict.** matches — C1 stays healthy under exponential arrivals at 9 and 12 writes/s for both clients (0 refusals), as the thesis says. C3 reproduces the burst window: 9/s recovers; 18/s cycles (backlog 1,134–1,202); 40/s cycles (backlog 4,403–4,454, about 2 % above the thesis range); 90/s cycles (11,616–11,883); at 168/s the control cycles too (25,078); all controls healthy. The arrival law centers within 6.3% from 128 KiB to 2 MiB (64 KiB +4.7%; 32 KiB is the 100 ms batching floor), with a wider low tail at 128 KiB.

| cell | seeds | evidence | outcome | numbers | findings |
|---|---:|---|---|---|---|
| `c1-exp-r12-drop` | 3 | `out/repro/etcd-arrivals/c1-exp-r12-drop/` | ran (3/3) | reproduced — healthy 3/3, 0 refusals | state_outlasts_the_trigger 3/3 PASS |
| `c1-exp-r12-retry` | 3 | `out/repro/etcd-arrivals/c1-exp-r12-retry/` | ran (3/3) | reproduced — healthy 3/3, 0 refusals | state_outlasts_the_trigger 3/3 PASS |
| `c1-exp-r9-drop` | 3 | `out/repro/etcd-arrivals/c1-exp-r9-drop/` | ran (3/3) | reproduced — healthy 3/3, 0 refusals | state_outlasts_the_trigger 3/3 PASS |
| `c1-exp-r9-retry` | 3 | `out/repro/etcd-arrivals/c1-exp-r9-retry/` | ran (3/3) | reproduced — healthy 3/3, 0 refusals | state_outlasts_the_trigger 3/3 PASS |
| `c3-exp-r168-burst` | 1 | `out/repro/etcd-arrivals/c3-exp-r168-burst/` | ran (1/1) | reproduced — cycles: duty 0.93, backlog 25,670 (thesis ~25,000), 16 episodes | state_outlasts_the_trigger 1/1 FAIL (correct: cycling) |
| `c3-exp-r168-control` | 1 | `out/repro/etcd-arrivals/c3-exp-r168-control/` | ran (1/1) | reproduced — control cycles too: duty 0.93, backlog 25,078 (thesis ~25,000), 16 episodes | state_outlasts_the_trigger 1/1 FAIL (correct: cycling) |
| `c3-exp-r18-burst` | 3 | `out/repro/etcd-arrivals/c3-exp-r18-burst/` | ran (3/3) | reproduced (below the old cap; rerun optional) — cycles 3/3; backlog 1,134–1,202 | state_outlasts_the_trigger 3/3 FAIL (correct: cycling) |
| `c3-exp-r18-control` | 3 | `out/repro/etcd-arrivals/c3-exp-r18-control/` | ran (3/3) | reproduced (below the old cap; rerun optional) — healthy; backlog 0 | no FAIL checks |
| `c3-exp-r40-burst` | 3 | `out/repro/etcd-arrivals/c3-exp-r40-burst/` | ran (3/3) | reproduced, number differs; claim holds — cycles: duty 0.83, backlog 4,403–4,454 over four runs (thesis 4,349–4,436, about 2 % higher), 14 episodes | state_outlasts_the_trigger 3/3 FAIL (correct: cycling) |
| `c3-exp-r40-control` | 3 | `out/repro/etcd-arrivals/c3-exp-r40-control/` | ran (3/3) | reproduced — healthy: alarm 0, backlog 0–1, accepts 39.6–40.2/s | no FAIL checks |
| `c3-exp-r9-burst` | 3 | `out/repro/etcd-arrivals/c3-exp-r9-burst/` | ran (3/3) | reproduced (below the old cap; rerun optional) — recovered 3/3; backlog 0 | state_outlasts_the_trigger 3/3 PASS |
| `c3-exp-r9-control` | 3 | `out/repro/etcd-arrivals/c3-exp-r9-control/` | ran (3/3) | reproduced (below the old cap; rerun optional) — healthy; backlog 0 | no FAIL checks |
| `c3-exp-r90-burst` | 3 | `out/repro/etcd-arrivals/c3-exp-r90-burst/` | ran (3/3) | reproduced — cycles: duty 0.83, backlog 11,616–11,883 (thesis 11,616–11,878), 14 episodes | state_outlasts_the_trigger 3/3 FAIL (correct: cycling) |
| `c3-exp-r90-control` | 3 | `out/repro/etcd-arrivals/c3-exp-r90-control/` | ran (3/3) | reproduced — healthy: alarm 0, backlog 0, accepts 88–90/s | no FAIL checks |
| `exp-q128kib` | 20 | `out/repro/etcd-arrivals/exp-q128kib/` | ran (20/20) | 20/20 — median 500 ms vs 533 predicted (−6.3%); range −25.0..−4.9% (low tail from 100 ms commit batching) | compaction_returns_space_to_the_file 20/20 FAIL (expected), writes_refused_only_past_the_quota 20/20 FAIL (gauge inversion) |
| `exp-q1mib` | 20 | `out/repro/etcd-arrivals/exp-q1mib/` | ran (20/20) | 20/20 — median 5,201 ms vs 5,312 predicted (−2.1%); range −5.9..+1.8% | compaction_returns_space_to_the_file 20/20 FAIL (expected), writes_refused_only_past_the_quota 20/20 FAIL (gauge inversion) |
| `exp-q256kib` | 20 | `out/repro/etcd-arrivals/exp-q256kib/` | ran (20/20) | 20/20 — median 1,201 ms vs 1,216 predicted (−1.2%); range −9.5..+6.9% | compaction_returns_space_to_the_file 20/20 FAIL (expected), writes_refused_only_past_the_quota 20/20 FAIL (gauge inversion) |
| `exp-q2mib` | 20 | `out/repro/etcd-arrivals/exp-q2mib/` | ran (20/20) | 20/20 — median 10,801 ms vs 10,773 predicted (+0.3%); range −2.5..+3.0% | compaction_returns_space_to_the_file 20/20 FAIL (expected), writes_refused_only_past_the_quota 20/20 FAIL (gauge inversion) |
| `exp-q32kib` | 20 | `out/repro/etcd-arrivals/exp-q32kib/` | ran (20/20) | 20/20 — batching floor: median 101 ms (range 100–106) vs 21 ms law; expected below 64 KiB from the 100 ms commit cadence | compaction_returns_space_to_the_file 20/20 FAIL (expected), writes_refused_only_past_the_quota 20/20 FAIL (gauge inversion) |
| `exp-q512kib` | 20 | `out/repro/etcd-arrivals/exp-q512kib/` | ran (20/20) | 20/20 — median 2,601 ms vs 2,581 predicted (+0.8%); range −7.0..+4.7% | compaction_returns_space_to_the_file 20/20 FAIL (expected), writes_refused_only_past_the_quota 20/20 FAIL (gauge inversion) |
| `exp-q64kib` | 20 | `out/repro/etcd-arrivals/exp-q64kib/` | ran (20/20) | 20/20 — median 201 ms vs 192 predicted (+4.7%); range +4.2..+5.7%; batching floor | compaction_returns_space_to_the_file 20/20 FAIL (expected), writes_refused_only_past_the_quota 20/20 FAIL (gauge inversion) |

## etcd-remedies

**Claim.** Only bounding the released queue below the headroom prevents the renewed refusal; shedding or changing the retry policy does not.

**Thesis.** Five client arms in world L: sync, bounded, jitter and backoff (the four retry policies) and drop (shedding, not retrying); the refusal returned under each. Bench only. Queue bounded to about 100 in world L: no renewed refusal, every write accepted, 3 runs. Refused writes dropped in world L: refusal returned, most of the queue lost, 100 runs. Five retry policies (fixed 10 ms to backoff capped at 1 s) in world L: refusal returned under each, 89-100 runs. Give up after five attempts in world C1 at 9 and 12 writes/s: recovered, a few hundred writes lost, 3 runs each (6 total). Drop every refused write in world C1: recovered, 6 runs. World L releases a queue of 1 500 writes after one repair.

**Reported verdict.** reproduced. In world L the bounded queue holds (alarm clear), and the refusal returns under all four retry policies (500 ms after the repair) and with `drop-1500` (16/16, about 1 190 writes dropped). In world C1 dropping refused writes recovers after one cycle (529 dropped at 9/s, 564 at 12/s), and giving up after five attempts recovers with 200–528 writes lost. `retry-backoff-l`, `retry-bounded-l` and `retry-jitter-l` (seed 1) also re-raise 500 ms after the repair, as in the originals. The `recovered_member_stays_readable` failures in world L are the renewed refusal the thesis reports.

| cell | seeds | evidence | outcome | numbers | findings |
|---|---:|---|---|---|---|
| `bounded-queue-100` | 3 | `out/repro/etcd-remedies/bounded-queue-100/` | ran (seed 1) | reproduced — 100/100 accepted, alarm stayed clear | — |
| `drop-1500` | 100 | `out/repro/etcd-remedies/drop-1500/` | ran (seeds 1–16) | reproduced — refusal returned 16/16; 1 179–1 198 writes dropped | recovered_member_stays_readable 16/16 FAIL (the renewed refusal) |
| `drop-c1-r12` | 3 | `out/repro/etcd-remedies/drop-c1-r12/` | ran (seeds 1–2) | reproduced — recovered after 1 cycle; 564 dropped; backlog 0 | — |
| `drop-c1-r9` | 3 | `out/repro/etcd-remedies/drop-c1-r9/` | ran (seeds 1–2) | reproduced — recovered after 1 cycle; 529 dropped; backlog 0 | — |
| `give-up-5-c1-r12` | 3 | `out/repro/etcd-remedies/give-up-5-c1-r12/` | ran (seeds 1–2) | reproduced — recovered; 471–528 writes lost; backlog 0 | — |
| `give-up-5-c1-r9` | 3 | `out/repro/etcd-remedies/give-up-5-c1-r9/` | ran (seeds 1–2) | reproduced — recovered; 200–201 writes lost; backlog 0 | — |
| `retry-backoff-l` | 100 | `out/repro/etcd-remedies/retry-backoff-l/` | ran (seed 1) | reproduced — refusal returned 500 ms after the repair (original the same) | recovered_member_stays_readable FAIL (the renewed refusal) |
| `retry-bounded-l` | 100 | `out/repro/etcd-remedies/retry-bounded-l/` | ran (seed 1) | reproduced — refusal returned 500 ms after the repair (original the same) | recovered_member_stays_readable FAIL (the renewed refusal) |
| `retry-jitter-l` | 100 | `out/repro/etcd-remedies/retry-jitter-l/` | ran (seed 1) | reproduced — refusal returned 500 ms after the repair (original the same) | recovered_member_stays_readable FAIL (the renewed refusal) |
| `retry-sync-l` | 89 | `out/repro/etcd-remedies/retry-sync-l/` | ran (seed 1) | reproduced — refusal returned 500 ms after the repair (original the same) | recovered_member_stays_readable FAIL (the renewed refusal) |

**macOS arm64 (M3).** World L reproduced (bounded queue 0/3 renewed; drop-1500 100/100). The four C1 rows are platform-dependent: bbolt's page size follows the OS page (16 KiB against Linux 4 KiB), and the Mac C1 runs did not recover; the Linux rows are the reference.

## raft-lease

**Claim.** Up to 254 ms one-way delay all 50 commands commit in every run; from 256 ms only the first commits.

**Thesis.** 254 ms serves 50/50 in every run; from 256 ms only the first command is applied. Lease 500 ms, election and heartbeat 1 000 ms, 50 commands.

**Reported verdict.** reproduced. All eight sweep steps (seed 1) match the original records exactly (`E3-raft248` … `E3-raft262`, commit `965891d`): 50/50 applied from 248 to 254 ms, 1/50 from 256 to 262 ms, with the same number of delays fired at every step. The quiet control applies 50/50. On the cluster, 250 ms each way kept committing in 5/5 runs, 260 ms lost writes in 3/5, a one-way 516 ms stalled 5/5, and service returned in 5/5 once the delay was removed. The `commands_applied` and `leadership_churn` failures at 256 ms are the stall the thesis reports.

| cell | seeds | evidence | outcome | numbers | findings |
|---|---:|---|---|---|---|
| `CLUSTER-250` | 5 | `out/repro/raft-lease/cluster-250/` | ran (5/5) | reproduced, number differs; claim holds — 5/5 fully served (original 3/5 fully served, the other two partial); no run without service | — |
| `CLUSTER-260` | 5 | `out/repro/raft-lease/cluster-260/` | ran (5/5) | reproduced, number differs; claim holds — 2/5 fully served, 3/5 lose 3 writes (1/4, 5/8, 1/4 applied; original 3/5 fully served, two lose 3/4); the classes cross at 260 ms | — |
| `CLUSTER-516` | 5 | `out/repro/raft-lease/cluster-516/` | ran (5/5) | reproduced — 0/5 served (original 0/5); this cell does not print the resignation count | — |
| `CLUSTER-HEAL-520` | 5 | `out/repro/raft-lease/cluster-heal-520/` | ran (5/5) | reproduced — 5/5 fully served after the delay removed (original: service returned in 0.51–1.58 s; this cell does not time the return) | — |
| `control-quiet` | 1 | `out/repro/raft-lease/control-quiet/` | ran (seed 1) | reproduced — 50/50 applied, no faults | — |
| `DEF-d248` | 5 | `out/repro/raft-lease/def-d248/` | ran (seed 1) | reproduced — 50/50 applied, 550 delays fired (original the same) | — |
| `DEF-d250` | 5 | `out/repro/raft-lease/def-d250/` | ran (seed 1) | reproduced — 50/50 applied, 550 delays fired (original the same) | — |
| `DEF-d252` | 5 | `out/repro/raft-lease/def-d252/` | ran (seed 1) | reproduced — 50/50 applied, 550 delays fired (original the same) | — |
| `DEF-d254` | 5 | `out/repro/raft-lease/def-d254/` | ran (seed 1) | reproduced — 50/50 applied, 0 resignations (original 50/50) | — |
| `DEF-d256` | 5 | `out/repro/raft-lease/def-d256/` | ran (seed 1) | reproduced — 1/50 applied, 8 leader changes (original 1/50) | commands_applied, leadership_churn FAIL (the stall) |
| `DEF-d258` | 5 | `out/repro/raft-lease/def-d258/` | ran (seed 1) | reproduced — 1/50 applied, 120 delays fired (original the same) | commands_applied, leadership_churn FAIL (the stall) |
| `DEF-d260` | 5 | `out/repro/raft-lease/def-d260/` | ran (seed 1) | reproduced — 1/50 applied, 120 delays fired (original the same) | commands_applied, leadership_churn FAIL (the stall) |
| `DEF-d262` | 5 | `out/repro/raft-lease/def-d262/` | ran (seed 1) | reproduced — 1/50 applied, 120 delays fired (original the same) | commands_applied, leadership_churn FAIL (the stall) |

**macOS arm64 (M3).** The boundary matched: `DEF-d254` served 50/50, `DEF-d256` served 1/50 with 8 resignations and 510 ms contact age. Linux rows are the reference.

## temporal-deletion

**Claim.** The schedule-to-start deadline deletes admitted work during a worker outage, and the loss is predicted from backlog and capacity.

**Thesis.** Loss predicted from backlog size and worker capacity within six percentage points in all six configurations (3 to 8 slots); one configuration predicted 60% vs 62% measured. While 37 to 47% of the requests were deleted, the survivors' median wait stayed between 3 and 365 ms. Cluster: starting capacity lost about 60%; five times the capacity brought loss to zero. Nine seeds per configuration and for each latency setting, a cluster confirmation at three capacity levels.

**Reported verdict.** reproduced; the thesis prints these fresh numbers. Nine seeds per cell on the current transport. The pre-registered calculation, fed with the service time measured on this transport (205–206 ms per slot), predicts all six losses within 2.2 points (the band is 6). The original records ran on kernel loopback TCP (commit `8817f3d`), before the channel-backed transport existed; there the same cell read 56.9 % predicted against 58.5 % measured. On the cluster, 2 slots lost 59.7–61.2 % and 10 slots lost nothing. Survivor wait is `started_at_ms − max(arrived_at_ms, scheduled_at_ms)` over applied items; this formula gives exactly 673 ms and 142 ms on the original records.

| cell | seeds | evidence | outcome | numbers | findings |
|---|---:|---|---|---|---|
| `k8s-cap-10` | 3 | `out/repro/temporal-deletion/k8s-cap-10/` | ran (3/3) | reproduced — 0/201 lost in 3/3 (original 0.0 %, n = 2) | — |
| `k8s-cap-2` | 3 | `out/repro/temporal-deletion/k8s-cap-2/` | ran (3/3) | reproduced, number differs; claim holds — 59.7–61.2 % lost, mean 60.5 % (original 59.5 %, n = 2; thesis about 60 %) | — |
| `latency-p2` | 9 | `out/repro/temporal-deletion/latency-p2/` | ran (9/9) | reproduced — loss 36.8–44.4 %, survivor median 158–365 ms | — |
| `latency-p8` | 9 | `out/repro/temporal-deletion/latency-p8/` | ran (9/9) | reproduced — loss 43.8–46.8 %, survivor median 3–195 ms | system_drained 1/9 (seed 7, backlog 18) |
| `law-3-s1000` | 9 | `out/repro/temporal-deletion/law-3-s1000/` | ran (9/9) | reproduced — mean 62.1 % vs 59.9 % predicted (−2.2); range 59.9–64.4 % | — |
| `law-3-s2000` | 9 | `out/repro/temporal-deletion/law-3-s2000/` | ran (9/9) | reproduced — mean 54.7 % vs 52.5 % predicted (−2.2); range 52.5–57.1 % | — |
| `law-5-s1500` | 9 | `out/repro/temporal-deletion/law-5-s1500/` | ran (9/9) | reproduced — mean 46.9 % vs 47.5 % predicted (+0.6); range 43.3–49.3 % | — |
| `law-5-s3000` | 9 | `out/repro/temporal-deletion/law-5-s3000/` | ran (9/9) | reproduced — mean 28.5 % vs 29.2 % predicted (+0.7); range 25.4–32.2 % | — |
| `law-8-s1000` | 9 | `out/repro/temporal-deletion/law-8-s1000/` | ran (9/9) | reproduced — mean 40.9 % vs 39.6 % predicted (−1.3); range 37.1–42.4 % | — |
| `law-8-s2000` | 9 | `out/repro/temporal-deletion/law-8-s2000/` | ran (9/9) | reproduced — mean 21.8 % vs 22.3 % predicted (+0.5); range 19.9–23.4 % | — |

**macOS arm64 (M3).** Law cells, nine seeds: 62.4, 54.5, 47.0, 29.3, 40.9 and 21.9 % lost, all within 2.5 points of the predictions from the current transport's service time (59.9, 52.5, 47.5, 29.2, 39.6, 22.3). Against the old kernel-loopback predictions three were outside 6 points, because those predictions assume the old transport. Latency cells: p2 39.6–41.1 %, p8 43.8–45.0 % lost, as on Linux.

## temporal-bystander

**Claim.** A heartbeat blackout in two workflows deletes work in the unrelated simple cohort.

**Thesis.** 2/2 heartbeat recovered; simple lost 4/6 in seeds 1, 2, 6, 7, 8 and 3/6 in seeds 3, 4, 5; the control completed 8/8 in every seed.

**Reported verdict.** matches — the armed arm loses 4/6 simple workflows in seeds 1,2,6,7,8 and 3/6 in seeds 3,4,5; the control completes 8/8 in every seed.

| cell | seeds | evidence | outcome | numbers | findings |
|---|---:|---|---|---|---|
| `armed` | 8 | `out/repro/temporal-bystander/armed/` | ran (8/8 seeds) | reproduced — simple lost 4/6 in seeds 1,2,6,7,8 and 3/6 in 3,4,5; heartbeat 2/2 every seed | no FAIL checks |
| `control` | 8 | `out/repro/temporal-bystander/control/` | ran (8/8 seeds) | reproduced — simple 6/6 and heartbeat 2/2 completed in every seed | no FAIL checks |

**macOS arm64 (M3).** Armed simple loss 4/6 in seeds 1,2,6,7,8 and 3/6 in 3,4,5; control 8/8 complete.

## tasqueue-lost-job

**Claim.** A job for an unregistered task is destroyed without a trace.

**Thesis.** Six jobs, five complete, the sixth dispatched with no handler; the status stays `queued`; the failure, drop and queue counters stay zero. The check `unroutable_task_resolved` is expected to fail.

**Reported verdict.** reproduced. The cluster scenario repeats the thesis's run exactly: 6 submitted, 5 terminal, 1 vanished, status left at `queued`. The 50-job bench cell shows the same mechanism (49/50 complete, the unroutable job consumed into no bucket) and repeats its original record exactly.

| cell | seeds | evidence | outcome | numbers | findings |
|---|---:|---|---|---|---|
| `k8s-unknown-task` | 1 | `out/repro/tasqueue-lost-job/k8s-unknown-task/20261203T182220Z-run/run.log` | ran | reproduced — submitted=6 terminal=5 pending=0 vanished=1; stored status `queued`, stable 10 s (thesis the same) | — |
| `unroutable` | 1 | `out/repro/tasqueue-lost-job/unroutable/` | ran | reproduced — 49/50 complete; the unroutable job is in NO bucket (consumed and dropped); uses 50 jobs, not 6 | accounting 1/1 FAIL, unroutable_task_resolved 1/1 FAIL (expected), quiesced 1/1 FAIL |

**macOS arm64 (M3).** One job consumed into no bucket (49/50 resolve); the cell runs 50 jobs, not 6.

## temporal-no-trigger

**Claim.** Untriggered runs stay healthy at the base load and fall only above it.

**Thesis.** At 0.60 and 0.70, 0 of 9 runs fell; at 0.75, 4 of 9; at 0.80, 9 of 9. A run fell when all 16 slots filled and waiting work was still piling up at the end. Base world, bounded jitter, ignores cancellation, 195 s.

**Reported verdict.** matches — 0/9 fell at 0.60 and 0.70, 4/9 at 0.75 and 9/9 at 0.80; a fall is 16 slots in flight with work still queued at the end.

| cell | seeds | evidence | outcome | numbers | findings |
|---|---:|---|---|---|---|
| `base060` | 9 | `out/repro/temporal-no-trigger/base060/` | ran (9/9 seeds) | reproduced — 0/9 fell; served 1.000λ; peak in flight 12–13 | no FAIL checks |
| `base070` | 9 | `out/repro/temporal-no-trigger/base070/` | ran (9/9 seeds) | reproduced — 0/9 fell; served 1.000λ; peak in flight 14–15 | no FAIL checks |
| `base075` | 9 | `out/repro/temporal-no-trigger/base075/` | ran (9/9 seeds) | reproduced — 4/9 fell; served 0.118–1.000λ; peak in flight 14–16 | all_runs_finished 4/9, system_drained 4/9, no_execution_left_open 4/9 |
| `base080` | 9 | `out/repro/temporal-no-trigger/base080/` | ran (9/9 seeds) | reproduced — 9/9 fell; served 0.073–0.558λ; peak in flight 16 | all_runs_finished 9/9, system_drained 9/9, no_execution_left_open 9/9 |

**macOS arm64 (M3).** 0/9 fell at 0.60 and 0.70, 4/9 at 0.75, 9/9 at 0.80.

## godes-determinism

**Claim.** The same seed repeats its verdicts, at the level each bench claims.

**Thesis.** Verdicts are identical; the event evidence is identical for the benches that claim it; Temporal event counts stay within 1 %.

**Reported verdict.** matches — all three arms PASS; the etcd and raft fingerprints and event hashes are identical across 10 repeats, and Temporal event counts spread 0.00% against the 1% budget.

| cell | seeds | evidence | outcome | numbers | findings |
|---|---:|---|---|---|---|
| `etcd-10` | 1 | `out/determinism/etcd/` | ran | reproduced — PASS (10 repeats) | identical fingerprint; 2 arms stable, event hashes 1 of 10 each |
| `raft-10` | 1 | `out/determinism/raft/` | ran | reproduced — PASS (10 repeats) | identical fingerprint; 2 arms stable, event hashes 1 of 10 each |
| `temporal-10` | 1 | `out/determinism/temporal/` | ran | reproduced — PASS (10 repeats) | event counts spread 0.00% (budget 1.0%) |

**macOS arm64 (M3).** All three arms PASS; fingerprints e8a7219fc2e53e42 / ac04b9410fde4880 / 61655c7bc6c3fd06; Temporal spread 0.00 %.

