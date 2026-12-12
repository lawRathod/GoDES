package etcd

import (
	"context"
	"fmt"
	"syscall"
	"testing"
	"time"

	"github.com/lawRathod/GoDES/runner"
)

func TestPeerDownExperiment(t *testing.T) {
	if runner.Getenv("GODES_EXPERIMENT") != "peerdown" {
		t.Skip("experiment driver: set GODES_EXPERIMENT=peerdown (it prints a table, it asserts nothing)")
	}
	watch := time.Duration(envInt("DST_DOWN", 2000)) * time.Millisecond

	members := buildCluster(t, clusterCfg{N: 1}) // real loopback, real time: no seam is installed here
	defer func() {
		for _, m := range members {
			m.stop()
		}
	}()

	leader := waitLeader(t, members, 20*time.Second)
	if leader == nil {
		t.Fatalf("no leader with two members up")
	}
	ctx := context.Background()
	if _, err := leader.cli.Put(ctx, "k", "v"); err != nil {
		t.Fatalf("a two-member cluster could not accept a write: %v", err)
	}
	fmt.Printf("PEERDOWN leader=%s up=2\n", leader.name)

	// Baseline: both members healthy, nothing to do.
	base := cpuMillis()
	time.Sleep(500 * time.Millisecond)
	baseCPU := cpuMillis() - base

	// Kill the NON-leader: the survivor is the one whose peer is now refusing connections.
	var victim *clusterMember
	for _, m := range members {
		if m != leader {
			victim = m
		}
	}
	victim.e.Close()
	victim.e = nil // stop() must not close it again (embed's Close is not re-entrant on the server channel)
	cpuBefore := cpuMillis()
	start := time.Now()
	time.Sleep(watch)
	downCPU := cpuMillis() - cpuBefore
	elapsed := time.Since(start)

	// A second window, so a first-window burst (raft's own retry after losing the peer) is separated from
	// a steady state.
	cpuBefore2 := cpuMillis()
	time.Sleep(watch)
	downCPU2 := cpuMillis() - cpuBefore2

	fmt.Printf("PEERDOWN baseline_cpu_ms=%d over 500ms (%.1f%% of a core)\n", baseCPU, 100*float64(baseCPU)/500)
	fmt.Printf("PEERDOWN down_cpu_ms=%d over %dms (%.1f%% of a core)\n", downCPU, elapsed.Milliseconds(),
		100*float64(downCPU)/float64(elapsed.Milliseconds()))
	fmt.Printf("PEERDOWN down_cpu2_ms=%d over %dms (%.1f%% of a core)\n", downCPU2, watch.Milliseconds(),
		100*float64(downCPU2)/float64(watch.Milliseconds()))
	if st := leader.status(); st != nil {
		fmt.Printf("PEERDOWN survivor term=%d leader=%d raft=%d applied=%d\n",
			st.RaftTerm, st.Leader, st.RaftIndex, st.RaftAppliedIndex)
	}
}

// cpuMillis is this process's consumed CPU in milliseconds (user + system), the witness that needs no
// cooperation from the target.
func cpuMillis() int64 {
	var ru syscall.Rusage
	if err := syscall.Getrusage(syscall.RUSAGE_SELF, &ru); err != nil {
		return 0
	}
	return ru.Utime.Sec*1000 + int64(ru.Utime.Usec)/1000 + ru.Stime.Sec*1000 + int64(ru.Stime.Usec)/1000
}
