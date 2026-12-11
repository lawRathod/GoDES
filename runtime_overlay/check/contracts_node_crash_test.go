//go:build dstseed

package overlaycheck

import (
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/lawRathod/GoDES/faults"
	"github.com/lawRathod/GoDES/runner"
)

// nodeCrashSystem is a one-node echo server plus a peer. It records when the
// crash's stop and the window's restart ran, what the peer saw, and what the
// node's disk held after the restart.
type nodeCrashSystem struct {
	env   runner.Env
	kind  faults.Kind
	start time.Time
	dir   string
	file  string
	addr  string
	ln    net.Listener
	peer  net.Conn

	stopAt  time.Duration
	startAt time.Duration
	peerErr error
	peerAt  time.Duration
	disk    string
	checks  []runner.Verdict
}

const nodeCrashEcho = "echo"

// nodeFaultSink, when set, receives each armed arm's canonical verdict text.
// The determinism contract's child process uses it to print one comparable
// line without depending on go test's log formatting.
var nodeFaultSink func(string)

func emitNodeFault(line string) {
	if nodeFaultSink != nil {
		nodeFaultSink(line)
	}
}

func nodeCrashBench(kind faults.Kind, wantDisk string, wantReset bool) runner.Bench[*nodeCrashSystem] {
	name := "node-" + strings.ReplaceAll(string(kind), ".", "-")
	return runner.Bench[*nodeCrashSystem]{
		Name:        name,
		Seeds:       []int64{1},
		Budget:      30 * time.Second,
		RequiresNet: true,
		// The window is anchored at Drive, so Build's virtual time does not
		// decide when it opens. It opens 20ms after the mark and closes 100ms
		// later.
		NodeNames: []string{"n1", "n2"},
		NodeFaults: []faults.Fault{{
			Site: faults.SiteNode, Kind: kind, Node: "n1",
			Rate: 1000, Anchor: "arm", Start: 20 * time.Millisecond, End: 120 * time.Millisecond,
		}},
		SamplesNote: "n/a: a crash contract reports stop/start instants and peer errors in checks, not a series",
		Build: func(t *testing.T, e runner.Env) (*nodeCrashSystem, error) {
			s := &nodeCrashSystem{env: e, kind: kind, start: time.Now()}
			dir, err := e.Mount("n1")
			if err != nil {
				return nil, err
			}
			s.dir, s.file = dir, filepath.Join(dir, "state")
			// "old" is durable; "new" is written after the sync and is the
			// unsynced tail the two crash kinds treat differently.
			var perr error
			e.Node("n1", func() {
				f, err := os.OpenFile(s.file, os.O_CREATE|os.O_RDWR|os.O_TRUNC, 0o600)
				if err != nil {
					perr = err
					return
				}
				if _, err := f.Write([]byte("old")); err != nil {
					perr = err
					return
				}
				if err := f.Sync(); err != nil {
					perr = err
					return
				}
				if _, err := f.WriteAt([]byte("new"), 0); err != nil {
					perr = err
					return
				}
				if err := f.Close(); err != nil {
					perr = err
					return
				}
				// Commit the file name: the unsynced tail is the file's bytes,
				// not whether the file exists at all.
				d, err := os.Open(dir)
				if err != nil {
					perr = err
					return
				}
				if err := d.Sync(); err != nil {
					perr = err
					_ = d.Close()
					return
				}
				perr = d.Close()
			})
			if perr != nil {
				return nil, perr
			}
			if err := s.listen("127.0.0.1:0"); err != nil {
				return nil, err
			}
			s.addr = s.ln.Addr().String()
			var derr error
			e.Node("n2", func() {
				s.peer, derr = net.Dial("tcp", s.addr)
			})
			if derr != nil {
				return nil, derr
			}
			// Establish the connection before the window: one echo each way.
			if _, err := s.peer.Write([]byte(nodeCrashEcho)); err != nil {
				return nil, fmt.Errorf("peer write before the window: %w", err)
			}
			buf := make([]byte, len(nodeCrashEcho))
			if _, err := io.ReadFull(s.peer, buf); err != nil {
				return nil, fmt.Errorf("peer read before the window: %w", err)
			}
			if string(buf) != nodeCrashEcho {
				return nil, fmt.Errorf("echo before the window = %q, want %q", buf, nodeCrashEcho)
			}
			return s, nil
		},
		Drive: func(t *testing.T, s *nodeCrashSystem) error {
			s.env.Schedule.Mark("arm", time.Since(s.start))
			time.Sleep(30 * time.Millisecond) // the window opens at 20ms
			_ = s.peer.SetReadDeadline(time.Now().Add(50 * time.Millisecond))
			buf := make([]byte, 1)
			readStart := time.Now()
			_, s.peerErr = s.peer.Read(buf)
			s.peerAt = time.Since(readStart)
			time.Sleep(200 * time.Millisecond) // restart at 120ms, then settle
			var derr error
			s.env.Node("n1", func() {
				b, err := os.ReadFile(s.file)
				s.disk, derr = string(b), err
			})
			if derr != nil {
				return derr
			}
			s.checks = s.verdicts(wantDisk, wantReset)
			return nil
		},
		NodeControl: func(s *nodeCrashSystem) map[string]runner.NodeControl {
			return map[string]runner.NodeControl{"n1": {Stop: s.stop, Start: s.startServer}}
		},
		Checks:  func(s *nodeCrashSystem) []runner.Verdict { return s.checks },
		Details: func(s *nodeCrashSystem) any { return s.detail() },
		Stop: func(t *testing.T, s *nodeCrashSystem) {
			s.stop()
			if s.peer != nil {
				_ = s.peer.Close()
			}
		},
		Describe: func(s *nodeCrashSystem) string {
			return fmt.Sprintf("%s stop=%v start=%v", s.kind, s.stopAt, s.startAt)
		},
	}
}

