package seam

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"strings"
	"syscall"
	"testing"
	"testing/synctest"
	"time"

	"github.com/lawRathod/GoDES/faults"
	rtseam "github.com/lawRathod/GoDES/internal/seam"
	"github.com/lawRathod/GoDES/net/fake"
)

// linkWorld is one simulated network with the run's clock and its schedule.
// The tests below use plain net.Conn calls: the transport is the library's
// own fake dialer and conn, so every expectation is hand-derived from the
// declared window and the declared rate, not from a first run.
type linkWorld struct {
	reg   *Registry
	start time.Time
}

func newLinkWorld(sched *faults.Schedule, latency time.Duration) (*linkWorld, bool) {
	start := time.Now()
	reg, ok := Install(Config{
		Latency:  latency,
		Schedule: sched,
		Clock:    func() time.Duration { return time.Since(start) },
	})
	if !ok {
		return nil, false
	}
	return &linkWorld{reg: reg, start: start}, true
}

func (w *linkWorld) close() {
	if w == nil || w.reg == nil {
		return
	}
	w.reg.Uninstall()
	_ = w.reg.Close()
}

// listenAs registers a listener owned by node: the node whose goroutine calls
// Listen is the owner link faults resolve a dial's destination to.
func (w *linkWorld) listenAs(t *testing.T, node, addr string) net.Listener {
	t.Helper()
	prev := rtseam.SetNode(node)
	ln, err := w.reg.Listen(addr)
	rtseam.SetNodeIndex(prev)
	if err != nil {
		t.Fatalf("listen %s as %s: %v", addr, node, err)
	}
	return ln
}

// dialAs dials from node's goroutine: the dialer's source node is the
// goroutine's, and the destination node is the listener's owner.
func (w *linkWorld) dialAs(t *testing.T, node, addr string, timeout time.Duration) (net.Conn, error) {
	t.Helper()
	prev := rtseam.SetNode(node)
	defer rtseam.SetNodeIndex(prev)
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	return w.reg.Dial(ctx, "tcp", addr)
}

func acceptAll(ln net.Listener) <-chan net.Conn {
	ch := make(chan net.Conn, 8)
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			ch <- c
		}
	}()
	return ch
}

func wantConn(t *testing.T, ch <-chan net.Conn, within time.Duration) net.Conn {
	t.Helper()
	select {
	case c := <-ch:
		if c == nil {
			t.Fatal("listener delivered a nil connection")
		}
		return c
	case <-time.After(within):
		t.Fatalf("no connection after %v", within)
		return nil
	}
}

// drain closes the world's endpoints and lets every timer and parked
// goroutine finish, so a synctest bubble can end cleanly.
func drain(ln net.Listener, conns ...net.Conn) {
	if ln != nil {
		_ = ln.Close()
	}
	for _, c := range conns {
		if c != nil {
			_ = c.Close()
		}
	}
	for i := 0; i < 20; i++ {
		time.Sleep(10 * time.Millisecond) // virtual
		synctest.Wait()
	}
}

func readFullWithin(t *testing.T, c net.Conn, n int, within time.Duration) ([]byte, time.Duration, error) {
	t.Helper()
	start := time.Now()
	if err := c.SetReadDeadline(start.Add(within)); err != nil {
		t.Fatalf("set read deadline: %v", err)
	}
	buf := make([]byte, n)
	_, err := io.ReadFull(c, buf)
	_ = c.SetReadDeadline(time.Time{})
	return buf, time.Since(start), err
}

