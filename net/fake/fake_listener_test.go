package fake

import (
	"context"
	"errors"
	"io"
	"net"
	"runtime"
	"testing"

	"github.com/lawRathod/GoDES/core"
)

// Compile-time interface check.
var _ net.Listener = (*FakeListener)(nil)

// TestFakeListenerAcceptAfterDial verifies that after registering a
// listener and dialing its address, Accept returns the server-side conn.
func TestFakeListenerAcceptAfterDial(t *testing.T) {
	prev := runtime.GOMAXPROCS(1)
	defer runtime.GOMAXPROCS(prev)

	sim, _ := core.NewSimulation(42, core.FIFOPolicy{})
	dialer := NewFakeDialer(sim, core.NewSimTime(1))
	listener := dialer.RegisterListener("svc:1")

	if listener.Addr().String() != "svc:1" {
		t.Fatalf("listener addr: want svc:1, got %s", listener.Addr())
	}

	// Server goroutine: block in Accept, waiting for a conn.
	acceptDone := make(chan struct{})
	var accepted net.Conn
	var acceptErr error
	go func() {
		accepted, acceptErr = listener.Accept()
		close(acceptDone)
	}()
	runtime.Gosched() // let server goroutine block in Accept

	// Client dials — this sends the server conn to listener.acceptCh.
	client, err := dialer.DialContext(context.TODO(), "svc:1")
	if err != nil {
		t.Fatalf("DialContext error: %v", err)
	}
	if client == nil {
		t.Fatal("expected non-nil client conn")
	}

	// Wait for Accept to return.
	<-acceptDone

	if acceptErr != nil {
		t.Fatalf("Accept error: %v", acceptErr)
	}
	if accepted == nil {
		t.Fatal("expected non-nil accepted conn")
	}

	// Verify data flow: client → server
	client.Write([]byte("hello"))
	sim.Run()

	buf := make([]byte, 10)
	n, err := accepted.Read(buf)
	if err != nil {
		t.Fatalf("server Read error: %v", err)
	}
	if string(buf[:n]) != "hello" {
		t.Fatalf("got %q, want hello", string(buf[:n]))
	}
}

// TestFakeListenerCloseUnblocksAccept verifies that Close wakes a blocked
// Accept and causes it to return an error.
func TestFakeListenerCloseUnblocksAccept(t *testing.T) {
	prev := runtime.GOMAXPROCS(1)
	defer runtime.GOMAXPROCS(prev)

	sim, _ := core.NewSimulation(42, core.FIFOPolicy{})
	dialer := NewFakeDialer(sim, core.NewSimTime(0))
	listener := dialer.RegisterListener("svc:1")

	acceptDone := make(chan struct{})
	var acceptErr error
	go func() {
		_, acceptErr = listener.Accept()
		close(acceptDone)
	}()

	runtime.Gosched() // let Accept block

	err := listener.Close()
	if err != nil {
		t.Fatalf("Close error: %v", err)
	}

	<-acceptDone

	if acceptErr == nil {
		t.Fatal("expected error from Accept after Close")
	}
}

func TestFakeDialerListenerIntegration(t *testing.T) {
	prev := runtime.GOMAXPROCS(1)
	defer runtime.GOMAXPROCS(prev)

	sim, _ := core.NewSimulation(42, core.FIFOPolicy{})
	dialer := NewFakeDialer(sim, core.NewSimTime(1))
	listener := dialer.RegisterListener("svc:1")

	acceptDone := make(chan net.Conn)
	go func() {
		conn, err := listener.Accept()
		if err != nil {
			t.Errorf("Accept error: %v", err)
		}
		acceptDone <- conn
	}()

	runtime.Gosched()

	client, err := dialer.DialContext(context.TODO(), "svc:1")
	if err != nil {
		t.Fatalf("DialContext error: %v", err)
	}

	server := <-acceptDone

	// Client → Server
	client.Write([]byte("ping"))
	sim.Run()

	buf := make([]byte, 10)
	n, err := server.Read(buf)
	if err != nil {
		t.Fatalf("server Read error: %v", err)
	}
	if string(buf[:n]) != "ping" {
		t.Fatalf("server got %q, want ping", string(buf[:n]))
	}

	// Server → Client
	server.Write([]byte("pong"))
	sim.Run()

	n, err = client.Read(buf)
	if err != nil {
		t.Fatalf("client Read error: %v", err)
	}
	if string(buf[:n]) != "pong" {
		t.Fatalf("client got %q, want pong", string(buf[:n]))
	}
}

// TestFakeDialerListenerNotFound verifies that dialing an address with no
// registered listener falls back to the legacy registry behavior.
func TestFakeDialerListenerNotFound(t *testing.T) {
	sim, _ := core.NewSimulation(42, core.FIFOPolicy{})
	dialer := NewFakeDialer(sim, core.NewSimTime(1))

	// No listener registered for "legacy:1"
	client, err := dialer.DialContext(context.TODO(), "legacy:1")
	if err != nil {
		t.Fatalf("DialContext error: %v", err)
	}
	if client == nil {
		t.Fatal("expected non-nil client conn")
	}

	// Legacy Accept should retrieve the server conn.
	server := dialer.Accept("legacy:1")
	if server == nil {
		t.Fatal("expected server conn in legacy registry")
	}

	client.Write([]byte("legacy"))
	sim.Run()

	buf := make([]byte, 10)
	n, err := server.Read(buf)
	if err != nil {
		t.Fatalf("server Read error: %v", err)
	}
	if string(buf[:n]) != "legacy" {
		t.Fatalf("got %q, want legacy", string(buf[:n]))
	}
}