func (s *nodeCrashSystem) listen(addr string) error {
	var ln net.Listener
	var err error
	s.env.Node("n1", func() { ln, err = net.Listen("tcp", addr) })
	if err != nil {
		return err
	}
	s.ln = ln
	go s.env.Node("n1", func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go s.env.Node("n1", func() {
				defer c.Close()
				buf := make([]byte, 64)
				for {
					n, err := c.Read(buf)
					if err != nil {
						return
					}
					if _, err := c.Write(buf[:n]); err != nil {
						return
					}
				}
			})
		}
	})
	return nil
}

// stop is the crash's stop callback: it closes the listener and leaves the
// established connection to the transport effect. Closing the server side
// here would send a FIN, which is exactly the signal the host crash must not
// send.
func (s *nodeCrashSystem) stop() {
	s.stopAt = time.Since(s.start)
	if s.ln != nil {
		_ = s.ln.Close()
		s.ln = nil
	}
}

// startServer brings a fresh listener up on the address the crashed one
// released.
func (s *nodeCrashSystem) startServer() error {
	s.startAt = time.Since(s.start)
	return s.listen(s.addr)
}

func (s *nodeCrashSystem) verdicts(wantDisk string, wantReset bool) []runner.Verdict {
	if s.env.Schedule == nil {
		return []runner.Verdict{{
			Name: "node_fault_armed", State: runner.Na,
			Detail: "the control arm arms no node fault, so there is no crash to judge",
		}}
	}
	reached, fired := 0, uint64(0)
	if s.env.Schedule != nil {
		for _, c := range s.env.Schedule.Coverage() {
			if c.Fault.Site != faults.SiteNode || c.Fault.Kind != s.kind {
				continue
			}
			if c.Reached {
				reached++
			}
			fired += c.Fired
		}
	}
	peer := s.peerErr != nil
	reset := peer && errors.Is(s.peerErr, syscall.ECONNRESET)
	timeout := peer && !reset && !errors.Is(s.peerErr, io.EOF)
	vs := []runner.Verdict{
		{Name: "node_window_reached", State: verdictPass(reached == 1), Detail: fmt.Sprintf("reached=%d fired=%d", reached, fired)},
		{Name: "stopped_at_window_start", State: verdictPass(near(s.stopAt, 20*time.Millisecond)), Detail: fmt.Sprintf("stop at %v, want 20ms", s.stopAt)},
		{Name: "restarted_at_window_end", State: verdictPass(near(s.startAt, 120*time.Millisecond)), Detail: fmt.Sprintf("start at %v, want 120ms", s.startAt)},
		{Name: "peer_effect", State: verdictPass((wantReset && reset) || (!wantReset && timeout)),
			Detail: fmt.Sprintf("peer read returned %v after %v (want reset=%v)", s.peerErr, s.peerAt, wantReset)},
		{Name: "disk_image", State: verdictPass(s.disk == wantDisk), Detail: fmt.Sprintf("disk %q, want %q", s.disk, wantDisk)},
	}
	emitNodeFault(fmt.Sprintf("%s %v", s.kind, vs))
	return vs
}
func near(got, want time.Duration) bool {
	d := got - want
	if d < 0 {
		d = -d
	}
	return d <= 2*time.Millisecond
}

