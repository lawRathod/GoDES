package etcd

import (
	"testing"
	"time"
)

// TestLatencyHistP99 pins the two properties the series relies on: the percentile is the 99th
// of the completed attempts (not the mean and not a cumulative value), and the window resets so
// one slow bucket cannot colour every later one.
func TestLatencyHistP99(t *testing.T) {
	var h latencyHist
	for i := 1; i <= 100; i++ {
		h.add(time.Duration(i) * 10 * time.Millisecond)
	}
	p, ok := h.p99()
	if !ok {
		t.Fatal("p99 on 100 completions reported no measurement")
	}
	if p != 990 {
		t.Errorf("p99 = %v ms, want 990 ms (the 99th of 10..1000 ms)", p)
	}
	if _, ok := h.p99(); ok {
		t.Error("the histogram was not drained: a second read still had a measurement")
	}
	h.add(2 * time.Second)
	if p, ok := h.p99(); !ok || p != 2000 {
		t.Errorf("p99 after the reset = %v (ok=%v), want the new window's 2000 ms", p, ok)
	}
	for i := 0; i < 5; i++ {
		h.add(time.Hour)
	}
	if p, ok := h.p99(); !ok || p != latencyBucketMs*(latencyBuckets-1) {
		t.Errorf("p99 of a very slow window = %v (ok=%v), want the final bucket %d", p, ok, latencyBucketMs*(latencyBuckets-1))
	}
}
