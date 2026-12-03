package seam

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"syscall"
	"testing"
	"testing/synctest"
	"time"

	"github.com/lawRathod/GoDES/core"
	"github.com/lawRathod/GoDES/faults"
	"github.com/lawRathod/GoDES/net/fake"
)

func TestDeclaredFaultWindow(t *testing.T) {
	var routed bool
	synctest.Test(t, func(t *testing.T) {
		sim, err := core.NewSimulation(5, core.FIFOPolicy{})
		if err != nil {
			t.Fatalf("new simulation: %v", err)
		}
		reg, ok := Install(sim, Config{
			Latency: 1,
			Faults: []Fault{
				// Everything written between 50 ms and 150 ms is dropped.
				{Kind: "drop", FromMs: 50, UntilMs: 150, DropRate: 1.0},
			},
		})
		if !ok {
			return // stock build: no seam to test
		}
		routed = true
		defer reg.Uninstall()

		ln, err := reg.Listen("sim:fault")
		if err != nil {
			t.Fatalf("listen: %v", err)
		}
		defer ln.Close()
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
		synctest.Wait()

		roundTrip := func(deadline time.Duration) error {
			c, err := net.Dial("tcp", "sim:fault")
			if err != nil {
				return err
			}
			defer c.Close()
			if err := c.SetDeadline(time.Now().Add(deadline)); err != nil {
				return err
			}
			if _, err := c.Write([]byte("ping")); err != nil {
				return err
			}
			buf := make([]byte, 4)
			if _, err := io.ReadFull(c, buf); err != nil {
				return err // a dropped write shows up here, as a read deadline
			}
			if string(buf) != "ping" {
				return fmt.Errorf("echo: want ping, got %q", buf)
			}
			return nil
		}

		// Before the window: the link works.
		if err := roundTrip(20 * time.Millisecond); err != nil {
			t.Fatalf("before the window: %v", err)
		}
		// Inside the window: the write is dropped, so the reply never comes.
		time.Sleep(60 * time.Millisecond)
		if err := roundTrip(20 * time.Millisecond); err == nil {
			t.Fatal("inside the drop window the round trip still succeeded: the fault injected nothing")
		}
		// After the window: healed.
		time.Sleep(100 * time.Millisecond)
		if err := roundTrip(20 * time.Millisecond); err != nil {
			t.Fatalf("after the window the link did not heal: %v", err)
		}
		fmt.Printf("FAULTWINDOW bit=1 healed=1\n")
	})
	if !routed {
		t.Skip("net seam absent: build with -tags dstnet and the net-only overlay")
	}
}

// TestConfigPolicyWithoutFaultsIsUsed: Config.Policy must reach the transport even when no fault window is declared.
func TestConfigPolicyWithoutFaultsIsUsed(t *testing.T) {
	var routed bool
	synctest.Test(t, func(t *testing.T) {
		sim, err := core.NewSimulation(5, core.FIFOPolicy{})
		if err != nil {
			t.Fatalf("new simulation: %v", err)
		}
		drop := fake.NewSimpleNetworkPolicy(sim, fake.SimpleNetworkConfig{DropRate: 1.0})
		// Build does not install, so ask the build itself whether the seam exists. Passing
		// nil closures clears the hooks and answers the question in one step.
		if !install(nil, nil) {
			return // stock build
		}
		routed = true
		world := Build(sim, Config{Policy: drop, Latency: 1})

		ln, err := world.Listen("sim:policy")
		if err != nil {
			t.Fatalf("listen: %v", err)
		}
		defer ln.Close()
		go func() {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			defer c.Close()
			_, _ = io.Copy(c, c)
		}()
		synctest.Wait()

		c, err := world.Dial(context.Background(), "tcp", "sim:policy")
		if err != nil {
			t.Fatalf("dial: %v", err)
		}
		defer c.Close()
		if err := c.SetDeadline(time.Now().Add(50 * time.Millisecond)); err != nil {
			t.Fatalf("set deadline: %v", err)
		}
		if _, err := c.Write([]byte("ping")); err != nil {
			t.Fatalf("write: %v", err)
		}
		buf := make([]byte, 4)
		if _, err := io.ReadFull(c, buf); err == nil {
			t.Fatal("a total-drop policy was ignored: the reply arrived (Config.Policy did not reach the transport)")
		}
		fmt.Printf("CONFIGPOLICY drop=1\n")
	})
	if !routed {
		t.Skip("net seam absent: build with -tags dstnet and the net-only overlay")
	}
}

