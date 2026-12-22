// Package conformance runs one set of test bodies twice: once on the host with
// a plain `go test`, and once inside a GoDES world through godes.Run. Both
// modes assert the same transcript, so a host behaviour and a simulated one
// that differ fail one of the two runs.
//
// The suite covers the three parts of the simulated world a program can observe
// without a server: TCP sockets, the files on a node's mount, and time. A case
// returns a transcript of semantic facts -- never durations, ports or host
// paths -- so two modes and two processes can compare it exactly.
//
// A difference that cannot be fixed, because the host has no portable way to
// express it, is declared on the case: HostWant and SimWant name both
// behaviours, and Difference says why they differ. Every declared difference is
// logged by both runs. A case without a Difference must produce the same
// transcript in both modes.
package conformance

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net"
	"os"
	"sync"
	"syscall"
)

// Mode names one of the two environments a case runs in.
type Mode string

const (
	// Host is the real kernel: sockets, a temp directory and the wall clock.
	Host Mode = "host"
	// Simulation is godes.Run: the simulated transport, a node's VFS mount and
	// the bubble's virtual clock.
	Simulation Mode = "sim"
)

// Env is what a case may do that differs between the two modes. Everything
// else is ordinary standard-library code, which is the point: the body is the
// same program a user would write.
type Env interface {
	// Dir is the case's private directory. On the host it is a fresh temp
	// directory; in a simulation it is the case node's mount root.
	Dir() string
	// Node starts fn on a simulated node, or on a plain goroutine on the host.
	Node(name string, fn func())
	// Wait waits for every node started with Node.
	Wait()
	// Reset destroys conn with ECONNRESET at both ends, as an RST does.
	Reset(conn net.Conn)
	// FailingSyncs reports whether an fsync on this environment returns EIO
	// because the simulation declared a disk fault. The host cannot inject
	// one portably.
	FailingSyncs() bool
}

// Case is one conformance test. Run must be deterministic: it may only put
// semantic facts in its transcript, in a fixed order.
type Case struct {
	Name string
	Run  func(Env) []string

	// Want is the transcript both modes must produce.
	Want []string
	// HostWant and SimWant replace Want for a declared difference. Both must
	// be set exactly when Difference is.
	HostWant   []string
	SimWant    []string
	Difference string
	// Node overrides the case's node name in a simulation. It exists for the
	// cases a fault targets by name.
	Node string
}

// Expected returns the transcript this mode must produce.
func (c Case) Expected(mode Mode) []string {
	if c.Difference == "" {
		return c.Want
	}
	if mode == Host {
		return c.HostWant
	}
	return c.SimWant
}

// Cases is the suite, in execution order. The reset case runs first because
// its fault fires at a fixed virtual instant; every later case dials a new
// connection after that instant.
var Cases = []Case{
	tcpReset,
	tcpEOFOnClose,
	tcpLocalCloseWhileReading,
	tcpReadDeadlineExpiry,
	tcpReadDeadlineExtension,
	tcpReadDeadlineInThePast,
	tcpWriteDeadlineExpiry,
	tcpBackpressure,
	tcpDialClosedPort,
	tcpListenerCloseWhileAccepting,
	tcpHalfClose,
	fileCreateAndRead,
	fileRenameOverExisting,
	fileTruncate,
	fileStatSizeAndMtimeOrder,
	fileChtimes,
	fileFsyncUnderFault,
	fileFsyncSucceeds,
	fileDirectoryListing,
	fileRemoveOpen,
	fileOExcl,
	fileOAppend,
	procDiskstats,
	clockTimerFires,
	clockTimerStop,
	clockTimerStopAfterFire,
	clockTimerStopAfterConsumedFire,
	clockTimerResetActive,
	clockTimerResetAfterFire,
	clockTimerResetAfterConsumedFire,
	clockTickerStop,
	clockTickerReset,
	clockMonotonic,
	clockContextDeadline,
	clockContextCancel,
}

