package fakegrpc

import (
	"context"
	"errors"
	"runtime"
	"testing"
	"time"

	"github.com/lawRathod/GoDES/core"
	"github.com/lawRathod/GoDES/net/fake"
	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/health/grpc_health_v1"
)

// simpleHealthServer always returns SERVING for any health check request.
type simpleHealthServer struct {
	grpc_health_v1.UnimplementedHealthServer
}

func (s *simpleHealthServer) Check(ctx context.Context, req *grpc_health_v1.HealthCheckRequest) (*grpc_health_v1.HealthCheckResponse, error) {
	return &grpc_health_v1.HealthCheckResponse{
		Status: grpc_health_v1.HealthCheckResponse_SERVING,
	}, nil
}

// gRPCTestHarness bundles a gRPC server and client connected via FakeConn.
type gRPCTestHarness struct {
	conn      *grpc.ClientConn
	server    *grpc.Server
	client    grpc_health_v1.HealthClient
	serveDone chan error // receives result of srv.Serve()
}

// newGRPCTestHarness creates a gRPC server serving on the given FakeListener and a client that dials through the FakeDialer.
func newGRPCTestHarness(
	t *testing.T,
	dialer *fake.FakeDialer,
	listener *fake.FakeListener,
) (*gRPCTestHarness, func()) {
	t.Helper()

	srv := grpc.NewServer()
	grpc_health_v1.RegisterHealthServer(srv, &simpleHealthServer{})

	serveDone := make(chan error, 1)
	go func() {
		serveDone <- srv.Serve(listener)
	}()

	runtime.Gosched() // let server goroutine start and block in Accept

	conn, err := grpc.NewClient("passthrough:///svc",
		grpc.WithTransportCredentials(insecure.NewCredentials()),
		grpc.WithContextDialer(dialer.DialContext),
	)
	if err != nil {
		t.Fatalf("grpc.NewClient: %v", err)
	}

	h := &gRPCTestHarness{
		conn:      conn,
		server:    srv,
		client:    grpc_health_v1.NewHealthClient(conn),
		serveDone: serveDone,
	}

	cleanup := func() {
		conn.Close()
		// srv.Stop() waits for the server's goroutines; a goroutine still
		// blocked in FakeConn.Read would stall it, so guard with a timeout.
		stopDone := make(chan struct{})
		go func() {
			srv.Stop()
			close(stopDone)
		}()
		select {
		case <-stopDone:
		case <-time.After(3 * time.Second):
			// Abandon the stop rather than hang the test.
		}
		// Drain serveDone to avoid goroutine leak.
		select {
		case <-serveDone:
		default:
		}
	}

	return h, cleanup
}

// pumpUntil repeatedly yields to gRPC goroutines (runtime.Gosched) and processes DES events (sim.Run) until done is signaled or maxIter iterations are exhausted.
func pumpUntil(t *testing.T, sim *core.Simulation, done <-chan struct{}, maxIter int) {
	t.Helper()
	for i := 0; i < maxIter; i++ {
		runtime.Gosched()
		sim.Run()
		sim.Advance(1)

		select {
		case <-done:
			return
		default:
		}
	}
	t.Fatalf("timeout after %d pump iterations", maxIter)
}

// TestGRPCFullRPC_SingleUnary validates that a single unary gRPC RPC
// (Health/Check) completes successfully over FakeConn transport.
func TestGRPCFullRPC_SingleUnary(t *testing.T) {
	prev := runtime.GOMAXPROCS(1)
	defer runtime.GOMAXPROCS(prev)

	sim, _ := core.NewSimulation(42, core.FIFOPolicy{})
	dialer := fake.NewFakeDialer(sim, core.NewSimTime(1))
	listener := dialer.RegisterListener("svc")

	h, cleanup := newGRPCTestHarness(t, dialer, listener)
	defer cleanup()

	rpcDone := make(chan struct{})
	var resp *grpc_health_v1.HealthCheckResponse
	var rpcErr error
	go func() {
		resp, rpcErr = h.client.Check(context.Background(), &grpc_health_v1.HealthCheckRequest{})
		close(rpcDone)
	}()

	pumpUntil(t, sim, rpcDone, 500)

	if rpcErr != nil {
		t.Fatalf("RPC error: %v", rpcErr)
	}
	if resp == nil {
		t.Fatal("expected non-nil response")
	}
	if resp.GetStatus() != grpc_health_v1.HealthCheckResponse_SERVING {
		t.Fatalf("expected SERVING status, got %v", resp.GetStatus())
	}
	t.Logf("PART 1 PASS: Single unary RPC returned SERVING")
}

// TestGRPCFullRPC_MultipleSequential validates that multiple sequential RPCs
// succeed on the same gRPC connection (HTTP/2 multiplexing via stream IDs).
func TestGRPCFullRPC_MultipleSequential(t *testing.T) {
	prev := runtime.GOMAXPROCS(1)
	defer runtime.GOMAXPROCS(prev)

	sim, _ := core.NewSimulation(42, core.FIFOPolicy{})
	dialer := fake.NewFakeDialer(sim, core.NewSimTime(1))
	listener := dialer.RegisterListener("svc")

	h, cleanup := newGRPCTestHarness(t, dialer, listener)
	defer cleanup()

	// First RPC — establishes the HTTP/2 connection.
	rpcDone := make(chan struct{})
	var rpcErr error
	go func() {
		_, rpcErr = h.client.Check(context.Background(), &grpc_health_v1.HealthCheckRequest{})
		close(rpcDone)
	}()

	pumpUntil(t, sim, rpcDone, 500)

	if rpcErr != nil {
		t.Fatalf("first RPC error: %v", rpcErr)
	}
	t.Logf("First RPC succeeded; running 5 more on the same connection")

	// 5 more RPCs — HTTP/2 session is already established.
	const numSeq = 5
	for i := 0; i < numSeq; i++ {
		rpcDone2 := make(chan struct{})
		var resp2 *grpc_health_v1.HealthCheckResponse
		var err2 error
		go func() {
			resp2, err2 = h.client.Check(context.Background(), &grpc_health_v1.HealthCheckRequest{})
			close(rpcDone2)
		}()

		pumpUntil(t, sim, rpcDone2, 500)

		if err2 != nil {
			t.Fatalf("sequential RPC %d error: %v", i+1, err2)
		}
		if resp2.GetStatus() != grpc_health_v1.HealthCheckResponse_SERVING {
			t.Fatalf("sequential RPC %d: expected SERVING, got %v", i+1, resp2.GetStatus())
		}
	}
	t.Logf("PART 2 PASS: All %d sequential RPCs returned SERVING on same conn", numSeq)
}

