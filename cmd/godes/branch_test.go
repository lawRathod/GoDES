package main

import (
	"strings"
	"testing"
)

// traceOf is a fully retained trace whose event i has goroutine goids[i].
func traceOf(goids ...uint64) traceFile {
	f := traceFile{eventsN: uint64(len(goids)), prefix: uint64(len(goids)), tailFrom: uint64(len(goids)), hasHeader: true}
	for i, g := range goids {
		f.events = append(f.events, traceEvent{Index: uint64(i), Kind: 2, Actor: 7, Goid: g})
	}
	return f
}

// The moment at N keeps events 0..N-1: a difference at N-1 is a broken
// prefix and must be refused, one at N is the branch working.
func TestBranchPrefixBoundary(t *testing.T) {
	parent := traceOf(1, 2, 3, 4, 5, 6)

	if _, err := branchPrefix(parent, traceOf(1, 2, 3, 9, 5, 6), 4); err == nil || !strings.Contains(err.Error(), "diverges at event 3") {
		t.Fatalf("a difference at event 3 under a moment at 4: err=%v, want the prefix refused at event 3", err)
	}

	res, err := branchPrefix(parent, traceOf(1, 2, 3, 4, 9, 6), 4)
	if err != nil {
		t.Fatalf("a difference at the moment itself was refused: %v", err)
	}
	if !strings.Contains(res.suffix, "at event 4, 0 after the moment") {
		t.Fatalf("suffix %q, want the divergence at event 4", res.suffix)
	}
	if !strings.Contains(res.verified, "4 of the 4 events") {
		t.Fatalf("verified %q, want all 4 prefix events compared", res.verified)
	}

	if _, err := branchPrefix(parent, traceOf(1, 2, 3), 4); err == nil || !strings.Contains(err.Error(), "never reached its moment") {
		t.Fatalf("a branch shorter than its moment: err=%v, want a refusal", err)
	}
}

// Past the verbatim prefix only the rolling tail is retained, so a differing
// tail event is not where the branch left: the first differing checkpoint is.
func TestBranchSuffixPastThePrefix(t *testing.T) {
	window := func(f traceFile, hashes ...uint64) traceFile {
		f.prefix, f.tailFrom = 4, 8
		var kept []traceEvent
		for _, e := range f.events {
			if f.retains(e.Index) {
				kept = append(kept, e)
			}
		}
		f.events = kept
		for i, h := range hashes {
			f.checks = append(f.checks, traceCheck{End: uint64(2 + 4*i), Hash: h})
		}
		return f
	}
	parent := window(traceOf(1, 2, 3, 4, 5, 6, 7, 8, 9, 10), 100, 200, 300)
	branch := window(traceOf(1, 2, 3, 4, 5, 60, 70, 80, 90, 100), 100, 201, 301)
	res, err := branchPrefix(parent, branch, 3)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(res.suffix, "in events (2, 6]") {
		t.Fatalf("suffix %q, want the first differing checkpoint (2, 6], not the tail event at 8", res.suffix)
	}
}
