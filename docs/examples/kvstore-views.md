---
title: "What a run looks like"
description: "Screenshots of go tool godes view for the kvstore example: a clean run, the queue zombie with its control, the phase portrait, Details lanes, the retry threshold and race seed atlases, and a crash fault cell, with the command for each."
type: docs
weight: 2
---

`go tool godes view` turns a run record and its `timeline.ndjson` into one self-contained HTML page. The page loads no external scripts, fonts or images; it draws everything from the record and the timeline. Use it to see the offered load and goodput, where a run settles after a trigger, which check failed, and what each node was doing.

Run `view` with a record or run directory and it writes `view.html` beside the record; `-o` writes it elsewhere. Run it on a sweep root and it writes `atlas.html` and one `view.html` per run. Open the written file in a browser. The screenshots below come from `examples/kvstore` cells on main. Each caption says what to look at and what it shows, followed by the command that rebuilds the record and the view from the repository root. The commands write under `out/`, which is not tracked.

## A clean run

![Clean kvstore run story panel: offered and goodput stay together near 20 per second until the offer window closes at 20 s, backlog stays at 0 to 2, retries stay at zero, and p99 stays near 10 ms](/assets/kvstore-views/clean-run-story.webp)

Look at the story lanes first. Offered and goodput track each other near 20 per second until the offer window closes at 20 s, then both fall to zero. Backlog stays between 0 and 2 requests, retries and expired work stay at zero, and p99 stays near 10 ms with small spikes. The ten lanes are the kvstore bench's declared `Story` list. This run declares no burst or fault, so it has no window and no control to overlay.

```sh
go tool godes bench kvstore -seed 1 -run '^TestBenchClean$' \
  -record out/kvstore-views/clean
rec=$(find out/kvstore-views/clean -name record.json -print -quit)
go tool godes view "$rec" -o out/kvstore-views/clean.html
```

## The queue zombie with its burst control

![Queue zombie story panel with the fixed burst control overlaid: goodput falls to zero after the burst while applied stays at 100 per second, and queue depth, backlog and queue wait stay high](/assets/kvstore-views/queue-zombie-control.webp)

Look at the burst window at 8 to 10 s and the lanes after it. The armed run (solid) keeps applying work at 10 applies per 100 ms (100 per second), but its goodput falls to zero and stays there. The queue does not drain: queue depth climbs to about 2,800 and is still near 2,000 at the horizon, backlog peaks near 830, queue wait p99 rises to about 19 s, and p99 reaches about 5.9 s. The dashed control is the same 800-request burst with the bug off: its queue stays bounded at 16, expired work is zero, and goodput returns after the burst. Rate lanes use 5 s means; the line breaks through the burst because the branch scale clips the burst excursion and marks its peak in red. The armed `TestBenchQueue` cell fails `expired_work_bounded` and `goodput_recovers`, so its bench command exits 1; the view command still writes the page.

```sh
go tool godes bench kvstore -seed 1 -run '^TestBenchQueue$' \
  -record out/kvstore-views/queue
go tool godes bench kvstore -seed 1 -pin burst_requests=800 \
  -record out/kvstore-views/queue-control
queue=$(find out/kvstore-views/queue -name record.json -print -quit)
ctrl=$(find out/kvstore-views/queue-control -name record.json -print -quit)
go tool godes view "$queue" -control "$ctrl" \
  -o out/kvstore-views/queue.html
```

## The phase portrait for the pair

