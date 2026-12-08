package fake

import (
	"io"
	"testing"
	"testing/synctest"
	"time"

	"github.com/lawRathod/GoDES/core"
)

func TestBubblePumpIsSpawnedOncePerConnAndKeepsFIFO(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		before := pumpSpawns.Load()
		sim, err := core.NewSimulation(1, core.FIFOPolicy{})
		if err != nil {
			t.Fatalf("sim: %v", err)
		}
		d := NewFakeDialer(sim, 0)
		d.SetBubbleDelivery(func(delay core.SimTime, fn func()) {
			time.AfterFunc(time.Duration(delay.Int64())*time.Millisecond, fn)
		})
		l := d.RegisterListener("127.0.0.1:7100")
		accepted := make(chan *FakeConn, 1)
		go func() {
			c, err := l.Accept()
			if err != nil {
				return
			}
			accepted <- c.(*FakeConn)
		}()
		client, err := d.DialContext(t.Context(), "127.0.0.1:7100")
		if err != nil {
			t.Fatalf("dial: %v", err)
		}
		server := <-accepted
		defer client.Close()

		const bursts, per = 3, 4
		var got []byte
		done := make(chan []byte, 1)
		go func() {
			buf := make([]byte, bursts*per)
			n := 0
			for n < len(buf) {
				m, err := server.Read(buf[n:])
				if err != nil {
					break
				}
				n += m
			}
			done <- buf[:n]
		}()

		sent := make([]byte, 0, bursts*per)
		for b := 0; b < bursts; b++ {
			for i := 0; i < per; i++ {
				v := byte(b*per + i)
				if _, err := client.Write([]byte{v}); err != nil {
					t.Fatalf("write %d: %v", b*per+i, err)
				}
				sent = append(sent, v)
			}
			// An idle gap: the queue drains, which is exactly when the old election ended the loop.
			synctest.Wait()
		}
		got = <-done
		if string(got) != string(sent) {
			t.Fatalf("arrival order %v, want write order %v", got, sent)
		}
		if spawned := pumpSpawns.Load() - before; spawned != 1 {
			t.Fatalf("delivery pumps started = %d, want 1 (one per conn, parked while idle)", spawned)
		}
	})
}

// TestBubbleZeroLatencyRoundTripsCostNoVirtualTime pins the delivery pump to a pure handoff: a
// zero-latency message must not advance the bubble's clock. The pump used to sleep 1 ms after every
// delivery, so this loop cost 99 ms of virtual time and inflated every hop by up to 1 ms.
func TestBubbleZeroLatencyRoundTripsCostNoVirtualTime(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		sim, err := core.NewSimulation(1, core.FIFOPolicy{})
		if err != nil {
			t.Fatalf("sim: %v", err)
		}
		d := NewFakeDialer(sim, 0)
		d.SetBubbleDelivery(func(delay core.SimTime, fn func()) {
			time.AfterFunc(time.Duration(delay.Int64())*time.Millisecond, fn)
		})
		l := d.RegisterListener("127.0.0.1:7101")
		accepted := make(chan *FakeConn, 1)
		go func() {
			c, err := l.Accept()
			if err != nil {
				return
			}
			accepted <- c.(*FakeConn)
		}()
		client, err := d.DialContext(t.Context(), "127.0.0.1:7101")
		if err != nil {
			t.Fatalf("dial: %v", err)
		}
		server := <-accepted
		defer client.Close()
		defer server.Close()

		// Echo every byte, so a reordered or lost delivery shows up as a wrong byte, not a hang.
		go func() {
			buf := make([]byte, 1)
			for {
				n, err := server.Read(buf)
				if err != nil {
					return
				}
				if _, err := server.Write(buf[:n]); err != nil {
					return
				}
			}
		}()

		start := time.Now() // virtual
		const roundTrips = 100
		buf := make([]byte, 1)
		for i := 0; i < roundTrips; i++ {
			want := byte(i)
			if _, err := client.Write([]byte{want}); err != nil {
				t.Fatalf("write %d: %v", i, err)
			}
			if _, err := io.ReadFull(client, buf); err != nil {
				t.Fatalf("read %d: %v", i, err)
			}
			if buf[0] != want {
				t.Fatalf("round trip %d echoed %d, want %d: deliveries were reordered", i, buf[0], want)
			}
		}
		// Burst the queue with separate writes, then drain: FIFO must hold across queued deliveries.
		const burst = 64
		payload := make([]byte, burst)
		for i := range payload {
			payload[i] = byte(roundTrips + i)
			if _, err := client.Write(payload[i : i+1]); err != nil {
				t.Fatalf("burst write %d: %v", i, err)
			}
		}
		got := make([]byte, burst)
		if _, err := io.ReadFull(client, got); err != nil {
			t.Fatalf("burst read: %v", err)
		}
		for i := range got {
			if got[i] != payload[i] {
				t.Fatalf("burst[%d] = %d, want %d: FIFO broken", i, got[i], payload[i])
			}
		}
		if elapsed := time.Since(start); elapsed > time.Millisecond {
			t.Fatalf("%d zero-latency round trips and a %d-byte burst advanced the virtual clock by %v; "+
				"the pump is pacing deliveries", roundTrips, burst, elapsed)
		} else {
			t.Logf("%d zero-latency round trips and a %d-byte burst took %v virtual", roundTrips, burst, elapsed)
		}
		// The pump must park when idle, not spin: Wait only returns once every bubble goroutine is
		// durably blocked, and a spinning pump never is.
		synctest.Wait()
		_ = client.Close()
		_ = server.Close()
		synctest.Wait()
	})
}
