//go:build dstseam

package conformance

import (
	"net"
	"strings"
	"testing"
	"time"

	godes "github.com/lawRathod/GoDES"
	"github.com/lawRathod/GoDES/faults"
)

// simEnv runs a case's goroutines on one simulated node with its own mount.
type simEnv struct {
	w    *godes.World
	node string
	root string
	goNode
}

func (e *simEnv) Dir() string { return e.root }
func (e *simEnv) Node(name string, fn func()) {
	e.wg.Add(1)
	e.w.Node(name, godes.NodeOptions{}, func() {
		defer e.wg.Done()
		fn()
	})
}
func (e *simEnv) Wait() { e.wait() }
func (e *simEnv) FailingSyncs() bool {
	return e.node == "fs-fault"
}

// Reset is the simulated transport's RST: both ends report ECONNRESET.
func (e *simEnv) Reset(c net.Conn) {
	if r, ok := c.(interface{ Reset() }); ok {
		r.Reset()
		return
	}
	_ = c.Close()
}

type simHarness struct {
	w *godes.World
}

// runCase runs one body on a node named for the case, with the node's own
// simulated disk. It waits for the body and every node it started.
func (h *simHarness) runCase(c Case) []string {
	node := c.Node
	if node == "" {
		node = "case-" + strings.NewReplacer("/", "-", " ", "-").Replace(c.Name)
	}
	done := make(chan []string, 1)
	h.w.Node(node, godes.NodeOptions{}, func() {
		defer func() {
			if r := recover(); r != nil {
				done <- []string{Fact("panic", r)}
			}
		}()
		root, err := h.w.Mount(node)
		if err != nil {
			done <- []string{Fact("mount", Kind(err))}
			return
		}
		env := &simEnv{w: h.w, node: node, root: root}
		facts := c.Run(env)
		env.Wait()
		done <- facts
	})
	return <-done
}

// TestSimConformance is the godes.Run half of the suite. It runs the bodies
// from the same table as TestHostConformance against the simulated transport,
// a node mount and the bubble's virtual clock.
func TestSimConformance(t *testing.T) {
	checkCases(t, Cases)
	godes.Run(t, godes.Options{
		Seeds:     []int64{1},
		Budget:    2 * time.Minute,
		NodeNames: []string{"fs-fault"},
		NodeFaults: []faults.Fault{{
			Site: faults.SiteDisk,
			Kind: faults.Fail,
			Key:  "fsync",
			Node: "fs-fault",
			Rate: 1000,
		}},
	}, func(w *godes.World) {
		h := &simHarness{w: w}
		for _, c := range Cases {
			got := h.runCase(c)
			checkTranscript(w.T(), c, Simulation, got)
		}
	})
}
