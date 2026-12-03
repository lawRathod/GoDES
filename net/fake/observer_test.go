package fake

import (
	"context"
	"runtime"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/lawRathod/GoDES/core"
)

// captureObserver records every WriteObs it receives.
type captureObserver struct {
	mu  sync.Mutex
	obs []WriteObs
}

func (o *captureObserver) OnWrite(obs WriteObs) {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.obs = append(o.obs, obs)
}

func (o *captureObserver) snapshot() []WriteObs {
	o.mu.Lock()
	defer o.mu.Unlock()
	return append([]WriteObs(nil), o.obs...)
}

// TestObserverReceivesEveryWrite asserts the observer is called once per successful Write with the conn labels, payload length, and DES sim-time timestamp.
func TestObserverReceivesEveryWrite(t *testing.T) {
	sim, _ := core.NewSimulation(42, core.FIFOPolicy{})
	client, _ := NewFakeConnPair(sim, "c:1", "s:1", core.NewSimTime(1))
	obs := &captureObserver{}
	client.SetTransportObserver(obs)

	msgs := []string{"hello", "world", "foo"}
	for _, m := range msgs {
		if _, err := client.Write([]byte(m)); err != nil {
			t.Fatalf("Write(%q): %v", m, err)
		}
	}
	got := obs.snapshot()
	if len(got) != len(msgs) {
		t.Fatalf("got %d obs, want %d", len(got), len(msgs))
	}
	for i, m := range msgs {
		if got[i].Conn != "c:1" {
			t.Errorf("obs %d Conn: got %q, want c:1", i, got[i].Conn)
		}
		if got[i].Peer != "s:1" {
			t.Errorf("obs %d Peer: got %q, want s:1", i, got[i].Peer)
		}
		if got[i].Len != len(m) {
			t.Errorf("obs %d Len: got %d, want %d", i, got[i].Len, len(m))
		}
		if got[i].TsMs != sim.Now().Int64() {
			t.Errorf("obs %d TsMs: got %d, want sim now %d", i, got[i].TsMs, sim.Now().Int64())
		}
		if got[i].Queued != 0 {
			t.Errorf("obs %d Queued: got %d, want 0 (DES mode)", i, got[i].Queued)
		}
	}
}

// TestObserverConnSeqMonotonic asserts each connection numbers its observed writes monotonically from 1, independently of other connections.
func TestObserverConnSeqMonotonic(t *testing.T) {
	sim, _ := core.NewSimulation(42, core.FIFOPolicy{})
	c1, _ := NewFakeConnPair(sim, "a:1", "a:2", core.NewSimTime(0))
	c2, _ := NewFakeConnPair(sim, "b:1", "b:2", core.NewSimTime(0))
	obs1 := &captureObserver{}
	obs2 := &captureObserver{}
	c1.SetTransportObserver(obs1)
	c2.SetTransportObserver(obs2)

	for i := 0; i < 3; i++ {
		if _, err := c1.Write([]byte("x")); err != nil {
			t.Fatalf("c1 write %d: %v", i, err)
		}
		if _, err := c2.Write([]byte("y")); err != nil {
			t.Fatalf("c2 write %d: %v", i, err)
		}
	}
	got1 := obs1.snapshot()
	got2 := obs2.snapshot()
	for i, o := range got1 {
		if o.ConnSeq != uint64(i+1) {
			t.Errorf("conn1 seq: got %d, want %d", o.ConnSeq, i+1)
		}
	}
	for i, o := range got2 {
		if o.ConnSeq != uint64(i+1) {
			t.Errorf("conn2 seq: got %d, want %d", o.ConnSeq, i+1)
		}
	}
	if got1[0].TsMs < 0 {
		t.Errorf("TsMs negative: %d", got1[0].TsMs)
	}
}

// TestObserverQueuedReflectsPending asserts the bubble-path Queued field
// reports the deliveries already queued behind this write.
func TestObserverQueuedReflectsPending(t *testing.T) {
	prev := runtime.GOMAXPROCS(1)
	defer runtime.GOMAXPROCS(prev)

	sim, _ := core.NewSimulation(42, core.FIFOPolicy{})
	client, server := NewFakeConnPair(sim, "c:1", "s:1", core.NewSimTime(0))
	obs := &captureObserver{}
	client.SetTransportObserver(obs)

	entered := make(chan struct{}, 8)
	release := make(chan struct{})
	delivered := make(chan struct{}, 8)
	client.deliver = func(_ core.SimTime, fn func()) {
		entered <- struct{}{}
		<-release
		fn()
		delivered <- struct{}{}
	}

	if _, err := client.Write([]byte("w1")); err != nil {
		t.Fatalf("w1: %v", err)
	}
	<-entered // FIFO loop is now blocked inside deliver with w1
	if _, err := client.Write([]byte("w2")); err != nil {
		t.Fatalf("w2: %v", err)
	}
	if _, err := client.Write([]byte("w3")); err != nil {
		t.Fatalf("w3: %v", err)
	}

	got := obs.snapshot()
	if len(got) != 3 {
		t.Fatalf("got %d obs, want 3", len(got))
	}
	if got[0].Queued != 0 {
		t.Errorf("w1 Queued: got %d, want 0", got[0].Queued)
	}
	// w1 was popped by the FIFO loop before blocking, so w2 sees an empty
	// queue; w3 sees w2 still pending.
	if got[1].Queued != 0 {
		t.Errorf("w2 Queued: got %d, want 0", got[1].Queued)
	}
	if got[2].Queued != 1 {
		t.Errorf("w3 Queued: got %d, want 1", got[2].Queued)
	}

	// Drain the queue: release the blocked deliveries and wait for all
	// three fn() completions. The peer must then hold all 6 bytes.
	close(release)
	for i := 0; i < 3; i++ {
		<-delivered
	}
	if got := server.recvBytes(); got != 6 {
		t.Errorf("peer received %d bytes, want 6", got)
	}
	for i := 0; i < 1000 && client.queuePending(); i++ {
		time.Sleep(time.Millisecond)
	}
	if client.queuePending() {
		t.Fatal("FIFO loop did not drain after release")
	}
}