// checkCases validates the table. It is exported for the entry points' tests
// and runs there, so a malformed case fails before any environment runs.
func checkCases(t interface{ Errorf(string, ...any) }, cases []Case) {
	seen := map[string]bool{}
	for _, c := range cases {
		switch {
		case c.Name == "":
			t.Errorf("a conformance case has no name")
		case seen[c.Name]:
			t.Errorf("duplicate conformance case %q", c.Name)
		case c.Run == nil:
			t.Errorf("%s: no Run", c.Name)
		}
		seen[c.Name] = true
		if c.Difference == "" {
			if c.Want == nil {
				t.Errorf("%s: no Want and no declared difference", c.Name)
			}
			if c.HostWant != nil || c.SimWant != nil {
				t.Errorf("%s: HostWant/SimWant without Difference", c.Name)
			}
			continue
		}
		if len(c.HostWant) == 0 || len(c.SimWant) == 0 {
			t.Errorf("%s: a declared difference needs both HostWant and SimWant", c.Name)
		}
		if equal(c.HostWant, c.SimWant) {
			t.Errorf("%s: a declared difference has identical answers", c.Name)
		}
	}
}

// checkTranscript compares got with the mode's expected transcript.
func checkTranscript(t interface {
	Helper()
	Errorf(string, ...any)
	Logf(string, ...any)
}, c Case, mode Mode, got []string) {
	t.Helper()
	want := c.Expected(mode)
	if c.Difference != "" {
		t.Logf("documented difference: %s\n  host wants %v\n  simulation wants %v",
			c.Difference, c.HostWant, c.SimWant)
	}
	if equal(got, want) {
		return
	}
	t.Errorf("%s (%s): transcript disagrees with the declared behaviour\n got: %v\nwant: %v",
		c.Name, mode, got, want)
}

func equal(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

// Kind names an error by the sentinel a caller can ask about, never by its
// message: host and simulated errors spell the same condition differently.
func Kind(err error) string {
	switch {
	case err == nil:
		return "nil"
	case errors.Is(err, io.EOF):
		return "EOF"
	case errors.Is(err, net.ErrClosed):
		return "net.ErrClosed"
	case errors.Is(err, syscall.ECONNRESET):
		return "ECONNRESET"
	case errors.Is(err, syscall.ECONNREFUSED):
		return "ECONNREFUSED"
	case errors.Is(err, os.ErrDeadlineExceeded):
		return "os.ErrDeadlineExceeded"
	case errors.Is(err, fs.ErrExist):
		return "fs.ErrExist"
	case errors.Is(err, fs.ErrNotExist):
		return "fs.ErrNotExist"
	case errors.Is(err, syscall.EIO):
		return "EIO"
	case errors.Is(err, syscall.ENOSPC):
		return "ENOSPC"
	case errors.Is(err, context.Canceled):
		return "context.Canceled"
	case errors.Is(err, context.DeadlineExceeded):
		return "context.DeadlineExceeded"
	case timedOut(err):
		return "timeout"
	default:
		return "other"
	}
}

// TimedOut reports whether err is a network timeout.
func TimedOut(err error) bool { return timedOut(err) }

func timedOut(err error) bool {
	var ne net.Error
	return errors.As(err, &ne) && ne.Timeout()
}

// Fact formats one transcript entry. Keeping every entry a single line makes a
// mismatch readable in a test log.
func Fact(name string, value any) string { return fmt.Sprintf("%s=%v", name, value) }

// goNode is the shared goroutine bookkeeping for the two small harnesses.
type goNode struct {
	wg sync.WaitGroup
}

func (g *goNode) start(fn func()) {
	g.wg.Add(1)
	go func() {
		defer g.wg.Done()
		fn()
	}()
}

func (g *goNode) wait() { g.wg.Wait() }

// closeLater is a deferred Close whose error is not part of a transcript.
func closeLater(c io.Closer) { _ = c.Close() }
