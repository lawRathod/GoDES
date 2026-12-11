package fake

import (
	"errors"
	"io"
	"net"
	"os"
	"runtime"
	"slices"
	"sync"
	"testing"
	"testing/synctest"
	"time"
)

// Compile-time interface checks.
var _ net.Conn = (*FakeConn)(nil)

func TestFakeAddrImplementsNetAddr(t *testing.T) {
	var _ net.Addr = FakeAddr{}
}

func TestFakeAddrNetworkAndString(t *testing.T) {
	a := NewFakeAddr("node:1")
	if a.Network() != "fake" {
		t.Fatalf("expected network=fake, got %s", a.Network())
	}
	if a.String() != "node:1" {
		t.Fatalf("expected string=node:1, got %s", a.String())
	}
}

func TestNewFakeConnPairAddresses(t *testing.T) {
	client, server := NewFakeConnPair("client:1", "server:1", 0)

	if client.LocalAddr().String() != "client:1" {
		t.Errorf("client local: want client:1, got %s", client.LocalAddr())
	}
	if server.LocalAddr().String() != "server:1" {
		t.Errorf("server local: want server:1, got %s", server.LocalAddr())
	}
	if client.RemoteAddr().String() != "server:1" {
		t.Errorf("client remote: want server:1, got %s", client.RemoteAddr())
	}
	if server.RemoteAddr().String() != "client:1" {
		t.Errorf("server remote: want client:1, got %s", server.RemoteAddr())
	}
}

func TestFakeConnWriteThenRead(t *testing.T) {
	client, server := NewFakeConnPair("c:1", "s:1", time.Duration(1)*time.Millisecond)
	msg := []byte("hello")
	n, err := client.Write(msg)
	if err != nil {
		t.Fatalf("Write error: %v", err)
	}
	if n != 5 {
		t.Fatalf("Write short: got %d, want 5", n)
	}

	buf := make([]byte, 1024)
	n, err = server.Read(buf)
	if err != nil {
		t.Fatalf("Read error: %v", err)
	}
	if string(buf[:n]) != "hello" {
		t.Fatalf("Read: want hello, got %q", string(buf[:n]))
	}
}

func TestFakeConnReadReturnsEOFAfterPeerClosed(t *testing.T) {
	client, server := NewFakeConnPair("c:1", "s:1", 0)
	if err := client.Close(); err != nil {
		t.Fatalf("Close error: %v", err)
	}
	buf := make([]byte, 10)
	_, err := server.Read(buf)
	if err == nil {
		t.Fatal("expected error reading from closed FakeConn")
	}
	if !errors.Is(err, io.EOF) {
		t.Fatalf("expected io.EOF, got %v", err)
	}
}

func TestFakeConnCloseUnblocksWrite(t *testing.T) {
	client, _ := NewFakeConnPair("c:1", "s:1", 0)
	if err := client.Close(); err != nil {
		t.Fatalf("Close error: %v", err)
	}
	_, err := client.Write([]byte("x"))
	if !errors.Is(err, net.ErrClosed) {
		t.Fatalf("expected net.ErrClosed on write to a locally closed conn, got %v", err)
	}
}

func TestFakeConnReadBlocksUntilDataArrives(t *testing.T) {
	prev := runtime.GOMAXPROCS(1)
	defer runtime.GOMAXPROCS(prev)
	client, server := NewFakeConnPair("c:1", "s:1", time.Duration(1)*time.Millisecond)

	done := make(chan struct{})
	go func() {
		buf := make([]byte, 5)
		n, err := server.Read(buf)
		if err != nil {
			t.Errorf("Read error: %v", err)
		}
		if string(buf[:n]) != "hello" {
			t.Errorf("got %q, want hello", string(buf[:n]))
		}
		close(done)
	}()

	runtime.Gosched() // let reader start and block on readCh

	client.Write([]byte("hello"))

	<-done
}

func TestFakeConnReadDeadlineExceeded(t *testing.T) {
	_, server := NewFakeConnPair("c:1", "s:1", 0)

	// Set read deadline in the past — check fires immediately.
	server.SetReadDeadline(time.Now().Add(-time.Second))

	buf := make([]byte, 1024)
	_, err := server.Read(buf)
	if err == nil {
		t.Fatal("expected deadline exceeded error")
	}
	if !errors.Is(err, ErrDeadlineExceeded) {
		t.Fatalf("expected ErrDeadlineExceeded, got %v", err)
	}
	if !errors.Is(err, os.ErrDeadlineExceeded) {
		t.Fatalf("a deadline error must unwrap to os.ErrDeadlineExceeded, got %v", err)
	}
}

