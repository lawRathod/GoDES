// integration_test.go — external test package for gRPC transport interception
package fakegrpc

import (
	"context"
	"errors"
	"io"
	"testing"
	"time"

	"github.com/lawRathod/GoDES/core"
	"github.com/lawRathod/GoDES/net/fake"
	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"
)

// TestFakeDialerAcceptedByGRPC validates that gRPC's grpc.NewClient accepts our FakeDialer as a WithContextDialer.
func TestFakeDialerAcceptedByGRPC(t *testing.T) {
	sim, _ := core.NewSimulation(42, core.FIFOPolicy{})
	dialer := fake.NewFakeDialer(sim, core.NewSimTime(1))

	conn, err := grpc.NewClient("passthrough:///test-target",
		grpc.WithTransportCredentials(insecure.NewCredentials()),
		grpc.WithContextDialer(dialer.DialContext),
	)
	if err != nil {
		t.Fatalf("grpc.NewClient with FakeDialer: %v", err)
	}
	defer conn.Close()

	go conn.Connect()

	srvConn := dialer.Accept("test-target")
	deadline := time.After(5 * time.Second)
	for srvConn == nil {
		select {
		case <-deadline:
			t.Fatal("timed out waiting for gRPC to register server conn")
		default:
			time.Sleep(5 * time.Millisecond)
			srvConn = dialer.Accept("test-target")
		}
	}

	time.Sleep(50 * time.Millisecond)

	sim.Run()

	// Read the delivered data from the server conn. After sim.Run(), the
	// buffer has the HTTP/2 preface, so Read returns immediately.
	buf := make([]byte, 4096)
	n, err := srvConn.Read(buf)
	if errors.Is(err, io.EOF) {
		t.Fatalf("server Read returned EOF (preface not delivered before close)")
	}
	if err != nil {
		t.Fatalf("server read error: %v", err)
	}
	if n == 0 {
		t.Fatal("expected HTTP/2 preface data, got 0 bytes")
	}
	t.Logf("received %d bytes from gRPC client (HTTP/2 preface: %x)", n, buf[:min(n, 24)])

	// Verify the HTTP/2 connection preface.
	preface := "PRI * HTTP/2.0\r\n\r\nSM\r\n\r\n"
	if n >= len(preface) && string(buf[:len(preface)]) != preface {
		t.Fatalf("expected HTTP/2 preface %q, got %q", preface, string(buf[:min(n, 24)]))
	}
}

// TestFakeDialerGRPCConnectAndClose verifies clean gRPC ClientConn shutdown
// after triggering a connection through FakeDialer.
func TestFakeDialerGRPCConnectAndClose(t *testing.T) {
	sim, _ := core.NewSimulation(42, core.FIFOPolicy{})
	dialer := fake.NewFakeDialer(sim, core.NewSimTime(1))

	conn, err := grpc.NewClient("passthrough:///svc:1",
		grpc.WithTransportCredentials(insecure.NewCredentials()),
		grpc.WithContextDialer(dialer.DialContext),
	)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()

	go conn.Connect()
	time.Sleep(10 * time.Millisecond)

	// Close should cleanly shut down even if gRPC connected.
	if err := conn.Close(); err != nil {
		t.Fatalf("Close error: %v", err)
	}
}

// TestFakeDialerDeterminismAcrossRuns verifies that FakeDialer produces identical results for the same seed.
func TestFakeDialerDeterminismAcrossRuns(t *testing.T) {
	run := func(seed int64) []string {
		sim, _ := core.NewSimulation(seed, core.FIFOPolicy{})
		dialer := fake.NewFakeDialer(sim, core.NewSimTime(2))

		results := make([]string, 0, 2)
		for _, addr := range []string{"a:1", "b:1"} {
			conn, err := dialer.DialContext(context.Background(), addr)
			if err != nil {
				panic("DialContext must succeed in determinism test: " + err.Error())
			}
			srv := dialer.Accept(addr)
			if srv == nil {
				panic("Accept must succeed after successful DialContext")
			}

			conn.Write([]byte(addr))

			sim.Run()

			buf := make([]byte, 32)
			n, err := srv.Read(buf)
			if err != nil {
				panic("Read must succeed in determinism test: " + err.Error())
			}
			results = append(results, string(buf[:n]))
		}
		return results
	}

	r1 := run(111)
	r2 := run(111)
	for i := range r1 {
		if r1[i] != r2[i] {
			t.Fatalf("non-deterministic for seed 111: run1=%v run2=%v", r1, r2)
		}
	}
	r3 := run(222)
	r4 := run(222)
	for i := range r3 {
		if r3[i] != r4[i] {
			t.Fatalf("non-deterministic for seed 222: run1=%v run2=%v", r3, r4)
		}
	}
}