// queuePending reports whether the bubble FIFO delivery queue still holds a delivery. Lock-protected:
// the pump mutates the queue under deliverMu.
func (c *FakeConn) queuePending() bool {
	c.deliverMu.Lock()
	defer c.deliverMu.Unlock()
	return len(c.deliverQueue) > 0
}

// recvBytes returns the peer's received byte count. Lock-protected: the
// bubble goroutine writes readBuf under mu.
func (c *FakeConn) recvBytes() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.readBuf.Len()
}

// TestObserverNilIsZeroCost asserts a nil observer leaves Write behavior
// untouched: no panic, no observer calls.
func TestObserverNilIsZeroCost(t *testing.T) {
	sim, _ := core.NewSimulation(42, core.FIFOPolicy{})
	client, _ := NewFakeConnPair(sim, "c:1", "s:1", core.NewSimTime(0))
	obs := &captureObserver{}
	client.SetTransportObserver(obs)
	client.SetTransportObserver(nil) // disable again

	if _, err := client.Write([]byte("x")); err != nil {
		t.Fatalf("Write: %v", err)
	}
	if got := obs.snapshot(); len(got) != 0 {
		t.Fatalf("nil observer still received %d obs", len(got))
	}
}

func TestDialerPropagatesObserver(t *testing.T) {
	sim, _ := core.NewSimulation(42, core.FIFOPolicy{})
	dialer := NewFakeDialer(sim, core.NewSimTime(0))
	obs := &captureObserver{}
	dialer.SetTransportObserver(obs)

	// Listener path.
	l := dialer.RegisterListener("srv")
	client, err := dialer.DialContext(context.TODO(), "srv")
	if err != nil {
		t.Fatalf("dial listener: %v", err)
	}
	server := <-l.acceptCh
	if _, err := client.Write([]byte("abc")); err != nil {
		t.Fatalf("listener conn write: %v", err)
	}
	if _, err := server.Write([]byte("xyz")); err != nil {
		t.Fatalf("listener server-side write: %v", err)
	}
	// Legacy registry path.
	client2, err := dialer.DialContext(context.TODO(), "srv2")
	if err != nil {
		t.Fatalf("dial legacy: %v", err)
	}
	if _, err := client2.Write([]byte("def")); err != nil {
		t.Fatalf("legacy conn write: %v", err)
	}

	got := obs.snapshot()
	if len(got) != 3 {
		t.Fatalf("got %d obs, want 3 (client + server ends observe)", len(got))
	}
	seen := map[string]bool{}
	for _, o := range got {
		seen[o.Conn] = true
	}
	for _, want := range []string{"client-to-srv", "server-srv", "client-to-srv2"} {
		if !seen[want] {
			t.Errorf("missing obs on %q, got %v", want, got)
		}
	}
}

// TestBubbleTsMsNonDecreasing asserts bubble-mode write timestamps are
// non-decreasing on the virtual clock.
func TestBubbleTsMsNonDecreasing(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		sim, _ := core.NewSimulation(42, core.FIFOPolicy{})
		client, _ := NewFakeConnPair(sim, "c:1", "s:1", core.NewSimTime(0))
		defer client.Close()
		obs := &captureObserver{}
		client.SetTransportObserver(obs)
		client.deliver = func(_ core.SimTime, fn func()) {
			time.AfterFunc(0, fn)
		}

		for i := 0; i < 3; i++ {
			if _, err := client.Write([]byte("x")); err != nil {
				t.Fatalf("write %d: %v", i, err)
			}
			time.Sleep(time.Millisecond) // advance the virtual clock
		}
		got := obs.snapshot()
		if len(got) != 3 {
			t.Fatalf("got %d obs, want 3", len(got))
		}
		for i := 1; i < len(got); i++ {
			if got[i].TsMs < got[i-1].TsMs {
				t.Errorf("TsMs regressed: obs[%d]=%d < obs[%d]=%d", i, got[i].TsMs, i-1, got[i-1].TsMs)
			}
		}
		if got[0].TsMs < 0 {
			t.Errorf("TsMs negative: %d", got[0].TsMs)
		}
	})
}
