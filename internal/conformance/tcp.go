package conformance

import (
	"io"
	"net"
	"time"
)

// tcpServer is one listener and the transcript its node produces. The listener
// is handed to the case goroutine so it can close it even when a dial fails.
type tcpServer struct {
	ln   net.Listener
	done chan []string
}

// startTCPServer listens on a fresh loopback port on node and runs handler for
// the first accepted connection.
func startTCPServer(env Env, node string, handler func(net.Conn) []string) *tcpServer {
	lnCh := make(chan net.Listener, 1)
	done := make(chan []string, 1)
	env.Node(node, func() {
		ln, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			lnCh <- nil
			done <- []string{Fact("listen", Kind(err))}
			return
		}
		lnCh <- ln
		defer closeLater(ln)
		c, err := ln.Accept()
		if err != nil {
			done <- []string{Fact("accept", Kind(err))}
			return
		}
		defer closeLater(c)
		done <- handler(c)
	})
	return &tcpServer{ln: <-lnCh, done: done}
}

// dial connects to the server. When the listener never came up or the dial
// fails, it closes the listener and returns the facts to report.
func (s *tcpServer) dial() (net.Conn, []string) {
	if s.ln == nil {
		return nil, <-s.done
	}
	c, err := net.Dial("tcp", s.ln.Addr().String())
	if err != nil {
		_ = s.ln.Close()
		facts := []string{Fact("dial", Kind(err))}
		return nil, append(facts, <-s.done...)
	}
	return c, nil
}

func (s *tcpServer) result() []string { return <-s.done }

// tcpReset: a connection that receives an RST reports ECONNRESET on a blocked
// read, as a host socket does.
var tcpReset = Case{
	Name: "tcp/reset",
	Node: "tcp-reset-client",
	Run: func(env Env) []string {
		connCh := make(chan net.Conn, 1)
		release := make(chan struct{})
		srv := startTCPServer(env, "tcp-reset-server", func(c net.Conn) []string {
			connCh <- c
			<-release
			return nil
		})
		c, facts := srv.dial()
		if c == nil {
			return facts
		}
		defer closeLater(c)
		serverConn := <-connCh

		read := make(chan error, 1)
		go func() {
			buf := make([]byte, 1)
			_, err := c.Read(buf)
			read <- err
		}()
		time.Sleep(20 * time.Millisecond)
		env.Reset(serverConn)
		err := <-read
		close(release)
		_ = srv.result()
		return []string{Fact("read", Kind(err))}
	},
	Want: []string{"read=ECONNRESET"},
}

// tcpEOFOnClose: a peer's orderly close turns into EOF after every byte it sent.
var tcpEOFOnClose = Case{
	Name: "tcp/eof-on-close",
	Run: func(env Env) []string {
		srv := startTCPServer(env, "tcp-eof-server", func(c net.Conn) []string {
			_, err := c.Write([]byte("bye"))
			return []string{Fact("write", Kind(err))}
		})
		c, facts := srv.dial()
		if c == nil {
			return facts
		}
		defer closeLater(c)
		data, err := io.ReadAll(c)
		facts = []string{Fact("data", string(data)), Fact("readall", Kind(err))}
		buf := make([]byte, 1)
		_, after := c.Read(buf)
		facts = append(facts, Fact("read-after-eof", Kind(after)))
		return append(facts, srv.result()...)
	},
	Want: []string{"data=bye", "readall=nil", "read-after-eof=EOF", "write=nil"},
}

// tcpLocalCloseWhileReading: a close on the reading endpoint reports
// net.ErrClosed to that read, while the peer sees EOF.
var tcpLocalCloseWhileReading = Case{
	Name: "tcp/local-close-while-reading",
	Run: func(env Env) []string {
		release := make(chan struct{})
		srv := startTCPServer(env, "tcp-selfclose-server", func(c net.Conn) []string {
			<-release
			buf := make([]byte, 1)
			_, err := c.Read(buf)
			return []string{Fact("peer-read", Kind(err))}
		})
		c, facts := srv.dial()
		if c == nil {
			return facts
		}
		read := make(chan error, 1)
		go func() {
			buf := make([]byte, 1)
			_, err := c.Read(buf)
			read <- err
		}()
		time.Sleep(20 * time.Millisecond)
		closeErr := c.Close()
		err := <-read
		close(release)
		facts = []string{Fact("close", Kind(closeErr)), Fact("read", Kind(err))}
		return append(facts, srv.result()...)
	},
	Want: []string{"close=nil", "read=net.ErrClosed", "peer-read=EOF"},
}