// TestDirectedPartitionOnPlainConn: A->B is dropped while B->A flows, a dial
// from A to B during the window times out like a lost SYN, and a dial after
// the window succeeds.
func TestDirectedPartitionOnPlainConn(t *testing.T) {
	var routed bool
	synctest.Test(t, func(t *testing.T) {
		sched, err := faults.NewFor(7, 0, []string{"A", "B"},
			faults.Fault{Site: faults.SiteWrite, Kind: faults.Drop, Node: "A", Peer: "B", Rate: 1000,
				Start: 100 * time.Millisecond, End: 200 * time.Millisecond},
			faults.Fault{Site: faults.SiteDial, Kind: faults.Drop, Node: "A", Peer: "B", Rate: 1000,
				Start: 100 * time.Millisecond, End: 200 * time.Millisecond},
		)
		if err != nil {
			t.Fatalf("schedule: %v", err)
		}
		w, ok := newLinkWorld(sched, time.Millisecond)
		if !ok {
			return
		}
		routed = true
		defer w.close()

		const addr = "127.0.0.1:42101"
		ln := w.listenAs(t, "B", addr)
		if got := w.reg.NodeAt(addr); got != "B" {
			t.Fatalf("address %s is owned by %q, want B (the listener's node map)", addr, got)
		}
		accepted := acceptAll(ln)

		a, err := w.dialAs(t, "A", addr, time.Second)
		if err != nil {
			t.Fatalf("initial dial: %v", err)
		}
		b := wantConn(t, accepted, 100*time.Millisecond)

		// Before the window the link works both ways.
		if _, err := a.Write([]byte("hello")); err != nil {
			t.Fatalf("initial write: %v", err)
		}
		if buf, _, err := readFullWithin(t, b, 5, 100*time.Millisecond); err != nil || string(buf) != "hello" {
			t.Fatalf("initial A->B: %q, %v", buf, err)
		}

		time.Sleep(150 * time.Millisecond) // inside [100ms, 200ms)

		// A->B is dropped: the write is accepted by the local socket, the
		// bytes never arrive.
		if _, err := a.Write([]byte("lost")); err != nil {
			t.Fatalf("write inside the partition: %v", err)
		}
		if _, _, err := readFullWithin(t, b, 4, 20*time.Millisecond); err == nil {
			t.Fatal("A->B was delivered inside the directed partition")
		} else if !errors.Is(err, fake.ErrDeadlineExceeded) {
			t.Fatalf("A->B inside the partition failed with %v, want a read deadline (the bytes vanished)", err)
		}

		// B->A still flows: the reverse direction of the same link is not
		// part of the fault.
		if _, err := b.Write([]byte("reply")); err != nil {
			t.Fatalf("B->A write inside the partition: %v", err)
		}
		if buf, _, err := readFullWithin(t, a, 5, 100*time.Millisecond); err != nil || string(buf) != "reply" {
			t.Fatalf("B->A inside the partition: %q, %v (the reverse direction must flow)", buf, err)
		}

		// A dial from A to B drops its SYN and times out; it is not refused.
		if c, err := w.dialAs(t, "A", addr, 30*time.Millisecond); err == nil {
			_ = c.Close()
			t.Fatal("a dial inside the partition succeeded")
		} else if !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("a dial inside the partition failed with %v, want context.DeadlineExceeded (a lost SYN)", err)
		}

		time.Sleep(100 * time.Millisecond) // past 200ms
		a2, err := w.dialAs(t, "A", addr, time.Second)
		if err != nil {
			t.Fatalf("dial after the window: %v", err)
		}
		b2 := wantConn(t, accepted, 100*time.Millisecond)
		if _, err := a2.Write([]byte("again")); err != nil {
			t.Fatalf("write after the window: %v", err)
		}
		if buf, _, err := readFullWithin(t, b2, 5, 100*time.Millisecond); err != nil || string(buf) != "again" {
			t.Fatalf("A->B after the window: %q, %v", buf, err)
		}

		cov := sched.Coverage()
		if len(cov) != 2 {
			t.Fatalf("coverage rows = %d, want 2", len(cov))
		}
		if !cov[0].Reached || cov[0].Fired != 1 {
			t.Fatalf("write drop reached=%v fired=%d, want reached and one dropped message", cov[0].Reached, cov[0].Fired)
		}
		if !cov[1].Reached || cov[1].Fired != 1 {
			t.Fatalf("dial drop reached=%v fired=%d, want reached and one blackholed SYN", cov[1].Reached, cov[1].Fired)
		}
		fmt.Printf("LINKRESULT kind=partition dropped=1 reverse=1 dial_timeout=1 after=1 reached=2 fired=2\n")
		drain(ln, a, b, a2, b2)
	})
	if !routed {
		t.Skip("net seam absent: build with -tags dstseam and the overlay")
	}
}

