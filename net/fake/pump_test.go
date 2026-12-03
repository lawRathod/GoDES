package fake

import (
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