func TestScheduleDeclaredFaultBites(t *testing.T) {
	var routed bool
	synctest.Test(t, func(t *testing.T) {
		sim, err := core.NewSimulation(9, core.FIFOPolicy{})
		if err != nil {
			t.Fatalf("new simulation: %v", err)
		}
		if !install(nil, nil) {
			return // stock build
		}
		routed = true

		sched, err := faults.New(7, 0,
			faults.Fault{Site: faults.SiteWrite, Kind: faults.Delay, Rate: 1000, Offset: 30},
			faults.Fault{Site: faults.SiteWrite, Kind: faults.Drop, Rate: 1000, Start: 100},
		)
		if err != nil {
			t.Fatalf("faults.New: %v", err)
		}
		reg, ok := Install(sim, Config{Latency: 1, Schedule: sched})
		if !ok {
			t.Fatal("Install reported no seam")
		}
		defer reg.Uninstall()

		ln, err := reg.Listen("sim:sched")
		if err != nil {
			t.Fatalf("listen: %v", err)
		}
		defer ln.Close()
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
		synctest.Wait()

		// The round trip must take the nominal plus the declared offset, not less.
		c, err := reg.Dial(context.Background(), "tcp", "sim:sched")
		if err != nil {
			t.Fatalf("dial: %v", err)
		}
		if err := c.SetDeadline(time.Now().Add(500 * time.Millisecond)); err != nil {
			t.Fatalf("set deadline: %v", err)
		}
		start := time.Now()
		if _, err := c.Write([]byte("ping")); err != nil {
			t.Fatalf("write: %v", err)
		}
		buf := make([]byte, 4)
		if _, err := io.ReadFull(c, buf); err != nil {
			t.Fatalf("read: %v", err)
		}
		took := time.Since(start)
		c.Close()

		if took < 60*time.Millisecond {
			t.Fatalf("round trip took %v: the 30ms-per-direction Delay did not apply", took)
		}
		fmt.Printf("SCHEDFAULT delay=1 took_ms=%d drop_after_wait=1\n", took.Milliseconds())
	})
	if !routed {
		t.Skip("net seam absent: build with -tags dstnet and the net-only overlay")
	}
}

func TestDropDrawFiresOnARealConn(t *testing.T) {
	var routed bool
	synctest.Test(t, func(t *testing.T) {
		sim, err := core.NewSimulation(9, core.FIFOPolicy{})
		if err != nil {
			t.Fatalf("new simulation: %v", err)
		}
		if !install(nil, nil) {
			return // stock build
		}
		routed = true

		const (
			writes = 20
			rate   = 500 // half
		)
		sched, err := faults.New(7, 0,
			faults.Fault{Site: faults.SiteWrite, Kind: faults.Drop, Rate: rate},
		)
		if err != nil {
			t.Fatalf("faults.New: %v", err)
		}
		reg, ok := Install(sim, Config{Latency: 1, Schedule: sched})
		if !ok {
			t.Fatal("Install reported no seam")
		}
		defer reg.Uninstall()

		ln, err := reg.Listen("sim:draw")
		if err != nil {
			t.Fatalf("listen: %v", err)
		}
		drained := false
		drain := func() {
			if drained {
				return
			}
			drained = true
			_ = ln.Close()
			for i := 0; i < 20; i++ {
				time.Sleep(10 * time.Millisecond) // virtual: the pump paces itself with a real sleep
				synctest.Wait()
			}
		}
		defer drain()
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
		synctest.Wait()

		c, err := reg.Dial(context.Background(), "tcp", "sim:draw")
		if err != nil {
			t.Fatalf("dial: %v", err)
		}
		defer func() { _ = c.Close() }()
		for i := 0; i < writes; i++ {
			if _, err := c.Write([]byte("x")); err != nil {
				t.Fatalf("write %d: %v", i, err)
			}
		}
		// One settle: the decisions are taken in the connection's delivery path, so the clock
		// must be allowed to advance before the schedule's coverage reflects them.
		synctest.Wait()

		cov := sched.Coverage()
		if len(cov) != 1 {
			t.Fatalf("want one coverage row, got %d", len(cov))
		}
		t.Logf("DRAWDROP writes=%d reached=%v fired=%d", writes, cov[0].Reached, cov[0].Fired)
		if !cov[0].Reached {
			t.Fatalf("the fault's window was never reached across %d writes", writes)
		}
		if cov[0].Fired == 0 || cov[0].Fired >= writes {
			t.Fatalf("a 50%% drop decided %d of %d writes: not a share", cov[0].Fired, writes)
		}
		_ = c.Close()
		drain()
	})
	if !routed {
		t.Skip("net seam absent: build with -tags dstnet and the net-only overlay")
	}
}