// TestConnectionResetOnPlainConn: at the declared instant both ends of an
// established connection see ECONNRESET on blocked reads and on writes, and a
// new dial afterwards succeeds.
func TestConnectionResetOnPlainConn(t *testing.T) {
	var routed bool
	synctest.Test(t, func(t *testing.T) {
		sched, err := faults.NewFor(11, 0, []string{"A", "B"},
			faults.Fault{Site: faults.SiteConn, Kind: faults.Reset, Node: "A", Peer: "B",
				Rate: 1000, Start: 200 * time.Millisecond},
		)
		if err != nil {
			t.Fatalf("schedule: %v", err)
		}
		w, ok := newLinkWorld(sched, time.Millisecond)
		if !ok {
			return
		}
		routed = true
		defer w.close()

		const addr = "127.0.0.1:42102"
		ln := w.listenAs(t, "B", addr)
		accepted := acceptAll(ln)
		a, err := w.dialAs(t, "A", addr, time.Second)
		if err != nil {
			t.Fatalf("dial: %v", err)
		}
		b := wantConn(t, accepted, 100*time.Millisecond)

		type readResult struct {
			side string
			at   time.Duration
			err  error
		}
		results := make(chan readResult, 2)
		read := func(side string, c net.Conn) {
			buf := make([]byte, 1)
			_, err := c.Read(buf)
			results <- readResult{side: side, at: time.Since(w.start), err: err}
		}
		time.Sleep(10 * time.Millisecond)
		go read("A", a)
		go read("B", b)

		seen := map[string]readResult{}
		for i := 0; i < 2; i++ {
			select {
			case r := <-results:
				seen[r.side] = r
			case <-time.After(time.Second):
				t.Fatal("a blocked read did not return at the reset instant")
			}
		}
		for _, side := range []string{"A", "B"} {
			r := seen[side]
			if !errors.Is(r.err, syscall.ECONNRESET) {
				t.Fatalf("%s read after the reset = %v, want ECONNRESET", side, r.err)
			}
			if r.at != 200*time.Millisecond {
				t.Fatalf("%s read returned at %v, want the declared 200ms", side, r.at)
			}
		}
		for _, c := range []struct {
			side string
			conn net.Conn
		}{{"A", a}, {"B", b}} {
			if _, err := c.conn.Write([]byte("x")); !errors.Is(err, syscall.ECONNRESET) {
				t.Fatalf("%s write after the reset = %v, want ECONNRESET", c.side, err)
			}
		}

		time.Sleep(100 * time.Millisecond) // past the instant
		a2, err := w.dialAs(t, "A", addr, time.Second)
		if err != nil {
			t.Fatalf("dial after the reset: %v", err)
		}
		b2 := wantConn(t, accepted, 100*time.Millisecond)
		if _, err := a2.Write([]byte("new")); err != nil {
			t.Fatalf("write on the new connection: %v", err)
		}
		if buf, _, err := readFullWithin(t, b2, 3, 100*time.Millisecond); err != nil || string(buf) != "new" {
			t.Fatalf("new connection after the reset: %q, %v", buf, err)
		}

		cov := sched.Coverage()
		if len(cov) != 1 || !cov[0].Reached || cov[0].Fired != 1 {
			t.Fatalf("reset coverage = %+v, want one reached row that fired once", cov)
		}
		fmt.Printf("LINKRESULT kind=reset at_ms=200 a=ECONNRESET b=ECONNRESET write_a=1 write_b=1 later=1 reached=1 fired=1\n")
		drain(ln, a, b, a2, b2)
	})
	if !routed {
		t.Skip("net seam absent: build with -tags dstseam and the overlay")
	}
}

