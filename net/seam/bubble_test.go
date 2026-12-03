package seam

import (
	"fmt"
	"io"
	"net"
	"testing"
	"testing/synctest"
	"time"

	"github.com/lawRathod/GoDES/core"
)

const (
	testAddr    = "sim:1"
	testLatency = core.SimTime(100) // ms, one way
)

func TestBubbleTransport(t *testing.T) {
	var (
		virtual time.Duration
		routed  bool
	)
	wallStart := time.Now() // real: this side of the bubble

	synctest.Test(t, func(t *testing.T) {
		sim, err := core.NewSimulation(42, core.FIFOPolicy{})
		if err != nil {
			t.Fatalf("new simulation: %v", err)
		}
		reg := New(sim, testLatency)
		reg.SetDelivery(func(delay core.SimTime, deliver func()) {
			time.AfterFunc(time.Duration(delay.Int64())*time.Millisecond, deliver)
		})
		if !reg.Install() {
			return // stock build: no seam to install onto; asserted after the bubble
		}
		routed = true

		ln, err := reg.Listen(testAddr)
		if err != nil {
			t.Fatalf("listen %s: %v", testAddr, err)
		}
		go func() {
			for {
				c, err := ln.Accept()
				if err != nil {
					return
				}
				go func() {
					defer c.Close()
					_, _ = io.Copy(c, c)
				}()
			}
		}()
		// Let the accept loop reach its blocking point before anything is dialed.
		synctest.Wait()

		start := time.Now() // virtual from here on
		c, err := net.Dial("tcp", testAddr)
		if err != nil {
			t.Fatalf("dial %s: %v", testAddr, err)
		}
		if _, err := c.Write([]byte("ping")); err != nil {
			t.Fatalf("write: %v", err)
		}
		buf := make([]byte, 4)
		if _, err := io.ReadFull(c, buf); err != nil {
			t.Fatalf("read: %v", err)
		}
		virtual = time.Since(start)

		defer func() {
			_ = c.Close()
			_ = ln.Close()
			time.Sleep(5 * time.Millisecond) // virtual: drain the pumps
		}()

		if got := string(buf); got != "ping" {
			t.Fatalf("echo: want %q, got %q", "ping", got)
		}
	})

	wallMs := time.Since(wallStart).Milliseconds()
	if wallMs == 0 {
		wallMs = 1 // a sub-millisecond bubble must not read as x=+Inf
	}
	if !routed {
		t.Skip("net seam absent: build with -tags dstseam and the overlay")
	}
	fmt.Printf("NETSEAMDES addr=%s virtual_ms=%d wall_ms=%d x=%.1f\n",
		testAddr, virtual.Milliseconds(), wallMs,
		float64(virtual.Milliseconds())/float64(wallMs))

	want := time.Duration(2*testLatency.Int64()) * time.Millisecond
	if virtual < want {
		t.Fatalf("bubble advanced %v of virtual time for a two-way %v round trip: "+
			"the DES delays were not realized as virtual timers", virtual, want)
	}
}