// TestFakeListenerDoubleClose returns nil on second Close.
func TestFakeListenerDoubleClose(t *testing.T) {
	sim, _ := core.NewSimulation(42, core.FIFOPolicy{})
	dialer := NewFakeDialer(sim, core.NewSimTime(0))
	listener := dialer.RegisterListener("svc:1")

	if err := listener.Close(); err != nil {
		t.Fatalf("first Close error: %v", err)
	}
	if err := listener.Close(); err != nil {
		t.Fatalf("second Close error: %v", err)
	}
}

// TestFakeListenerAcceptAfterClose returns error immediately.
func TestFakeListenerAcceptAfterClose(t *testing.T) {
	sim, _ := core.NewSimulation(42, core.FIFOPolicy{})
	dialer := NewFakeDialer(sim, core.NewSimTime(0))
	listener := dialer.RegisterListener("svc:1")

	listener.Close()
	_, err := listener.Accept()

	if err == nil {
		t.Fatal("expected error from Accept after Close")
	}
}

// TestFakeDialerListenerDeterminism verifies that listener-based dials
// produce identical traces for the same seed.
func TestFakeDialerListenerDeterminism(t *testing.T) {
	run := func(seed int64) []string {
		prev := runtime.GOMAXPROCS(1)
		defer runtime.GOMAXPROCS(prev)

		sim, _ := core.NewSimulation(seed, core.FIFOPolicy{})
		dialer := NewFakeDialer(sim, core.NewSimTime(1))
		listener := dialer.RegisterListener("svc:1")

		acceptDone := make(chan net.Conn)
		go func() {
			conn, _ := listener.Accept()
			acceptDone <- conn
		}()

		runtime.Gosched()

		client, _ := dialer.DialContext(context.TODO(), "svc:1")
		server := <-acceptDone

		client.Write([]byte("msg1"))
		sim.Run()

		buf := make([]byte, 10)
		n, _ := server.Read(buf)

		return []string{string(buf[:n])}
	}

	r1 := run(77)
	r2 := run(77)
	if r1[0] != r2[0] {
		t.Fatalf("non-deterministic: %v vs %v", r1, r2)
	}
}

// TestFakeListenerCloseDrainsPendingConn verifies that Close unblocks a
// DialContext that is blocked sending on acceptCh and cleans up the conn.
func TestFakeListenerCloseDrainsPendingConn(t *testing.T) {
	prev := runtime.GOMAXPROCS(1)
	defer runtime.GOMAXPROCS(prev)

	sim, _ := core.NewSimulation(42, core.FIFOPolicy{})
	dialer := NewFakeDialer(sim, core.NewSimTime(0))
	listener := dialer.RegisterListener("svc:1")

	// No Accept goroutine — DialContext succeeds but the server conn sits
	// in the listener's acceptCh buffer. Close must drain it.
	dialDone := make(chan struct{})
	var dialErr error
	var client net.Conn
	go func() {
		client, dialErr = dialer.DialContext(context.TODO(), "svc:1")
		close(dialDone)
	}()

	runtime.Gosched() // let DialContext block on send

	listener.Close()

	<-dialDone

	if dialErr != nil {
		t.Fatalf("DialContext error: %v", dialErr)
	}
	if client == nil {
		t.Fatal("expected non-nil client conn")
	}

	// The client conn should be closed because the listener was closed
	// and drained the pending server conn.
	_, err := client.Read(make([]byte, 10))
	if !errors.Is(err, io.EOF) {
		t.Fatalf("expected io.EOF on drained conn, got %v", err)
	}
}

func TestListenerAddrIsWhatTheKernelWouldReport(t *testing.T) {
	sim, err := core.NewSimulation(1, core.FIFOPolicy{})
	if err != nil {
		t.Fatalf("new simulation: %v", err)
	}
	d := NewFakeDialer(sim, 0)
	tcp := d.RegisterListener("127.0.0.1:40000")
	if _, ok := tcp.Addr().(*net.TCPAddr); !ok {
		t.Fatalf("an IP:port listener reported %T, want *net.TCPAddr", tcp.Addr())
	}
	if got := tcp.Addr().String(); got != "127.0.0.1:40000" {
		t.Fatalf("the TCPAddr must stringify to the simulated address, got %q", got)
	}
	if got := tcp.Addr().Network(); got != "tcp" {
		t.Fatalf("a TCP listener's network is tcp, got %q", got)
	}

	named := d.RegisterListener("tasqueue-redis:6379")
	if _, ok := named.Addr().(*net.TCPAddr); ok {
		t.Fatal("a named endpoint became a TCPAddr: its String() would lose the host")
	}
	if got := named.Addr().String(); got != "tasqueue-redis:6379" {
		t.Fatalf("the named endpoint changed, got %q", got)
	}
}
