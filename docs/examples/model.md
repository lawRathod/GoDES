---
description: "The retry-storm example model: the exact output table, how to read each column, byte-identical replay of one seed, and one-constant variations with their real results."
---

# Example: a retry storm

A client sends requests to a server with three slots. Service time is lognormal around 40 ms; for
600 ms it is four times slower. Each attempt has a 150 ms deadline and each request gets two
attempts. When a deadline fires after a slot was granted, the server keeps working: the client has
gone, but the work still holds a slot and a retry joins the same queue. That is how a 600 ms
slowdown becomes a 1000 ms one.

This is the model built step by step in [Path 1](../get-started/model.md). For the vocabulary, read
the [DES primer](../learn/des-primer.md); for the engine, [How GoDES works](../learn/how-it-works.md).

## What it models

```mermaid
flowchart LR
  A["client process<br/>Exp(20 ms) arrivals"] -->|"attempt<br/>150 ms deadline"| Q["queue<br/>FIFO"]
  Q -->|"slot granted"| S["server<br/>3 slots"]
  S -->|"Lognormal 40 ms<br/>×4 in 3000–3600"| R["response"]
  Q -->|"queued > 150 ms"| T["timeout"]
  S -.->|"deadline passed"| T
  T -->|"retry after 10 ms<br/>at most 2 attempts"| Q
  S -.->|"abandoned work<br/>still holds a slot"| W["wasted capacity"]
  R --> M["latency, busy, queue"]
  W --> M
```

*Diagram, as text:* a client process sends attempts with exponential arrivals (mean 20 ms) and a 150 ms deadline into a FIFO queue. A granted slot goes to a server with 3 slots, whose service time is lognormal (median 40 ms, multiplied by 4 between 3000 and 3600 ms). A response feeds the latency, busy and queue measures. An attempt queued longer than 150 ms, or one whose deadline passes during service, times out and retries after 10 ms, at most 2 attempts. Work abandoned by a timed-out client still holds its slot, which counts as wasted capacity.

The run is 5000 model ms, reported in four windows: before the slowdown (0–3000), during it
(3000–3600), just after it (3600–4000), and settled (4000–5000).

## Run it

Go 1.27.3 and a checkout are assumed ([Install and check](../get-started/install.md)). From the repository
root:

```sh
go run ./examples/retry-storm
```