// tcpReadDeadlineExpiry: a read deadline that passes reports a timeout both as
// a net.Error and as os.ErrDeadlineExceeded.
var tcpReadDeadlineExpiry = Case{
	Name: "tcp/read-deadline-expiry",
	Run: func(env Env) []string {
		release := make(chan struct{})
		srv := startTCPServer(env, "tcp-readdeadline-server", func(c net.Conn) []string {
			<-release
			return nil
		})
		c, facts := srv.dial()
		if c == nil {
			return facts
		}
		defer closeLater(c)
		if err := c.SetReadDeadline(time.Now().Add(20 * time.Millisecond)); err != nil {
			return []string{Fact("set-deadline", Kind(err))}
		}
		buf := make([]byte, 1)
		_, err := c.Read(buf)
		facts = []string{Fact("read", Kind(err)), Fact("timeout", TimedOut(err))}
		close(release)
		_ = srv.result()
		return facts
	},
	Want: []string{"read=os.ErrDeadlineExceeded", "timeout=true"},
}

// tcpReadDeadlineExtension: extending a deadline that has not expired keeps the
// read alive until the peer writes.
var tcpReadDeadlineExtension = Case{
	Name: "tcp/read-deadline-extension",
	Run: func(env Env) []string {
		srv := startTCPServer(env, "tcp-extension-server", func(c net.Conn) []string {
			time.Sleep(50 * time.Millisecond)
			_, err := c.Write([]byte("late"))
			return []string{Fact("write", Kind(err))}
		})
		c, facts := srv.dial()
		if c == nil {
			return facts
		}
		defer closeLater(c)
		if err := c.SetReadDeadline(time.Now().Add(20 * time.Millisecond)); err != nil {
			return []string{Fact("set-deadline", Kind(err))}
		}
		time.Sleep(10 * time.Millisecond)
		if err := c.SetReadDeadline(time.Now().Add(200 * time.Millisecond)); err != nil {
			return []string{Fact("extend-deadline", Kind(err))}
		}
		buf := make([]byte, 4)
		n, err := io.ReadFull(c, buf)
		facts = []string{Fact("read", string(buf[:n])), Fact("read-error", Kind(err))}
		return append(facts, srv.result()...)
	},
	Want: []string{"read=late", "read-error=nil", "write=nil"},
}

// tcpReadDeadlineInThePast: a deadline already in the past times out at once.
var tcpReadDeadlineInThePast = Case{
	Name: "tcp/read-deadline-in-the-past",
	Run: func(env Env) []string {
		release := make(chan struct{})
		srv := startTCPServer(env, "tcp-pastdeadline-server", func(c net.Conn) []string {
			<-release
			return nil
		})
		c, facts := srv.dial()
		if c == nil {
			return facts
		}
		defer closeLater(c)
		if err := c.SetReadDeadline(time.Now().Add(-time.Second)); err != nil {
			return []string{Fact("set-deadline", Kind(err))}
		}
		buf := make([]byte, 1)
		_, err := c.Read(buf)
		facts = []string{Fact("read", Kind(err)), Fact("timeout", TimedOut(err))}
		close(release)
		_ = srv.result()
		return facts
	},
	Want: []string{"read=os.ErrDeadlineExceeded", "timeout=true"},
}

// tcpWriteDeadlineExpiry: a write that cannot proceed because the peer does not
// read times out, with a short count.
var tcpWriteDeadlineExpiry = Case{
	Name: "tcp/write-deadline-expiry",
	Run: func(env Env) []string {
		release := make(chan struct{})
		srv := startTCPServer(env, "tcp-writedeadline-server", func(c net.Conn) []string {
			<-release
			return nil
		})
		c, facts := srv.dial()
		if c == nil {
			return facts
		}
		defer closeLater(c)
		if err := c.SetWriteDeadline(time.Now().Add(30 * time.Millisecond)); err != nil {
			return []string{Fact("set-deadline", Kind(err))}
		}
		const size = 16 << 20
		done := make(chan struct {
			n   int
			err error
		}, 1)
		go func() {
			n, err := c.Write(make([]byte, size))
			done <- struct {
				n   int
				err error
			}{n, err}
		}()
		var got struct {
			n   int
			err error
		}
		select {
		case got = <-done:
		case <-time.After(5 * time.Second):
			return []string{"write=did-not-return"}
		}
		facts = []string{
			Fact("write", Kind(got.err)),
			Fact("timeout", TimedOut(got.err)),
			Fact("partial", got.n < size),
		}
		close(release)
		_ = srv.result()
		return facts
	},
	Want: []string{"write=os.ErrDeadlineExceeded", "timeout=true", "partial=true"},
}