![Phase portrait for the queue zombie pair: the armed run's blue before branch follows the diagonal, the red burst is clipped off-chart, the orange after (stuck) branch sits at zero goodput, and the dashed grey control returns to the starting branch](/assets/kvstore-views/queue-phase-portrait.webp)

Look at the two paths after the burst. Before the burst the armed run (blue) is on the diagonal where goodput follows offered load. After the burst its after (stuck) path (orange) sits on the zero-goodput line while the offered load falls, so it never returns to the starting branch. The grey dashed control loops back toward the start after the burst. The burst excursion is clipped from the branch axes and marked at the top edge with its peak, 421 offered per second on 1 s means. The orange dot is placed at the view's last 30 s mean; because the run is only 30 s long that mean includes the pre-burst baseline, so read the zero-goodput after branch rather than the dot's height.

```sh
go tool godes bench kvstore -seed 1 -run '^TestBenchQueue$' \
  -record out/kvstore-views/queue
go tool godes bench kvstore -seed 1 -pin burst_requests=800 \
  -record out/kvstore-views/queue-control
queue=$(find out/kvstore-views/queue -name record.json -print -quit)
ctrl=$(find out/kvstore-views/queue-control -name record.json -print -quit)
go tool godes view "$queue" -control "$ctrl" \
  -o out/kvstore-views/queue.html
```

## Per-node lanes in Details

![Queue run Details lanes at 12.5 s: readout shows 7.02 ms CPU, 69 messages, 5,249 bytes, runnable max 20 and 306 blocked goroutines, above per-node CPU, blocked-by-reason and network lanes with a vertical cursor at 12.5 s](/assets/kvstore-views/details-lanes.webp)

Open Details and click the timeline at 12.5 s. The readout gives the totals at the cursor: 7.02 ms CPU, 69 messages, 5,249 bytes, a runnable maximum of 20, 306 blocked goroutines (chan 5, select 284, mutex 1, net 14, timer 2), and 327 timers fired. Below it, each node and the harness process has a CPU band, a stack of goroutines waiting by reason, and a network line; the dark line is the runnable maximum. The shaded band at 8 to 10 s is the burst window and the vertical line is the cursor. The control's lanes are the faint dashed traces.

```sh
go tool godes bench kvstore -seed 1 -run '^TestBenchQueue$' \
  -record out/kvstore-views/queue
go tool godes bench kvstore -seed 1 -pin burst_requests=800 \
  -record out/kvstore-views/queue-control
queue=$(find out/kvstore-views/queue -name record.json -print -quit)
ctrl=$(find out/kvstore-views/queue-control -name record.json -print -quit)
go tool godes view "$queue" -control "$ctrl" \
  -o out/kvstore-views/queue.html
```

![Animated scrub through the queue Details timeline from 4 s to 16 s: the cursor line moves across the lanes and the readout changes from 3.61 ms CPU and 8 messages to 5.6 ms CPU and 55 messages, passing through the burst window](/assets/kvstore-views/details-scrub.gif)

The same Details view with the cursor clicked along the timeline at 4, 6, 8, 8.5, 9, 9.5, 10, 11, 12, 13, 14 and 16 s. The vertical line and the readout follow the pointer. The readout changes through the burst, and the blocked stack on n1 grows during the burst and shrinks after it.

```sh
go tool godes bench kvstore -seed 1 -run '^TestBenchQueue$' \
  -record out/kvstore-views/queue
go tool godes bench kvstore -seed 1 -pin burst_requests=800 \
  -record out/kvstore-views/queue-control
queue=$(find out/kvstore-views/queue -name record.json -print -quit)
ctrl=$(find out/kvstore-views/queue-control -name record.json -print -quit)
go tool godes view "$queue" -control "$ctrl" \
  -o out/kvstore-views/queue.html
```

## The retry-burst threshold atlas

![Retry-burst threshold atlas: seeds 1 to 3 as rows and burst_requests 0, 100, 200, 300, 500, 800, 1200 as columns; 0 and 100 are green recovered, 200 to 500 are amber late, and 800 and 1200 are red stuck with the queue still full at the horizon](/assets/kvstore-views/retry-threshold-atlas.webp)

Each row is a seed and each column is a `burst_requests` value, the sweep axis. Across all three seeds, burst sizes 0 and 100 recover (green), 200, 300 and 500 return but fail the recovery window (amber, late), and 800 and 1200 leave the apply queue full at the horizon (red, stuck). The cell text gives the reason the atlas chose the colour. Clicking a cell opens that run's view.

```sh
go tool godes sweep -spec examples/kvstore/experiments/threshold.json
go tool godes view out/kvstore-threshold
```

## The race seed-sweep atlas

![Race seed-sweep atlas: seeds 1 to 10 as rows and bug_race false and true as columns; all cells are green recovered except seed 5 with bug_race true, which is a purple failed check for requests_resolved with one doubled outcome](/assets/kvstore-views/race-seed-atlas.webp)

Rows are seeds 1 to 10 and columns are the `bug_race` pin off (`FALSE`) and on (`TRUE`). Every control and every race seed except seed 5 is green. Seed 5 with the pin on is purple: `requests_resolved` failed with one request producing two outcomes (`offered=426 settled=425 in_flight=0 doubled=1 lost=0`). Click the cell to open the seed 5 view, or replay its record with `go tool godes replay`.

```sh
go tool godes sweep -spec examples/kvstore/experiments/race-seeds.json
go tool godes view out/kvstore-race-seeds
```

## A fault cell: the directory fsync crash

![Crash cell Details timeline: a pale red crash.host window from 2.0 to 2.4 s spans all nodes, with a crash diamond and restart dot in the events row, and per-node CPU, blocked and network lanes showing the stop and restart](/assets/kvstore-views/crash-fault-window.webp)

Open Details on the armed `TestBenchCrash` record. The pale red band from 2.0 s to 2.4 s is the `crash.host` window. The diamond and dot in the events row mark the crash and the restart, and the nodes' CPU bands drop to zero during the window. The per-node blocked stacks and network lines show the restart, and the event list below the lanes names the window.

```sh
go tool godes bench kvstore -seed 1 -run '^TestBenchCrash$' \
  -record out/kvstore-views/crash
rec=$(find out/kvstore-views/crash -name record.json \
  -exec jq -r 'select(.arm=="armed") | input_filename' {} + | head -1)
go tool godes view "$rec" -o out/kvstore-views/crash.html
```

![Checks table for the crash cell: acked_writes_survive is FAIL with 407 acknowledged writes, 0 verified and 16 missing; fault_delivered_the_dose passes with 3 declared, 3 reached and 3 fired; the other checks pass or are NA](/assets/kvstore-views/crash-checks.webp)

The same view's Checks table names the failing check. `acked_writes_survive` fails: 407 writes were acknowledged, none of the checked keys survived the crash and restart, and 16 keys are missing from the fresh log. `fault_delivered_the_dose` passes with 3 declared, 3 reached and 3 fired; the other checks pass or return NA where the arm has no evidence.

```sh
go tool godes bench kvstore -seed 1 -run '^TestBenchCrash$' \
  -record out/kvstore-views/crash
rec=$(find out/kvstore-views/crash -name record.json \
  -exec jq -r 'select(.arm=="armed") | input_filename' {} + | head -1)
go tool godes view "$rec" -o out/kvstore-views/crash.html
```