func verdictPass(ok bool) runner.State {
	if ok {
		return runner.Pass
	}
	return runner.Fail
}

func (s *nodeCrashSystem) detail() any {
	return struct {
		Kind    string `json:"kind"`
		StopMs  int64  `json:"stop_ms"`
		StartMs int64  `json:"start_ms"`
		Peer    string `json:"peer,omitempty"`
		Disk    string `json:"disk"`
	}{string(s.kind), s.stopAt.Milliseconds(), s.startAt.Milliseconds(), fmt.Sprint(s.peerErr), s.disk}
}

// TestContractScheduledNodeCrashProcess proves crash.process restarts at its
// window's end, keeps the unsynced write (the page cache survives the process),
// and gives the peer ECONNRESET on the established connection.
func TestContractScheduledNodeCrashProcess(t *testing.T) {
	declareContract(t, "hooks/runtime/proc.hook:131")
	runner.Run(t, nodeCrashBench(faults.CrashProcess, "new", true))
}

// TestContractScheduledNodeCrashHost proves crash.host restarts at its window's
// end, rolls back to the durable image (the unsynced write is lost), and gives
// the peer silence: a read deadline, not EOF and not ECONNRESET.
func TestContractScheduledNodeCrashHost(t *testing.T) {
	declareContract(t, "hooks/runtime/proc.hook:131")
	runner.Run(t, nodeCrashBench(faults.CrashHost, "old", false))
}

// TestContractScheduledNodePause proves a node.pause window through the
// runner's director: n1 is frozen from 20ms to 120ms after the mark, so its
// 50ms sleeper is held and its beats are 120/170/220/270/320ms; n2 beats at
// 50/100/150/200/250ms untouched. The window is reached and fired in the
// schedule. Values are derived from the two sleep loops and the window.
func TestContractScheduledNodePause(t *testing.T) {
	declareContract(t,
		"faulthooks/runtime/proc.hook:19",
		"hooks/runtime/runtime2.hook:55",
	)
	runner.Run(t, nodePauseBench())
}

func nodePauseBench() runner.Bench[*pauseSystem] {
	return runner.Bench[*pauseSystem]{
		Name:        "node-pause",
		Seeds:       []int64{1},
		Budget:      30 * time.Second,
		NodeNames:   []string{"n1", "n2"},
		SamplesNote: "n/a: a pause contract reports beat instants in checks, not a series",
		NodeFaults: []faults.Fault{{
			Site: faults.SiteNode, Kind: faults.Pause, Node: "n1",
			Rate: 1000, Anchor: "arm", Start: 20 * time.Millisecond, End: 120 * time.Millisecond,
		}},
		Build: func(t *testing.T, e runner.Env) (*pauseSystem, error) {
			s := &pauseSystem{env: e, beat: make(chan pauseBeat, 32), start: time.Now()}
			// Register both nodes on this goroutine: the director resolves the
			// fault target as soon as Build returns, before a child's label
			// would have run.
			for _, node := range []string{"n1", "n2"} {
				e.Node(node, func() {})
			}
			for _, node := range []string{"n1", "n2"} {
				node := node
				go e.Node(node, func() {
					at := dstNodeGet()
					for i := 0; i < 5; i++ {
						time.Sleep(50 * time.Millisecond)
						s.beat <- pauseBeat{node: at, at: time.Since(s.start)}
					}
				})
			}
			return s, nil
		},
		Drive: func(t *testing.T, s *pauseSystem) error {
			// Measure the mark from Build's start, as the etcd cells do, so
			// build time cannot push the 20ms window open early.
			s.env.Schedule.Mark("arm", time.Since(s.start))
			time.Sleep(350 * time.Millisecond)
			for {
				select {
				case b := <-s.beat:
					s.got = append(s.got, b)
				default:
					s.checks = s.verdicts()
					return nil
				}
			}
		},
		Checks: func(s *pauseSystem) []runner.Verdict { return s.checks },
		Stop:   func(t *testing.T, s *pauseSystem) {},
	}
}

