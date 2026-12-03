package fake

import (
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/lawRathod/GoDES/core"
)

func TestBubbleWriteBlocksWhenPeerLags(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		sim, err := core.NewSimulation(1, core.FIFOPolicy{})
		if err != nil {
			t.Fatalf("new simulation: %v", err)
		}
		d := NewFakeDialer(sim, 0)
		// The seam's bubble path: deliveries are virtual timers, which is also what makes the writer's
		// wait a channel wait rather than an event-loop spin.
		d.SetBubbleDelivery(func(delay core.SimTime, fn func()) {
			time.AfterFunc(time.Duration(delay.Int64())*time.Millisecond, fn)
		})
		l := d.RegisterListener("127.0.0.1:7000")

		accepted := make(chan *FakeConn, 1)
		go func() {
			c, err := l.Accept()
			if err != nil {
				return
			}
			accepted <- c.(*FakeConn)
		}()
		client, err := d.DialContext(t.Context(), "127.0.0.1:7000")
		if err != nil {
			t.Fatalf("dial: %v", err)
		}
		server := <-accepted
		defer client.Close()
		defer server.Close()

		// Four times the buffer: a writer that is not bounded would hand all of it over at once.
		total := 4 * socketBufferBytes
		wrote := make(chan int, 1)
		go func() {
			n, _ := client.Write(make([]byte, total))
			wrote <- n
		}()

		// Quiesce: the writer must be parked with a partial write in flight, not finished.
		synctest.Wait()
		select {
		case n := <-wrote:
			t.Fatalf("Write(%d) returned after %d bytes with no reader: the send buffer is unbounded", total, n)
		default:
		}

		// Drain everything; the writer must then complete with all of it.
		buf := make([]byte, 32<<10)
		read := 0
		for read < total {
			n, err := server.Read(buf)
			if err != nil {
				t.Fatalf("read after %d bytes: %v", read, err)
			}
			read += n
			if read > total {
				t.Fatalf("read %d bytes for a %d-byte write", read, total)
			}
		}
		select {
		case n := <-wrote:
			if n != total {
				t.Fatalf("Write returned %d of %d bytes", n, total)
			}
			t.Logf("BPARK writer parked, then completed all %d bytes as the peer drained (buffer %d)", n, socketBufferBytes)
		case <-time.After(2 * time.Second):
			t.Fatal("Write never completed after the peer read everything")
		}
		_ = client.Close()
		_ = server.Close()
		time.Sleep(5 * time.Millisecond)
		synctest.Wait()
	})
}

// TestBubbleWriteUnblocksOnClose: a writer parked for buffer space must not wait for a reader that will
// never come. Closing either end releases it with EOF.
func TestBubbleWriteUnblocksOnClose(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		sim, err := core.NewSimulation(1, core.FIFOPolicy{})
		if err != nil {
			t.Fatalf("new simulation: %v", err)
		}
		d := NewFakeDialer(sim, 0)
		d.SetBubbleDelivery(func(delay core.SimTime, fn func()) {
			time.AfterFunc(time.Duration(delay.Int64())*time.Millisecond, fn)
		})
		l := d.RegisterListener("127.0.0.1:7001")
		var wg sync.WaitGroup
		wg.Add(1)
		accepted := make(chan *FakeConn, 1)
		go func() {
			defer wg.Done()
			c, err := l.Accept()
			if err != nil {
				return
			}
			accepted <- c.(*FakeConn)
		}()
		client, err := d.DialContext(t.Context(), "127.0.0.1:7001")
		if err != nil {
			t.Fatalf("dial: %v", err)
		}
		server := <-accepted
		defer server.Close()

		errCh := make(chan error, 1)
		go func() {
			_, werr := client.Write(make([]byte, 4*socketBufferBytes))
			errCh <- werr
		}()
		synctest.Wait()
		select {
		case werr := <-errCh:
			t.Fatalf("write returned %v before the close", werr)
		default:
		}
		_ = client.Close()
		select {
		case werr := <-errCh:
			t.Logf("BPARK parked writer released on close with %v", werr)
		case <-time.After(2 * time.Second):
			t.Fatal("a parked writer was not released by Close")
		}
		wg.Wait()
		// Settle, as in the test above: the pump's 1 ms pacing sleep must expire before the bubble closes.
		_ = server.Close()
		time.Sleep(5 * time.Millisecond)
		synctest.Wait()
	})
}