The full program is
[`examples/retry-storm/main.go`](https://github.com/lawRathod/GoDES/blob/main/examples/retry-storm/main.go),
about 200 lines in the root module. It has no `go.mod` of its own and needs no scratch module. The
constants at the top are the whole experiment: seed, window bounds, capacity, service time,
deadline, attempts, backoff and slowdown.

## Output

```console
$ go run ./examples/retry-storm
window        busy%  queue  timeout  retry  abandoned
    0- 3000     76   0.54        0      0          0
 3000- 3600    100  13.69       50     31          9
 3600- 4000    100   6.23       17      4          8
 4000- 5000     63   0.15        0      0          0

requests=251 ok=219 failed=32 in-flight=0
retries=35 timeouts=67 abandoned=17
latency ms: mean=58.7 p50=51 p95=114 max=304
server: capacity=3 contention=0.61 busy=78%
```

## Reading the table

- **window** — the model-time bounds. The labels are generated from the constants, so changing
  `slowStart` moves both the label and the accounting.
- **busy%** — held slot-ms divided by `capacity × window ms`. It counts work nobody is waiting for,
  so 100% busy does not mean 100% useful.
- **queue** — the time-average number of attempts waiting for a slot.
- **timeout** — attempts that hit the 150 ms deadline. This counts attempts, not requests.
- **retry** — timed-out attempts that were not the last one. Each schedules another attempt 10 ms
  later; the difference between `timeout` and `retry` is the requests that failed on attempt 2.
- **abandoned** — service completions whose client had already given up. The slot was held, and the
  result was not used.

The summary repeats the run as totals. `requests=251 ok=219 failed=32 in-flight=0`: every request
is accounted for. `latency` is measured from request creation, not attempt start, so it includes
queueing and can exceed the 150 ms attempt budget. `contention=0.61` is the fraction of slot
acquisitions that had to queue; `busy=78%` is the whole-run figure.

The shape is the point. The first window is comfortable: 76% busy, no timeouts. The slowdown fills
the queue to 13.7 waiters and produces 50 timeouts, 31 retries and 9 abandoned completions. The
third window is the consequence: the slowdown has ended, but all three slots are still busy and the
queue is still 6.2. Only the fourth window drains.

## Same seed, same bytes

```console
$ go build -o retry-storm ./examples/retry-storm
$ ./retry-storm > run1.txt && ./retry-storm > run2.txt
$ diff run1.txt run2.txt && echo identical
identical
$ sha256sum run1.txt run2.txt
d7351abc294df777f143f17c6a0f02659e58031f90428cdefc11ca7743e26a56  run1.txt
d7351abc294df777f143f17c6a0f02659e58031f90428cdefc11ca7743e26a56  run2.txt
```

Both files are 434 bytes. The seed fixes each named substream, the event heap orders by time and
insertion, and `FIFOPolicy` breaks ties; no map iteration or wall clock is involved. Changing the
seed changes the run. Adding a draw to `arrivals` shifts every later arrival; adding a draw to
`service` changes service times and leaves the arrival schedule alone.

## Counterfactual: one attempt

Set `maxAttempts = 1` in `examples/retry-storm/main.go` and rerun. `retry` becomes 0 by
construction, and the same seed gives:

```console
window        busy%  queue  timeout  retry  abandoned
    0- 3000     76   0.54        0      0          0
 3000- 3600    100   7.22       31      0          9
 3600- 4000     79   0.78        3      0          3
 4000- 5000     63   0.13        0      0          0

requests=251 ok=217 failed=34 in-flight=0
retries=0 timeouts=34 abandoned=12
latency ms: mean=51.8 p50=49 p95=86 max=124
server: capacity=3 contention=0.53 busy=76%
```

Without retries, two more requests fail (34 against 32) and mean latency is lower because no request
waits for a second attempt. The third window changes most: 79% busy and a queue of 0.78 instead of
100% and 6.23. The retries buy two successes, and they also hold every slot for another 400 ms after
the slowdown ends.

## Things to try

Change one constant in `examples/retry-storm/main.go` and rerun. These are real runs, not estimates.

### Four slots

`capacity = 4`:

```console
window        busy%  queue  timeout  retry  abandoned
    0- 3000     58   0.11        0      0          0
 3000- 3600     93  11.45       42     27         10
 3600- 4000     88   4.15       16      4         11
 4000- 5000     45   0.01        0      0          0

requests=251 ok=223 failed=27 in-flight=1
retries=31 timeouts=58 abandoned=21
latency ms: mean=51.0 p50=44 p95=82 max=295
server: capacity=4 contention=0.35 busy=62%
```

One extra slot absorbs much of the slowdown, but not all of it: the queue still reaches 11.5 and
the third window is 88% busy. One request is still in flight when the run ends, so 251 = 223 + 27 +
1.

### A longer backoff

`retryBackoff = 50`:

```console
window        busy%  queue  timeout  retry  abandoned
    0- 3000     76   0.54        0      0          0
 3000- 3600    100  12.90       48     31          9
 3600- 4000    100   8.32       24      7         15
 4000- 5000     70   1.00        1      0          1

requests=251 ok=216 failed=35 in-flight=0
retries=38 timeouts=73 abandoned=25
latency ms: mean=62.4 p50=52 p95=132 max=347
server: capacity=3 contention=0.66 busy=79%
```

A longer backoff is worse at this seed: 35 failures instead of 32, 25 abandoned completions instead
of 17, and a fuller queue in the third window. Retries arrive later, so more of them land after the
slowdown and extend the drain.

### A milder slowdown

`slowFactor = 2.0`:

```console
window        busy%  queue  timeout  retry  abandoned
    0- 3000     76   0.54        0      0          0
 3000- 3600    100  11.32       38     25         14
 3600- 4000    100   8.38       24     10         20
 4000- 5000    100   9.77       66     35         57

requests=251 ok=183 failed=58 in-flight=10
retries=70 timeouts=128 abandoned=91
latency ms: mean=69.3 p50=53 p95=146 max=304
server: capacity=3 contention=0.75 busy=85%
```

The milder slowdown is worse in this run: 183 successes instead of 219, 91 abandoned completions,
and a final window that never drains. The result is not monotone in the slowdown factor, because
service time and the 150 ms deadline interact; this is the kind of effect a model is good at
showing cheaply.

## Where next

- [Path 2: run a real Go service](../get-started/bench.md) when the question is about your own
  code rather than a mechanism.
- [Example bench](bench.md) for a bench that drives a real service in a synctest bubble.
- [Limits](../learn/limits.md) for what a model run does not claim about a production system.
