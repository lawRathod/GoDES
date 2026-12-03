package seam

import (
	"fmt"
	"io"
	"net"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/lawRathod/GoDES/core"
)

func TestAddrSpaceEphemeralAllocation(t *testing.T) {
	var (
		addr1, addr2 string
		routed       bool
	)
	synctest.Test(t, func(t *testing.T) {
		sim, err := core.NewSimulation(7, core.FIFOPolicy{})
		if err != nil {
			t.Fatalf("new simulation: %v", err)
		}
		reg := New(sim, 1)
		reg.SetDelivery(func(delay core.SimTime, deliver func()) {
			time.AfterFunc(time.Duration(delay.Int64())*time.Millisecond, deliver)
		})
		reg.DeclareHost("127.0.0.1")
		if !reg.Install() {
			return // stock build: asserted after the bubble
		}
		routed = true
		defer reg.Uninstall()

		ln1, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatalf("listen :0: %v", err)
		}
		ln2, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatalf("listen :0 (second): %v", err)
		}
		addr1, addr2 = ln1.Addr().String(), ln2.Addr().String()

		// Allocated inside the simulated space, and distinct.
		_, p1, err := net.SplitHostPort(addr1)
		if err != nil {
			t.Fatalf("allocated address %q is not host:port: %v", addr1, err)
		}
		_, p2, err := net.SplitHostPort(addr2)
		if err != nil {
			t.Fatalf("allocated address %q is not host:port: %v", addr2, err)
		}
		if p1 == "0" || p2 == "0" || p1 == p2 {
			t.Fatalf("allocator gave %q and %q: want distinct non-zero ports", addr1, addr2)
		}

		// A dial to the reported address reaches the listener.
		go func() {
			c, err := ln1.Accept()
			if err != nil {
				return
			}
			defer c.Close()
			_, _ = io.Copy(c, c)
		}()
		synctest.Wait()
		c, err := net.Dial("tcp", addr1)
		if err != nil {
			t.Fatalf("dial to the allocated address %s: %v", addr1, err)
		}
		if _, err := c.Write([]byte("ping")); err != nil {
			t.Fatalf("write: %v", err)
		}
		buf := make([]byte, 4)
		if _, err := io.ReadFull(c, buf); err != nil {
			t.Fatalf("read: %v", err)
		}
		if got := string(buf); got != "ping" {
			t.Fatalf("echo through the allocated port: want %q, got %q", "ping", got)
		}

		defer func() {
			_ = c.Close()
			_ = ln1.Close()
			_ = ln2.Close()
			time.Sleep(5 * time.Millisecond)
		}()

		// A simulated host with nothing listening refuses, and says so.
		if _, err := net.Dial("tcp", "127.0.0.1:59999"); err == nil {
			t.Fatal("dial to an unlistened simulated port succeeded")
		} else if !strings.Contains(err.Error(), "no simulated endpoint") {
			t.Fatalf("refusal was %q: the seam did not produce it", err)
		}
	})

	if !routed {
		t.Skip("net seam absent: build with -tags dstseam and the overlay")
	}
	fmt.Printf("NETSEAMADDR p1=%s p2=%s refusal=1\n", addr1, addr2)
}

func TestLoopbackBlockIsSimulatedSpace(t *testing.T) {
	sim, err := core.NewSimulation(11, core.FIFOPolicy{})
	if err != nil {
		t.Fatalf("new simulation: %v", err)
	}
	reg := New(sim, 1)
	if !reg.Install() {
		t.Skip("net seam absent: build with -tags dstseam and the overlay")
	}
	defer reg.Uninstall()

	// A high port on an undeclared loopback address: nothing listens there, so a
	// kernel dial refuses immediately and a simulated one refuses with our text.
	const undeclared = "127.51.221.211:59999"

	_, errBefore := net.Dial("tcp", undeclared)
	if errBefore == nil {
		t.Fatalf("dial to %s unexpectedly succeeded", undeclared)
	}
	if strings.Contains(errBefore.Error(), "no simulated endpoint") {
		t.Fatalf("%s was already simulated space before DeclareLoopback: %v", undeclared, errBefore)
	}

	reg.DeclareLoopback()

	_, errAfter := net.Dial("tcp", undeclared)
	if errAfter == nil || !strings.Contains(errAfter.Error(), "no simulated endpoint") {
		t.Fatalf("%s did not become simulated space after DeclareLoopback: %v", undeclared, errAfter)
	}
	// A listener on an arbitrary loopback address is simulated too.
	ln, err := net.Listen("tcp", "127.9.9.9:0")
	if err != nil {
		t.Fatalf("listen on a loopback address after DeclareLoopback: %v", err)
	}
	defer ln.Close()
	if got := ln.Addr().String(); !strings.HasPrefix(got, "127.9.9.9:") {
		t.Fatalf("loopback listener reported %q", got)
	}
	fmt.Printf("NETSEAMLOOP undeclared_kernel=1 declared_simulated=1 listener=1\n")
}

func TestBypassReport(t *testing.T) {
	sim, err := core.NewSimulation(12, core.FIFOPolicy{})
	if err != nil {
		t.Fatalf("new simulation: %v", err)
	}
	reg := New(sim, 1)
	if !reg.Install() {
		t.Skip("net seam absent: build with -tags dstseam and the overlay")
	}
	defer reg.Uninstall()
	reg.DeclareLoopback()

	if got := reg.Bypasses(); len(got) != 0 {
		t.Fatalf("a fresh registry already reports bypasses: %v", got)
	}

	// TEST-NET-1: not local, so the bind fails immediately and the kernel is reached.
	if _, err := net.Listen("tcp", "192.0.2.1:0"); err == nil {
		t.Fatal("binding a non-local address unexpectedly succeeded")
	}
	if got := reg.Bypasses(); len(got) != 1 || !strings.Contains(got[0], "192.0.2.1:0") {
		t.Fatalf("first bypass not recorded as expected: %v", got)
	}
	// Recorded once per address, not once per call.
	if _, err := net.Listen("tcp", "192.0.2.1:0"); err == nil {
		t.Fatal("binding a non-local address unexpectedly succeeded (second call)")
	}
	if got := reg.Bypasses(); len(got) != 1 {
		t.Fatalf("the same bypass was recorded twice: %v", got)
	}
	// A different address is a different entry.
	if _, err := net.Listen("tcp", "198.51.100.1:0"); err == nil {
		t.Fatal("binding a non-local address unexpectedly succeeded (third call)")
	}
	if got := reg.Bypasses(); len(got) != 2 {
		t.Fatalf("second distinct bypass not recorded: %v", got)
	}
	// Declaring the address puts it back in the space: dials there are refused by
	// the seam, not by the kernel, so nothing new is recorded.
	reg.Declare("192.0.2.1:0")
	if got := reg.Bypasses(); len(got) != 2 {
		t.Fatalf("declaring changed the recorded set: %v", got)
	}
	fmt.Printf("NETSEAMBYPS recorded=2 deduped=1 distinct=2\n")
}