func TestFakeConnReadBeforeDeadline(t *testing.T) {
	client, server := NewFakeConnPair("c:1", "s:1", time.Duration(1)*time.Millisecond)

	// Set read deadline far in the future
	server.SetReadDeadline(time.Now().Add(10 * time.Second))

	// Write data — delivered after 1ms
	client.Write([]byte("hello"))
	buf := make([]byte, 1024)
	n, err := server.Read(buf)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if string(buf[:n]) != "hello" {
		t.Fatalf("got %q", string(buf[:n]))
	}
}

func TestFakeConnWriteDeadlineExceeded(t *testing.T) {
	client, _ := NewFakeConnPair("c:1", "s:1", 0)

	// Set write deadline in the past
	client.SetWriteDeadline(time.Now().Add(-time.Second))
	_, err := client.Write([]byte("x"))
	if err == nil {
		t.Fatal("expected write deadline exceeded error")
	}
	if !errors.Is(err, ErrDeadlineExceeded) {
		t.Fatalf("expected ErrDeadlineExceeded, got %v", err)
	}
}

func TestFakeConnReadBlockedThenDeadlineFires(t *testing.T) {
	prev := runtime.GOMAXPROCS(1)
	defer runtime.GOMAXPROCS(prev)
	_, server := NewFakeConnPair("c:1", "s:1", 0)

	done := make(chan struct{})
	go func() {
		buf := make([]byte, 10)
		_, err := server.Read(buf)
		if !errors.Is(err, ErrDeadlineExceeded) {
			t.Errorf("want ErrDeadlineExceeded, got %v", err)
		}
		close(done)
	}()

	runtime.Gosched() // let reader start and block on readCh

	// Set a past deadline while Read is blocked — signalWakeup unblocks reader.
	server.SetReadDeadline(time.Now().Add(-time.Second))

	<-done
}

func TestFakeConnReadStaleDeadlineArmIsInert(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		client, server := NewFakeConnPair("c:1", "s:1", time.Duration(1)*time.Millisecond)
		defer func() {
			_ = client.Close()
			_ = server.Close()
			synctest.Wait()
		}()

		// Arm a deadline 50ms out, then reset to a far-future deadline
		// before it fires.
		server.SetReadDeadline(time.Now().Add(50 * time.Millisecond))
		server.SetReadDeadline(time.Now().Add(10 * time.Second))

		done := make(chan struct{})
		go func() {
			buf := make([]byte, 10)
			n, err := server.Read(buf)
			if err != nil {
				t.Errorf("stale arm must not surface ErrDeadlineExceeded, got %v", err)
			}
			if string(buf[:n]) != "hi" {
				t.Errorf("got %q, want hi", string(buf[:n]))
			}
			close(done)
		}()

		// Let the stale arm fire; it finds the deadline reset and must NOT
		// wake the reader.
		time.Sleep(60 * time.Millisecond)
		select {
		case <-done:
			t.Fatal("stale deadline arm woke the reader")
		default:
		}

		// Deliver data; the read completes normally (the reset deadline is far
		// in the future).
		if _, err := client.Write([]byte("hi")); err != nil {
			t.Fatalf("write: %v", err)
		}
		select {
		case <-done:
		case <-time.After(2 * time.Second):
			t.Fatal("read did not complete after data delivery")
		}
	})
}

func TestFakeConnReadBlockedWakesOnDeadlineExpiry(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		_, server := NewFakeConnPair("c:1", "s:1", 0)

		done := make(chan struct{})
		go func() {
			buf := make([]byte, 10)
			_, err := server.Read(buf)
			if !errors.Is(err, ErrDeadlineExceeded) {
				t.Errorf("want ErrDeadlineExceeded, got %v", err)
			}
			close(done)
		}()

		// Deadline that expires while the reader is blocked.
		server.SetReadDeadline(time.Now().Add(50 * time.Millisecond))

		// Advance the virtual clock past the deadline: the armed virtual
		// timer fires and wakes the blocked reader.
		time.Sleep(60 * time.Millisecond)

		select {
		case <-done:
		case <-time.After(2 * time.Second):
			t.Fatal("Read did not wake on deadline expiry (hang)")
		}
	})
}