type pauseBeat struct {
	node uint32
	at   time.Duration
}

type pauseSystem struct {
	env    runner.Env
	beat   chan pauseBeat
	start  time.Time
	got    []pauseBeat
	checks []runner.Verdict
}

func (s *pauseSystem) verdicts() []runner.Verdict {
	if s.env.Schedule == nil {
		return []runner.Verdict{{
			Name: "node_fault_armed", State: runner.Na,
			Detail: "the control arm arms no node pause, so there is nothing to judge",
		}}
	}
	var n1, n2 []time.Duration
	for _, b := range s.got {
		if b.node == 1 {
			n1 = append(n1, b.at)
		} else if b.node == 2 {
			n2 = append(n2, b.at)
		}
	}
	want1 := []time.Duration{120 * time.Millisecond, 170 * time.Millisecond, 220 * time.Millisecond, 270 * time.Millisecond, 320 * time.Millisecond}
	want2 := []time.Duration{50 * time.Millisecond, 100 * time.Millisecond, 150 * time.Millisecond, 200 * time.Millisecond, 250 * time.Millisecond}
	reached, fired := 0, uint64(0)
	for _, c := range s.env.Schedule.Coverage() {
		if c.Fault.Site != faults.SiteNode || c.Fault.Kind != faults.Pause {
			continue
		}
		if c.Reached {
			reached++
		}
		fired += c.Fired
	}
	ok1 := len(n1) == len(want1)
	if ok1 {
		for i := range want1 {
			if !near(n1[i], want1[i]) {
				ok1 = false
			}
		}
	}
	ok2 := len(n2) == len(want2)
	if ok2 {
		for i := range want2 {
			if !near(n2[i], want2[i]) {
				ok2 = false
			}
		}
	}
	vs := []runner.Verdict{
		{Name: "node_window_reached", State: verdictPass(reached == 1 && fired == 1),
			Detail: fmt.Sprintf("reached=%d fired=%d", reached, fired)},
		{Name: "paused_node_gap", State: verdictPass(ok1),
			Detail: fmt.Sprintf("n1 beats %v, want %v (nothing inside [20ms,120ms))", n1, want1)},
		{Name: "other_node_unaffected", State: verdictPass(ok2),
			Detail: fmt.Sprintf("n2 beats %v, want %v", n2, want2)},
	}
	emitNodeFault(fmt.Sprintf("pause %v", vs))
	return vs
}

// TestChildNodeFaultDeterminism runs the three node windows in one process and
// prints one canonical line. The parent runs it three times and compares.
func TestChildNodeFaultDeterminism(t *testing.T) {
	if os.Getenv("OVERLAY_CHILD_NODE") != "1" {
		t.Skip("child probe")
	}
	var lines []string
	nodeFaultSink = func(line string) { lines = append(lines, line) }
	runner.Run(t, nodeCrashBench(faults.CrashProcess, "new", true))
	runner.Run(t, nodeCrashBench(faults.CrashHost, "old", false))
	runner.Run(t, nodePauseBench())
	nodeFaultSink = nil
	fmt.Printf("NODEFAULT %s\n", strings.Join(lines, " | "))
}

// TestContractNodeFaultDeterminism proves the pause and both crash kinds reach
// the same verdicts, at the same instants, in three separate processes. The
// child prints the armed arms only; its control arms are the runner's own.
func TestContractNodeFaultDeterminism(t *testing.T) {
	declareContract(t,
		"faulthooks/runtime/proc.hook:19",
		"hooks/runtime/runtime2.hook:55",
		"hooks/runtime/proc.hook:131",
	)
	env := map[string]string{"OVERLAY_CHILD_NODE": "1"}
	first, err := runTestBinary(t, "TestChildNodeFaultDeterminism", env, 120*time.Second)
	if err != nil {
		t.Fatalf("node-fault child failed: %v\n%s", err, first)
	}
	want := field(t, first, "NODEFAULT")
	for i := 0; i < 2; i++ {
		out, err := runTestBinary(t, "TestChildNodeFaultDeterminism", env, 120*time.Second)
		if err != nil {
			t.Fatalf("node-fault child %d failed: %v\n%s", i+2, err, out)
		}
		if got := field(t, out, "NODEFAULT"); got != want {
			t.Fatalf("process %d produced a different node-fault result:\nfirst: %s\nagain: %s", i+2, want, got)
		}
	}
}
