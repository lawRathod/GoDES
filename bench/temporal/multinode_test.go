//go:build integration && dstseam

package temporal

// The multi-node evaluation cells. Each is a committed sweep spec under
// bench/temporal/experiments/multinode; the test here owns the world and the
// fault schedule, and the spec pins the layout, the load and the seeds.
//
// The single-node layout stays the default: these tests force layout=multi on
// top of the spec's pins, so a missing pin fails the cell rather than silently
// measuring the two-node world.

import (
	"testing"
	"time"

	"github.com/lawRathod/GoDES/faults"
	"github.com/lawRathod/GoDES/runner"
)

// multiPins is the spec's pins with the layout forced. The spec states it too;
// this is the belt, because a cell that ran the old layout would answer a
// different question under the same name.
func multiPins(t *testing.T) *Pins {
	t.Helper()
	fixed, err := PinsFromEnv(runner.Getenv)
	if err != nil {
		t.Fatalf("%v", err)
	}
	layout := LayoutMulti
	fixed.Layout = &layout
	return &fixed
}

// wireMulti attaches the node declarations and the crash controls every
// multi-node cell needs. NodeControl is harmless for a cell with no crash: the
// runner only calls it when the schedule names a node fault.
func wireMulti(b runner.Bench[*System]) runner.Bench[*System] {
	b.NodeNames = multiNodeNames()
	b.NodeControl = func(s *System) map[string]runner.NodeControl { return s.nodeControls() }
	return b
}

// TestBenchMultiNode is the multi-node default cell: the same drawn world the
// single-node default runs, with one server per service on its own node.
func TestBenchMultiNode(t *testing.T) {
	runner.Run(t, wireMulti(benchFor("temporal-multi", multiPins(t))))
}

// TestBenchPartitionHistoryMatching drops history's writes to matching for
// fifteen virtual seconds inside the zombie storm's trigger window. History can
// still hear matching (matching's replies and polls arrive); matching cannot
// hear history's task adds. That is the directed direction the feature exists
// for, and the checks say whether a workflow was lost, an activity completed
// twice, or an execution stuck.
//
// The window opens at 40s, ten seconds into the trigger, so the service has
// admitted requests under the trigger before the partition: a cut at 30s would
// stop the very traffic the storm is about and leave the trigger inert.
func TestBenchPartitionHistoryMatching(t *testing.T) {
	b := wireMulti(zombieBench(t))
	b.Name = "temporal-partition-history-matching"
	b.Exp = "partition-history-matching"
	b.NodeFaults = []faults.Fault{{
		Site: faults.SiteWrite, Kind: faults.Drop,
		Node: nodeHistory, Peer: nodeMatching,
		Rate: 1000, Anchor: "drive", Start: 40 * time.Second, End: 55 * time.Second,
	}}
	runner.Run(t, b)
}

// TestBenchPartitionHistoryMatchingReset is the connection-level variant of
// the directed cut: at 40s history's established links to matching reset, so
// both ends see ECONNRESET and matching's next call is a fresh dial. The cut is
// one instant rather than a window; the checks ask whether the reconnect
// completes the work the partition cell says the drop loses.
func TestBenchPartitionHistoryMatchingReset(t *testing.T) {
	b := wireMulti(zombieBench(t))
	b.Name = "temporal-reset-history-matching"
	b.Exp = "reset-history-matching"
	b.NodeFaults = []faults.Fault{{
		Site: faults.SiteConn, Kind: faults.Reset,
		Node: nodeHistory, Peer: nodeMatching,
		Rate: 1000, Start: 40 * time.Second,
	}}
	runner.Run(t, b)
}

// TestBenchPartitionHistoryMatchingStall delays every write from history to
// matching by twenty virtual seconds during the same 40s-55s window. Unlike
// the drop variant the messages are not lost: they arrive after the service's
// task-add timeout and matching's polls drain them late. The cell asks whether
// late delivery duplicates an activity or leaves an execution stuck.
func TestBenchPartitionHistoryMatchingStall(t *testing.T) {
	b := wireMulti(zombieBench(t))
	b.Name = "temporal-stall-history-matching"
	b.Exp = "stall-history-matching"
	b.NodeFaults = []faults.Fault{{
		Site: faults.SiteWrite, Kind: faults.Delay,
		Node: nodeHistory, Peer: nodeMatching,
		Rate: 1000, Anchor: "drive", Offset: 20 * time.Second,
		Start: 40 * time.Second, End: 55 * time.Second,
	}}
	runner.Run(t, b)
}

// TestBenchCrashMatching kills the matching service's process at two seconds
// after the drive starts and brings a fresh one up three seconds later. The
// store is the shared embedded SQLite database, so the restarted service reads
// the same task-queue rows; the question is whether the crash loses a task,
// duplicates one, or leaves an execution unable to make progress.
func TestBenchCrashMatching(t *testing.T) {
	b := wireMulti(benchFor("temporal-crash-matching", multiPins(t)))
	b.Exp = "crash-matching"
	b.NodeFaults = []faults.Fault{{
		Site: faults.SiteNode, Kind: faults.CrashProcess,
		Node: nodeMatching, Rate: 1000, Anchor: "drive",
		Start: 2 * time.Second, End: 5 * time.Second,
	}}
	runner.Run(t, b)
}

// TestBenchPauseHistory freezes the history service for twenty virtual
// seconds, ten times the history.acquireShardInterval the spec pins (2s). No
// other history host exists in this layout, so static membership cannot move
// the shards; the cell measures what the pause does to in-flight work and
// whether history re-acquires its shards and drains when it thaws.
func TestBenchPauseHistory(t *testing.T) {
	b := wireMulti(benchFor("temporal-pause-history", multiPins(t)))
	b.Exp = "pause-history"
	b.NodeFaults = []faults.Fault{{
		Site: faults.SiteNode, Kind: faults.Pause,
		Node: nodeHistory, Rate: 1000, Anchor: "drive",
		Start: 5 * time.Second, End: 25 * time.Second,
	}}
	runner.Run(t, b)
}