// TestFakeConnReadDeadlineClearAfterFire verifies that clearing a read deadline
// after it fires allows reads to succeed again.
func TestFakeConnReadDeadlineClearAfterFire(t *testing.T) {
	client, server := NewFakeConnPair("c:1", "s:1", time.Duration(1)*time.Millisecond)

	// Set read deadline in the past.
	server.SetReadDeadline(time.Now().Add(-time.Second))

	// Read should fail — deadline already passed.
	buf := make([]byte, 1024)
	_, err := server.Read(buf)
	if err == nil {
		t.Fatal("expected first read to fail with deadline exceeded")
	}
	if !errors.Is(err, ErrDeadlineExceeded) {
		t.Fatalf("expected ErrDeadlineExceeded, got %v", err)
	}

	// Clear the deadline
	server.SetReadDeadline(time.Time{})

	// Now write data and deliver it
	client.Write([]byte("hello"))

	// Read should now succeed
	n, err := server.Read(buf)
	if err != nil {
		t.Fatalf("unexpected error after clearing deadline: %v", err)
	}
	if string(buf[:n]) != "hello" {
		t.Fatalf("got %q, want hello", string(buf[:n]))
	}
}

func TestFakeConnReadDeadlineResetAfterFire(t *testing.T) {
	client, server := NewFakeConnPair("c:1", "s:1", time.Duration(1)*time.Millisecond)

	// Set read deadline in the past.
	server.SetReadDeadline(time.Now().Add(-time.Second))

	// Read should fail — deadline already passed.
	buf := make([]byte, 1024)
	_, err := server.Read(buf)
	if err == nil {
		t.Fatal("expected first read to fail with deadline exceeded")
	}

	// Set a new read deadline far in the future
	server.SetReadDeadline(time.Now().Add(10 * time.Second))

	// Write data and deliver it
	client.Write([]byte("hello"))

	// Read should succeed — new deadline hasn't fired
	n, err := server.Read(buf)
	if err != nil {
		t.Fatalf("unexpected error after resetting deadline: %v", err)
	}
	if string(buf[:n]) != "hello" {
		t.Fatalf("got %q, want hello", string(buf[:n]))
	}
}

// TestFakeConnCloseUnblocksOwnBlockedRead verifies that Close on the endpoint
// the reader is blocked on reports net.ErrClosed, as a closed socket does.
func TestFakeConnCloseUnblocksOwnBlockedRead(t *testing.T) {
	prev := runtime.GOMAXPROCS(1)
	defer runtime.GOMAXPROCS(prev)
	client, server := NewFakeConnPair("c:1", "s:1", 0)
	_ = server // not needed; the client closes the conn the reader is on

	done := make(chan struct{})
	go func() {
		buf := make([]byte, 10)
		_, err := client.Read(buf)
		if !errors.Is(err, net.ErrClosed) {
			t.Errorf("want net.ErrClosed, got %v", err)
		}
		close(done)
	}()

	runtime.Gosched() // let reader start and block on readCh
	client.Close()    // close the same conn the reader is blocked on

	<-done
}

// TestFakeConnCloseSendsBufferedBytesBeforeEOF verifies the orderly-close
// contract: bytes accepted before Close reach the peer, and only then does its
// read report EOF. A close that dropped them would lose the last response a
// server writes before returning.
func TestFakeConnCloseSendsBufferedBytesBeforeEOF(t *testing.T) {
	client, server := NewFakeConnPair("c:1", "s:1", 0)
	if _, err := client.Write([]byte("bye")); err != nil {
		t.Fatalf("Write: %v", err)
	}
	if err := client.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	data, err := io.ReadAll(server)
	if err != nil {
		t.Fatalf("ReadAll: %v", err)
	}
	if string(data) != "bye" {
		t.Fatalf("read %q before EOF, want bye", data)
	}
}

// TestFakeConnAbortDropsQueuedBytesAndReportsEOF pins the crash boundary: an
// aborted endpoint keeps a dead-transport outcome (EOF, not net.ErrClosed) and
// never delivers the bytes it had queued.
func TestFakeConnAbortDropsQueuedBytesAndReportsEOF(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		client, server := NewFakeConnPair("c:1", "s:1", time.Hour)
		if _, err := client.Write([]byte("stale")); err != nil {
			t.Fatalf("Write: %v", err)
		}
		client.abort()

		buf := make([]byte, 8)
		n, err := server.Read(buf)
		if n != 0 || !errors.Is(err, io.EOF) {
			t.Fatalf("peer read after abort = %d, %v; want 0, EOF", n, err)
		}
		if _, err := client.Read(buf); !errors.Is(err, io.EOF) {
			t.Fatalf("owner read after abort = %v; want EOF, not a local-close error", err)
		}
	})
}

