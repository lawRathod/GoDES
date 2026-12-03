package fake

import (
	"context"
	"testing"
	"testing/synctest"
	"time"

	"github.com/lawRathod/GoDES/core"
)

// TestPartitionCannotSeparateAListenerPair is the certificate for a defect that makes a whole fault primitive inert on any listener-backed target.
func TestPartitionCannotSeparateAListenerPair(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		sim, err := core.NewSimulation(1, core.FIFOPolicy{})
		if err != nil {
			t.Fatalf("sim: %v", err)
		}
		// A group function that separates the two ends of a listener pair however it is written: role-based.
		roleGroups := func(host string) int {
			if len(host) >= 9 && host[:9] == "client-to" {
				return 0
			}
			return 1
		}
		pol := NewPartitionPolicy(func() core.SimTime { return 100 }, PartitionConfig{
			StartMs: 0, EndMs: 10_000, GroupFn: roleGroups,
		})
		// The labels the listener path actually assigns for a dial to 127.0.0.1:40000.
		src, dst := "client-to-127.0.0.1:40000", "server-127.0.0.1:40000"
		if pol.ShouldDrop(src, dst, nil) {
			t.Logf("a ROLE-based split does drop: the primitive can separate roles, not peers")
		}
		// And the split a bench would actually write -- by PEER address -- cannot:
		peerGroups := func(host string) int {
			if host == "127.0.0.1:40000" || len(host) > 10 && host[len(host)-len("127.0.0.1:40000"):] == "127.0.0.1:40000" {
				return 1
			}
			return 0
		}
		peerPol := NewPartitionPolicy(func() core.SimTime { return 100 }, PartitionConfig{
			StartMs: 0, EndMs: 10_000, GroupFn: peerGroups,
		})
		if peerPol.ShouldDrop(src, dst, nil) {
			t.Fatal("unexpected: a peer-address group split dropped a listener-pair message")
		}
		t.Logf("PARTITIONINERT src=%q dst=%q group=%d/%d -> delivered",
			src, dst, peerGroups(src), peerGroups(dst))

		// End to end, so the claim is not about the policy in isolation: a dial through a registered listener
		// with that partition armed delivers its message.
		d := NewFakeDialerWithPolicy(sim, peerPol)
		d.SetBubbleDelivery(func(delay core.SimTime, fn func()) {
			time.AfterFunc(time.Duration(delay.Int64())*time.Millisecond, fn)
		})
		l := d.RegisterListener("127.0.0.1:40000")
		got := make(chan struct{}, 1)
		go func() {
			c, err := l.Accept()
			if err != nil {
				return
			}
			buf := make([]byte, 1)
			if _, err := c.Read(buf); err == nil {
				got <- struct{}{}
			}
		}()
		c, err := d.DialContext(context.Background(), "127.0.0.1:40000")
		if err != nil {
			t.Fatalf("dial: %v", err)
		}
		if _, err := c.Write([]byte("x")); err != nil {
			t.Fatalf("write: %v", err)
		}
		select {
		case <-got:
			t.Logf("PARTITIONINERT message DELIVERED through an armed partition (the fault is inert)")
		case <-time.After(2 * time.Second):
			t.Fatal("the message did not arrive: the partition did bite, contradicting the claim")
		}
		_ = c.Close()
		_ = l.Close()
		for i := 0; i < 20; i++ {
			time.Sleep(10 * time.Millisecond)
			synctest.Wait()
		}
	})
}
