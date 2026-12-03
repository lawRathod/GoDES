package seam

import (
	"context"
	"io"
	"testing"
	"testing/synctest"
	"time"

	"github.com/lawRathod/GoDES/core"
	"github.com/lawRathod/GoDES/net/fake"
)

// TestLinkScopedDelay is the certificate for Fault.FromHost/ToHost: the added delay must apply to ONE direction of ONE link and to nothing else.
func TestLinkScopedDelay(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		sim, err := core.NewSimulation(3, core.FIFOPolicy{})
		if err != nil {
			t.Fatalf("sim: %v", err)
		}
		clock := func() core.SimTime { return core.SimTime(time.Since(time.Now()).Milliseconds()) }
		// Slowed: anything going TO b:1. Everything else keeps the nominal link.
		pol := Fault{Kind: "delay", DelayMs: 250, ToHost: "b:1"}.policy(sim, clock)

		cases := []struct {
			src, dst string
			want     core.SimTime
		}{
			{"a:1", "b:1", 250},                  // the scoped direction
			{"b:1", "a:1", 0},                    // the other direction of the same link
			{"a:1", "c:1", 0},                    // another link entirely
			{"client-to-b:1", "server-b:1", 250}, // the labelled form the transport actually passes
			{"a:2", "server-b:1", 250},           // a different source, same destination
			{"a:2", "server-b:10", 0},            // a DIFFERENT address that merely shares a prefix
		}
		for _, c := range cases {
			if got := pol.Latency(c.src, c.dst, nil); got != c.want {
				t.Errorf("Latency(%s->%s) = %d, want %d", c.src, c.dst, got, c.want)
			}
			if pol.ShouldDrop(c.src, c.dst, nil) {
				t.Errorf("a delay must not drop (%s->%s)", c.src, c.dst)
			}
		}

		// End to end through a real conn pair: a message to the scoped destination arrives late, one to a
		// different destination arrives at once.
		d := fake.NewFakeDialerWithPolicy(sim, pol)
		d.SetBubbleDelivery(func(delay core.SimTime, fn func()) {
			time.AfterFunc(time.Duration(delay.Int64())*time.Millisecond, fn)
		})
		slowL := d.RegisterListener("b:1")
		fastL := d.RegisterListener("c:1")
		for _, l := range []*fake.FakeListener{slowL, fastL} {
			go func(l *fake.FakeListener) {
				for {
					c, err := l.Accept()
					if err != nil {
						return
					}
					go func() { _, _ = io.Copy(c, c) }()
				}
			}(l)
		}

		measure := func(addr string) core.SimTime {
			c, err := d.DialContext(context.Background(), addr)
			if err != nil {
				t.Fatalf("dial %s: %v", addr, err)
			}
			defer c.Close()
			start := time.Now()
			if _, err := c.Write([]byte("x")); err != nil {
				t.Fatalf("write %s: %v", addr, err)
			}
			buf := make([]byte, 1)
			if _, err := io.ReadFull(c, buf); err != nil {
				t.Fatalf("read %s: %v", addr, err)
			}
			return core.SimTime(time.Since(start).Milliseconds())
		}
		slow := measure("b:1")
		fast := measure("c:1")
		// Drain the world before the bubble closes: the echo goroutines and the accept loops are parked on
		// conns, and a bubble cannot close with goroutines of its own still parked.
		_ = slowL.Close()
		_ = fastL.Close()
		_ = d.Close()
		for i := 0; i < 20; i++ {
			time.Sleep(10 * time.Millisecond) // virtual
			synctest.Wait()
		}
		// One round trip each: the scoped link pays the added delay twice (there and back), the other none.
		if slow < 500 {
			t.Errorf("round trip to the scoped host took %dms, want >= 500 (2x250)", slow)
		}
		if fast > 50 {
			t.Errorf("round trip to an unscoped host took %dms, want ~0", fast)
		}
		t.Logf("LINKDELAY scoped_round_trip=%dms unscoped=%dms", slow, fast)
	})
}