// TestFakeConnCloseUnblocksBlockedRead verifies that Close on one end
// wakes a Read blocked on the other end, causing it to return io.EOF.
func TestFakeConnCloseUnblocksBlockedRead(t *testing.T) {
	prev := runtime.GOMAXPROCS(1)
	defer runtime.GOMAXPROCS(prev)
	client, server := NewFakeConnPair("c:1", "s:1", 0)

	done := make(chan struct{})
	go func() {
		buf := make([]byte, 10)
		_, err := server.Read(buf)
		if err != io.EOF {
			t.Errorf("want io.EOF, got %v", err)
		}
		close(done)
	}()

	runtime.Gosched() // let reader start and block on readCh
	client.Close()

	<-done
}

// TestFakeConnBubbleDeliveryHonoursLatency pins the bubble path's use of the dialer's latency.
func TestFakeConnBubbleDeliveryHonoursLatency(t *testing.T) {
	const lat = 50 * time.Millisecond
	synctest.Test(t, func(t *testing.T) {
		c1, c2 := NewFakeConnPair("a", "b", lat)

		var mu sync.Mutex
		var delays []time.Duration
		deliver := func(delay time.Duration, fn func()) {
			mu.Lock()
			delays = append(delays, delay)
			mu.Unlock()
			if delay > 0 {
				time.AfterFunc(delay, fn)
				return
			}
			fn()
		}
		c1.deliver, c2.deliver = deliver, deliver

		start := time.Now() // virtual
		if _, err := c1.Write([]byte("x")); err != nil {
			t.Fatalf("write: %v", err)
		}
		buf := make([]byte, 1)
		if _, err := io.ReadFull(c2, buf); err != nil {
			t.Fatalf("read: %v", err)
		}
		elapsed := time.Since(start)

		defer func() {
			_ = c1.Close()
			_ = c2.Close()
			time.Sleep(5 * time.Millisecond)
		}()

		mu.Lock()
		sawLatency := slices.Contains(delays, lat)
		all := slices.Clone(delays)
		mu.Unlock()
		if !sawLatency {
			t.Fatalf("delivery primitive never saw the %v latency: saw %v", lat, all)
		}
		if want := lat; elapsed != want {
			t.Fatalf("virtual round trip was %v, want exactly the configured %v", elapsed, want)
		}
	})
}

// orderPolicy gives the message whose payload starts with "second" a much SMALLER latency than anything
// else, so nothing but the transport's own ordering can keep it behind the message written before it.
type orderPolicy struct{ slow, fast time.Duration }

func (p *orderPolicy) Latency(_, _ string, payload []byte) time.Duration {
	if len(payload) >= 6 && string(payload[:6]) == "second" {
		return p.fast
	}
	return p.slow
}

func (p *orderPolicy) ShouldDrop(string, string, []byte) bool { return false }

func TestFakeConnDelayedWriteHoldsBackLaterWrites(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		c1, c2 := NewFakeConnPairWithPolicy("a", "b", &orderPolicy{slow: 30 * time.Millisecond, fast: time.Millisecond})
		deliver := func(delay time.Duration, fn func()) {
			if delay > 0 {
				time.AfterFunc(delay, fn)
				return
			}
			fn()
		}
		c1.deliver, c2.deliver = deliver, deliver
		defer func() {
			_ = c1.Close()
			_ = c2.Close()
			synctest.Wait() // let the closed conn's goroutines park before the bubble ends
		}()

		if _, err := c1.Write([]byte("first")); err != nil {
			t.Fatalf("write first: %v", err)
		}
		time.Sleep(time.Millisecond) // put the 30ms message in flight before the 1ms one is written
		if _, err := c1.Write([]byte("second")); err != nil {
			t.Fatalf("write second: %v", err)
		}

		got := make([]byte, 11)
		if _, err := io.ReadFull(c2, got); err != nil {
			t.Fatalf("read: %v", err)
		}
		if string(got) != "firstsecond" {
			t.Fatalf("arrival order = %q: a later, faster write overtook an earlier delayed one, "+
				"which a byte stream cannot do -- this is stream corruption, not a delay", got)
		}
	})
}

func TestFakeConnZeroLatencyIsImmediate(t *testing.T) {
	c1, c2 := NewFakeConnPair("a", "b", 0)
	immediate := func(_ time.Duration, fn func()) { fn() }
	c1.deliver, c2.deliver = immediate, immediate
	if _, err := c1.Write([]byte("now")); err != nil {
		t.Fatalf("write: %v", err)
	}
	// No delivery tick was run: a zero-latency write is already readable.
	buf := make([]byte, 3)
	if _, err := io.ReadFull(c2, buf); err != nil {
		t.Fatalf("read without advancing the clock: %v", err)
	}
	if string(buf) != "now" {
		t.Fatalf("read %q, want \"now\"", buf)
	}
}
