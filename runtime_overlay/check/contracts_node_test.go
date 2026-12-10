//go:build dstseed

package overlaycheck

import (
	"testing"
	"testing/synctest"
)

// TestContractNodeInheritance proves newproc1 copies the parent's node to every
// child: one label covers a spawn chain, not only the goroutine that set it.
func TestContractNodeInheritance(t *testing.T) {
	declareContract(t, "hooks/runtime/proc.hook:131")

	synctest.Test(t, func(t *testing.T) {
		type chain struct{ parent, child, grandchild uint32 }
		got := make(chan chain, 1)
		go func() {
			dstNodeSet(3)
			parent := dstNodeGet()
			go func() {
				child := dstNodeGet()
				go func() { got <- chain{parent, child, dstNodeGet()} }()
			}()
		}()
		c := <-got
		if c.parent != 3 || c.child != 3 || c.grandchild != 3 {
			t.Fatalf("three spawn levels report nodes %d/%d/%d, want 3/3/3: the label did not reach every child",
				c.parent, c.child, c.grandchild)
		}
	})
}

// TestContractNodeSiblings proves a label is per goroutine: two goroutines that
// label themselves differently keep different nodes, and each one's child
// follows its own parent rather than a process-wide value.
func TestContractNodeSiblings(t *testing.T) {
	declareContract(t, "hooks/runtime/proc.hook:131")

	synctest.Test(t, func(t *testing.T) {
		type branch struct{ self, child uint32 }
		got := make(chan branch, 2)
		for _, index := range []uint32{1, 2} {
			index := index
			go func() {
				dstNodeSet(index)
				self := dstNodeGet()
				ch := make(chan uint32, 1)
				go func() { ch <- dstNodeGet() }()
				got <- branch{self, <-ch}
			}()
		}
		a, b := <-got, <-got
		if a.self == b.self {
			t.Fatalf("two sibling nodes both report node %d: the label is process-wide", a.self)
		}
		if a.child != a.self || b.child != b.self {
			t.Fatalf("children report %d/%d, want their parents' %d/%d: inheritance crosses sibling nodes",
				a.child, b.child, a.self, b.self)
		}
		if (a.self != 1 || b.self != 2) && (a.self != 2 || b.self != 1) {
			t.Fatalf("sibling nodes report %d and %d, want 1 and 2", a.self, b.self)
		}
	})

	// A label is identity, not a decision input: setting one changes neither
	// the goroutine's seed nor any draw made from it.
	dstSetSeed(42)
	actor := dstActor()
	want := decisionValue(actor, 1, 0)
	dstNodeSet(9)
	defer dstNodeSet(0)
	if got := dstActor(); got != actor {
		t.Fatalf("dstNodeSet changed the goroutine's seed from %#x to %#x", actor, got)
	}
	if got := decisionValue(actor, 1, 0); got != want {
		t.Fatalf("dstNodeSet changed the first draw from %#x to %#x", want, got)
	}
}

// TestContractNodeUnlabelled proves the default: a goroutine that was never
// placed in a node is node 0, and so are the goroutines it starts.
func TestContractNodeUnlabelled(t *testing.T) {
	declareContract(t, "hooks/runtime/proc.hook:131")

	synctest.Test(t, func(t *testing.T) {
		if got := dstNodeGet(); got != 0 {
			t.Fatalf("the test goroutine reports node %d, want the unlabelled 0", got)
		}
		ch := make(chan uint32, 1)
		go func() { ch <- dstNodeGet() }()
		if got := <-ch; got != 0 {
			t.Fatalf("a child of an unlabelled goroutine reports node %d, want 0", got)
		}
	})
}