// tcpBackpressure: a peer that does not read parks a large write; draining the
// peer releases it with every byte delivered.
var tcpBackpressure = Case{
	Name: "tcp/backpressure",
	Run: func(env Env) []string {
		const size = 16 << 20
		release := make(chan struct{})
		srv := startTCPServer(env, "tcp-backpressure-server", func(c net.Conn) []string {
			<-release
			n, err := io.Copy(io.Discard, c)
			return []string{Fact("read", n), Fact("read-error", Kind(err))}
		})
		c, facts := srv.dial()
		if c == nil {
			return facts
		}
		defer closeLater(c)
		done := make(chan struct {
			n   int
			err error
		}, 1)
		go func() {
			n, err := c.Write(make([]byte, size))
			done <- struct {
				n   int
				err error
			}{n, err}
		}()
		blocked := true
		select {
		case got := <-done:
			blocked = false
			facts = []string{Fact("blocked", blocked), Fact("early-write", got.n), Fact("early-error", Kind(got.err))}
			close(release)
			_ = srv.result()
			return facts
		case <-time.After(50 * time.Millisecond):
		}
		close(release)
		got := <-done
		facts = []string{Fact("blocked", blocked), Fact("write", got.n), Fact("write-error", Kind(got.err))}
		_ = c.Close()
		return append(facts, srv.result()...)
	},
	Want: []string{"blocked=true", "write=16777216", "write-error=nil", "read=16777216", "read-error=nil"},
}

// tcpDialClosedPort: connecting to a port no listener owns is refused with
// ECONNREFUSED.
var tcpDialClosedPort = Case{
	Name: "tcp/dial-closed-port",
	Run: func(env Env) []string {
		ln, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			return []string{Fact("listen", Kind(err))}
		}
		addr := ln.Addr().String()
		if err := ln.Close(); err != nil {
			return []string{Fact("close", Kind(err))}
		}
		c, err := net.Dial("tcp", addr)
		if c != nil {
			_ = c.Close()
		}
		return []string{Fact("dial", Kind(err))}
	},
	Want: []string{"dial=ECONNREFUSED"},
}

// tcpListenerCloseWhileAccepting: closing a listener wakes a blocked Accept
// with net.ErrClosed.
var tcpListenerCloseWhileAccepting = Case{
	Name: "tcp/listener-close-while-accepting",
	Run: func(env Env) []string {
		ln, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			return []string{Fact("listen", Kind(err))}
		}
		accepted := make(chan error, 1)
		go func() {
			_, err := ln.Accept()
			accepted <- err
		}()
		time.Sleep(20 * time.Millisecond)
		closeErr := ln.Close()
		err = <-accepted
		return []string{Fact("close", Kind(closeErr)), Fact("accept", Kind(err))}
	},
	Want: []string{"close=nil", "accept=net.ErrClosed"},
}

// tcpHalfClose: a host TCP connection half-closes its write side and still
// reads the peer's answer. The simulated transport has no CloseWrite, so this
// is a declared difference rather than a silent skip.
var tcpHalfClose = Case{
	Name: "tcp/half-close",
	Run: func(env Env) []string {
		srv := startTCPServer(env, "tcp-halfclose-server", func(c net.Conn) []string {
			_, _ = io.Copy(io.Discard, c)
			_, err := c.Write([]byte("pong"))
			return []string{Fact("write", Kind(err))}
		})
		c, facts := srv.dial()
		if c == nil {
			return facts
		}
		defer closeLater(c)
		cw, ok := c.(interface{ CloseWrite() error })
		if !ok {
			_ = c.Close()
			_ = srv.result()
			return []string{"half-close=unsupported"}
		}
		if err := cw.CloseWrite(); err != nil {
			return []string{Fact("half-close", Kind(err))}
		}
		buf := make([]byte, 4)
		n, err := io.ReadFull(c, buf)
		facts = []string{"half-close=ok", Fact("read", string(buf[:n])), Fact("read-error", Kind(err))}
		return append(facts, srv.result()...)
	},
	HostWant:   []string{"half-close=ok", "read=pong", "read-error=nil", "write=nil"},
	SimWant:    []string{"half-close=unsupported"},
	Difference: "the simulated connection is not a *net.TCPConn and has no CloseWrite; a host connection half-closes and still reads the peer's reply",
}