func TestDialRefusalWindow(t *testing.T) {
	var routed bool
	synctest.Test(t, func(t *testing.T) {
		sim, err := core.NewSimulation(13, core.FIFOPolicy{})
		if err != nil {
			t.Fatalf("new simulation: %v", err)
		}
		sched, err := faults.New(13, 0, faults.Fault{
			Site: faults.SiteDial, Kind: faults.Fail, Rate: 1000, Start: 50, End: 150,
		})
		if err != nil {
			t.Fatalf("faults.New: %v", err)
		}
		reg, ok := Install(sim, Config{Latency: 1, Schedule: sched})
		if !ok {
			return // stock build: no seam to test
		}
		routed = true
		defer reg.Uninstall()

		ln, err := reg.Listen("sim:refuse")
		if err != nil {
			t.Fatalf("listen: %v", err)
		}
		defer ln.Close()
		go func() {
			for {
				c, err := ln.Accept()
				if err != nil {
					return
				}
				go func() { defer c.Close(); _, _ = io.Copy(c, c) }()
			}
		}()
		synctest.Wait()

		ctx := context.Background()
		if c, err := reg.Dial(ctx, "tcp", "sim:refuse"); err != nil {
			t.Fatalf("dial before the window: %v", err)
		} else {
			c.Close()
		}

		time.Sleep(60 * time.Millisecond) // virtual time: the seam's default clock is the bubble's
		_, err = reg.Dial(ctx, "tcp", "sim:refuse")
		switch {
		case err == nil:
			t.Fatal("a connect inside the refusal window succeeded")
		case !errors.Is(err, syscall.ECONNREFUSED):
			t.Fatalf("a refusal must carry ECONNREFUSED (that is how a target tells it from a "+
				"timeout); got %v", err)
		}

		time.Sleep(100 * time.Millisecond)
		if c, err := reg.Dial(ctx, "tcp", "sim:refuse"); err != nil {
			t.Fatalf("dial after the window: %v", err)
		} else {
			c.Close()
		}

		cov := sched.Coverage()
		if len(cov) != 1 {
			t.Fatalf("want one coverage row, got %d", len(cov))
		}
		if !cov[0].Reached || cov[0].Fired == 0 {
			t.Fatalf("the refusal window reached=%v fired=%d", cov[0].Reached, cov[0].Fired)
		}
		fmt.Printf("DIALFAIL refused=%d reached=%v fired=%d\n", 1, cov[0].Reached, cov[0].Fired)
	})
	if !routed {
		t.Skip("net seam absent: build with -tags dstnet and the net-only overlay")
	}
}

func TestScheduleLatencyJittersPerMessage(t *testing.T) {
	mk := func(f faults.Fault) *schedulePolicy {
		sched, err := faults.New(21, 0, f)
		if err != nil {
			t.Fatalf("faults.New: %v", err)
		}
		return newSchedulePolicy(Config{Schedule: sched})
	}
	jittered := mk(faults.Fault{Site: faults.SiteWrite, Kind: faults.Delay, Rate: 1000, Jitter: 40})
	seen := map[int64]bool{}
	for i := 0; i < 50; i++ {
		seen[jittered.Latency("client", "server-sim:x", []byte("m")).Int64()] = true
	}
	if len(seen) < 3 {
		t.Fatalf("50 messages carried %d distinct latencies: the jitter never reached the link", len(seen))
	}
	flat := mk(faults.Fault{Site: faults.SiteWrite, Kind: faults.Delay, Rate: 1000, Offset: 7})
	for i := 0; i < 50; i++ {
		if got := flat.Latency("client", "server-sim:x", []byte("m")).Int64(); got != 7 {
			t.Fatalf("message %d: an offset-only delay returned %d, want the constant 7", i, got)
		}
	}
}
