// Package kvstore is the GoDES tour: a three-node replicated key-value store
// over TCP, a bounded FIFO apply queue with a fixed worker pool, a
// lease-elected leader, a write-ahead log on each node's mounted simulated
// disk, and an open-loop client with retries and per-request deadlines.
// Everything is the Go standard library. The system is small on purpose; the point is to show what
// a GoDES bench declares and what each control exposes.
//
// # Run it
//
// From the checkout:
//
//	go tool godes bench kvstore -seed 1
//	go tool godes bench kvstore -seed 1 -record out/kvstore/clean
//	go tool godes test ./examples/kvstore -run '^TestGodes$'
//
// The first command runs the clean control. A plain `go test ./examples/kvstore`
// runs the unit tests and the checks' failing controls; the bench and the
// godes.Run variant are behind the dstseam tag and are built by the commands
// above.
//
// # The five planted bugs
//
// Every bug is off by default. A pin is the whole switch; the fault or the
// burst named beside it is the scenario that makes the pin observable. The
// durability, lease, retry and queue commands fail exactly the check named in
// parentheses; the race is a documented negative result, not a PCT-only claim.
//
// Durability: a new log file's directory entry is never synced.
//
//	go tool godes bench kvstore -seed 1 -pin bug_dir_fsync=true -pin fault=crash -run '^TestBench$'
//
// (acked_writes_survive). The same cell as the dedicated entry point:
//
//	go tool godes bench kvstore -seed 1 -run '^TestBenchCrash$'
//
// Lease: the leader trusts a wall-clock deadline instead of its monotonic
// lease, so a forward clock step on n2 lets it win an election while n1 is
// still serving.
//
//	go tool godes bench kvstore -seed 1 -pin bug_lease_clock=true -pin fault=clock -run '^TestBench$'
//
// (single_leader). Dedicated entry point:
//
//	go tool godes bench kvstore -seed 1 -run '^TestBenchClock$'
//
// Retries: no backoff. An overload burst turns retries into stale work that
// keeps the apply queue full after the burst ends.
//
//	go tool godes bench kvstore -seed 1 -pin bug_retry_backoff=true -pin burst_requests=100 -run '^TestBench$'
//
// (goodput_recovers). Dedicated entry point:
//
//	go tool godes bench kvstore -seed 1 -run '^TestBenchStorm$'
//
// Zombie queue: the apply workers keep requests whose client deadline has
// passed and the admission queue is effectively unbounded, so a burst's stale
// work keeps the workers busy while goodput collapses.
//
//	go tool godes bench kvstore -seed 1 -pin bug_queue_zombie=true -pin burst_requests=800 -run '^TestBench$'
//
// (expired_work_bounded and goodput_recovers). Dedicated entry point:
//
//	go tool godes bench kvstore -seed 1 -run '^TestBenchQueue$'
//
// Race: an unlocked check-then-act on a request's terminal outcome. This is a
// seed-exploration demo, not a PCT demo. FIFO over seeds 1-10 finds seed 5;
// pct:2 with 2,000,000 steps did not find it in 100 seeds. The check retains
// its unit failing control.
//
//	go tool godes sweep -spec examples/kvstore/experiments/race-seeds.json
//	go tool godes view out/kvstore-race-seeds
//	rec=$(find out/kvstore-race-seeds -path '*-s5/record.json' -print -quit)
//	go tool godes replay "$rec"
//
// (requests_resolved). Dedicated bench entry point:
//
//	go tool godes bench kvstore -seed 1 -pin bug_race=true -run '^TestBench$'
//
// # The tour
//
// The tour spec runs each bug clean and armed, under fifo and pct:2, for seeds
// 1 through 3. The threshold spec is the no-backoff retry bug alone and is
// monotonic: low bursts recover, middle bursts are late, high bursts stick. The
// queue's capacity, worker count and deadline are a separate queue atlas so they
// do not break the retry threshold. The world is 30 virtual seconds, with the
// baseline to 8s, the burst at 8-10s and the rest of the run after it:
//
//	go tool godes sweep -spec examples/kvstore/experiments/tour.json
//	go tool godes sweep -spec examples/kvstore/experiments/threshold.json
//	go tool godes sweep -spec examples/kvstore/experiments/queue-threshold.json
//	go tool godes view out/kvstore-tour
//	go tool godes view out/kvstore-threshold
//	go tool godes view out/kvstore-queue-threshold
//
// `godes view` on a sweep root writes atlas.html and atlas.json: one cell per
// world, coloured by outcome, linking to the run that produced it.
//
// The story lanes are offered, goodput, backlog, retries, queue_depth,
// queue_wait_p99_ms, expired_work, applied, p99_ms and leader. The sampler
// starts at t=0 and every lane covers the full 30s run; the queue bug's
// applied lane stays high while goodput goes to zero.
//
// Shrink and replay one failing record:
//
//	go tool godes bench kvstore -seed 1 -run '^TestBenchClock$' -pin fault=clock -record out/kvstore/clock
//	rec=$(find out/kvstore/clock -name record.json -print -quit)
//	go tool godes shrink "$rec"
//	go tool godes replay "$(dirname "$rec")/shrunk/record.json"
//
// The shrink keeps the check that failed and searches only the fault schedule,
// so the accepted record is a smaller clock step that still makes two leaders
// overlap. Replay reruns it and compares the fingerprint and trace.
//
// # What to read
//
// config.go is the world and its pins. store.go is the log, RPCs, election,
// queue and apply pool. client.go is the open-loop load, deadlines and retry
// policy. checks.go turns the run's evidence into the five verdicts; NA means
// no evidence, not a pass.
// bench_test.go is the bench declaration; godes_test.go is the same system
// through godes.Run. checks_test.go gives every check a failing control.
package kvstore