// TestBandwidthOnPlainConn: 200 bytes at 1000 B/s take 200ms, plus the 5ms
// base latency; the next 100 bytes queue behind them and arrive 100ms later.
func TestBandwidthOnPlainConn(t *testing.T) {
	var routed bool
	synctest.Test(t, func(t *testing.T) {
		sched, err := faults.NewFor(13, 0, []string{"A", "B"},
			faults.Fault{Site: faults.SiteWrite, Kind: faults.Bandwidth, Node: "A", Peer: "B",
				Rate: 1000, Bandwidth: 1000},
		)
		if err != nil {
			t.Fatalf("schedule: %v", err)
		}
		w, ok := newLinkWorld(sched, 5*time.Millisecond)
		if !ok {
			return
		}
		routed = true
		defer w.close()

		const addr = "127.0.0.1:42103"
		ln := w.listenAs(t, "B", addr)
		accepted := acceptAll(ln)
		a, err := w.dialAs(t, "A", addr, time.Second)
		if err != nil {
			t.Fatalf("dial: %v", err)
		}
		b := wantConn(t, accepted, 100*time.Millisecond)
		a2, err := w.dialAs(t, "A", addr, time.Second)
		if err != nil {
			t.Fatalf("second dial: %v", err)
		}
		b2 := wantConn(t, accepted, 100*time.Millisecond)

		// A second connection on the same A->B link: its read starts at 0 and
		// must queue behind the first connection's bytes, proving the rate is
		// the link's rather than each connection's own.
		type readResult struct {
			at  time.Duration
			err error
		}
		second := make(chan readResult, 1)
		go func() {
			start := time.Now()
			buf := make([]byte, 100)
			_, err := io.ReadFull(b2, buf)
			second <- readResult{at: time.Since(start), err: err}
		}()

		if _, err := a.Write(make([]byte, 200)); err != nil {
			t.Fatalf("first write: %v", err)
		}
		if _, err := a.Write(make([]byte, 100)); err != nil {
			t.Fatalf("second write: %v", err)
		}
		if _, err := a2.Write(make([]byte, 100)); err != nil {
			t.Fatalf("second connection's write: %v", err)
		}
		_, firstAt, err := readFullWithin(t, b, 200, time.Second)
		if err != nil {
			t.Fatalf("first read: %v", err)
		}
		_, secondAt, err := readFullWithin(t, b, 100, time.Second)
		if err != nil {
			t.Fatalf("second read: %v", err)
		}
		var third readResult
		select {
		case third = <-second:
		case <-time.After(time.Second):
			t.Fatal("the second connection's read never returned")
		}
		if third.err != nil {
			t.Fatalf("second connection's read: %v", third.err)
		}
		if firstAt != 205*time.Millisecond {
			t.Fatalf("first 200 bytes arrived at %v, want 200ms at 1000 B/s plus 5ms latency", firstAt)
		}
		if secondAt != 100*time.Millisecond {
			t.Fatalf("second 100 bytes took %v after the first, want 100ms (FIFO behind the first)", secondAt)
		}
		if third.at != 405*time.Millisecond {
			t.Fatalf("the second connection's 100 bytes arrived at %v, want 405ms (300ms of earlier bytes, then its own 100ms, plus 5ms latency)", third.at)
		}

		cov := sched.Coverage()
		if len(cov) != 1 || !cov[0].Reached || cov[0].Fired != 3 {
			t.Fatalf("bandwidth coverage = %+v, want one reached row that paced three messages", cov)
		}
		fmt.Printf("LINKRESULT kind=bandwidth first_ms=205 second_ms=305 shared_ms=405 reached=1 fired=3\n")
		drain(ln, a, b, a2, b2)
	})
	if !routed {
		t.Skip("net seam absent: build with -tags dstseam and the overlay")
	}
}

// TestTransportFaultsDeterministic runs each plain-conn fault cell in three
// separate processes for each seed and requires the canonical result lines to
// be identical. A runtime that replayed a reset at another instant or queued
// bandwidth in another order would disagree here.
func TestTransportFaultsDeterministic(t *testing.T) {
	if !rtseam.InstallNet(nil, nil) {
		t.Skip("net seam absent: build with -tags dstseam and the overlay")
	}
	cells := []string{
		"TestDirectedPartitionOnPlainConn",
		"TestConnectionResetOnPlainConn",
		"TestBandwidthOnPlainConn",
	}
	seeds := []string{"1", "2", "3"}
	for _, cell := range cells {
		for _, seed := range seeds {
			var first []string
			for proc := 0; proc < 3; proc++ {
				out := runLinkChild(t, cell, seed)
				lines := resultLines(out)
				if len(lines) == 0 {
					t.Fatalf("%s seed %s process %d printed no LINKRESULT line:\n%s", cell, seed, proc, out)
				}
				if proc == 0 {
					first = lines
					continue
				}
				if strings.Join(lines, "\n") != strings.Join(first, "\n") {
					t.Fatalf("%s seed %s process %d differs:\n%s\n--- first process ---\n%s",
						cell, seed, proc, strings.Join(lines, "\n"), strings.Join(first, "\n"))
				}
			}
			t.Logf("%s seed=%s: %s", cell, seed, strings.Join(first, " | "))
		}
	}
}

func runLinkChild(t *testing.T, name, seed string) string {
	t.Helper()
	cmd := exec.Command(os.Args[0], "-test.run=^"+name+"$", "-test.count=1")
	cmd.Env = append(os.Environ(),
		"DSTLINK_CHILD=1",
		"DSTSEED="+seed,
		"DSTSCHED=fifo",
		"GOMAXPROCS=1",
		"GODEBUG=asyncpreemptoff=1",
	)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("%s seed %s child: %v\n%s", name, seed, err, out)
	}
	return string(out)
}

func resultLines(out string) []string {
	var lines []string
	for _, line := range strings.Split(out, "\n") {
		if strings.HasPrefix(line, "LINKRESULT ") {
			lines = append(lines, line)
		}
	}
	return lines
}
