// Package workerpool is the tutorial bench: a bounded worker pool with a queue, a per-job retry
// budget, and a failure every FailEvery-th job, hosted inside a testing/synctest bubble.
//
// It is deliberately the smallest complete bench. It declares no network (there are no sockets)
// and no armed arm by default (Faults is false; name a profile with -faults to arm one). Its one
// measurement is queue_depth, sampled where the run already changes it and declared as a count.
// It claims Determinism, so it must be built with -tags dstseam and run through the runner, which
// is what runs a seed's quiet arm twice and compares the fingerprints.
//
// Run it from the checkout with:
//
//	go tool godes bench ./examples/workerpool -seed 1
//	go tool godes bench ./examples/workerpool -seed 1 -faults degraded -record out/workerpool
//
// It does not claim network behaviour, wall-clock time, or a stable completion order: the
// envelope carries each job's attempt count and outcome, never the order jobs finished.
package workerpool
