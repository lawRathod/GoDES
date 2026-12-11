//go:build !dstseam

package conformance

import (
	"net"
	"testing"
)

// hostEnv is the real kernel: every os, net and time call is stock.
type hostEnv struct {
	dir string
	goNode
}

func (e *hostEnv) Dir() string              { return e.dir }
func (e *hostEnv) Node(_ string, fn func()) { e.start(fn) }
func (e *hostEnv) Wait()                    { e.wait() }
func (e *hostEnv) FailingSyncs() bool       { return false }

// Reset is an RST: linger zero makes close send a reset instead of a FIN.
func (e *hostEnv) Reset(c net.Conn) {
	if tc, ok := c.(*net.TCPConn); ok {
		_ = tc.SetLinger(0)
	}
	_ = c.Close()
}

// TestHostConformance is the plain `go test` half of the suite. Its bodies are
// the ones the simulated run executes, with the same expected transcripts.
func TestHostConformance(t *testing.T) {
	checkCases(t, Cases)
	for _, c := range Cases {
		t.Run(c.Name, func(t *testing.T) {
			env := &hostEnv{dir: t.TempDir()}
			got := c.Run(env)
			env.Wait()
			checkTranscript(t, c, Host, got)
		})
	}
}