// TestGRPCFullRPC_ConcurrentStreams validates that multiple concurrent RPCs
// complete successfully over the same connection (HTTP/2 stream multiplexing).
func TestGRPCFullRPC_ConcurrentStreams(t *testing.T) {
	prev := runtime.GOMAXPROCS(1)
	defer runtime.GOMAXPROCS(prev)

	sim, _ := core.NewSimulation(42, core.FIFOPolicy{})
	dialer := fake.NewFakeDialer(sim, core.NewSimTime(1))
	listener := dialer.RegisterListener("svc")

	h, cleanup := newGRPCTestHarness(t, dialer, listener)
	defer cleanup()

	// Establish connection first.
	connDone := make(chan struct{})
	go func() {
		h.client.Check(context.Background(), &grpc_health_v1.HealthCheckRequest{})
		close(connDone)
	}()
	pumpUntil(t, sim, connDone, 500)

	t.Logf("Connection established; launching 3 concurrent RPCs")

	const numConc = 3
	type result struct {
		status grpc_health_v1.HealthCheckResponse_ServingStatus
		err    error
	}
	results := make([]result, numConc)
	dones := make([]chan struct{}, numConc)

	for i := 0; i < numConc; i++ {
		dones[i] = make(chan struct{})
		idx := i
		go func() {
			resp, err := h.client.Check(context.Background(), &grpc_health_v1.HealthCheckRequest{})
			results[idx] = result{
				err: err,
			}
			if resp != nil {
				results[idx].status = resp.GetStatus()
			}
			close(dones[idx])
		}()
	}

	// Pump until all concurrent RPCs complete.
	for i := 0; i < numConc; i++ {
		pumpUntil(t, sim, dones[i], 500)
		if results[i].err != nil {
			t.Fatalf("concurrent RPC %d error: %v", i, results[i].err)
		}
		if results[i].status != grpc_health_v1.HealthCheckResponse_SERVING {
			t.Fatalf("concurrent RPC %d: expected SERVING, got %v", i, results[i].status)
		}
	}
	t.Logf("PART 3 PASS: All %d concurrent RPCs returned SERVING on same conn", numConc)
}

// TestGRPCFullRPC_Determinism runs the unary RPC scenario twice with the same
// seed and verifies deterministic results.
func TestGRPCFullRPC_Determinism(t *testing.T) {
	run := func(seed int64) (grpc_health_v1.HealthCheckResponse_ServingStatus, error) {
		prev := runtime.GOMAXPROCS(1)
		defer runtime.GOMAXPROCS(prev)

		sim, _ := core.NewSimulation(seed, core.FIFOPolicy{})
		dialer := fake.NewFakeDialer(sim, core.NewSimTime(1))
		listener := dialer.RegisterListener("svc")

		srv := grpc.NewServer()
		grpc_health_v1.RegisterHealthServer(srv, &simpleHealthServer{})

		serveDone := make(chan error, 1)
		go func() {
			serveDone <- srv.Serve(listener)
		}()
		runtime.Gosched()

		conn, err := grpc.NewClient("passthrough:///svc",
			grpc.WithTransportCredentials(insecure.NewCredentials()),
			grpc.WithContextDialer(dialer.DialContext),
		)
		if err != nil {
			return 0, err
		}
		defer conn.Close()

		// Non-blocking server stop (a goroutine blocked in FakeConn.Read
		// would stall srv.Stop).
		defer func() {
			done := make(chan struct{})
			go func() {
				srv.Stop()
				close(done)
			}()
			select {
			case <-done:
			case <-time.After(2 * time.Second):
			}
		}()

		client := grpc_health_v1.NewHealthClient(conn)

		rpcDone := make(chan struct{})
		var resp *grpc_health_v1.HealthCheckResponse
		var rpcErr error
		go func() {
			resp, rpcErr = client.Check(context.Background(), &grpc_health_v1.HealthCheckRequest{})
			close(rpcDone)
		}()

		for i := 0; i < 500; i++ {
			runtime.Gosched()
			sim.Run()
			sim.Advance(1)
			select {
			case <-rpcDone:
				if rpcErr != nil {
					return 0, rpcErr
				}
				return resp.GetStatus(), nil
			default:
			}
		}
		return 0, errors.New("timeout")
	}

	r1, err1 := run(99)
	r2, err2 := run(99)

	if err1 != nil || err2 != nil {
		t.Fatalf("determinism run errors: run1=%v, run2=%v", err1, err2)
	}
	if r1 != r2 {
		t.Fatalf("non-deterministic results: run1=%v, run2=%v", r1, r2)
	}
	if r1 != grpc_health_v1.HealthCheckResponse_SERVING {
		t.Fatalf("expected SERVING, got %v", r1)
	}
	t.Logf("PART 4 PASS: Determinism verified — both runs returned %v", r1)
}
