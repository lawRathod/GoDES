//go:build dstseam

package kvstore

import (
	"testing"
	"time"

	godes "github.com/lawRathod/GoDES"
	"github.com/lawRathod/GoDES/runner"
)

// TestGodes is the same system through the test API instead of the bench API.
// A reader can step through this file after the bench: one world function
// builds the three-node store, drives the client, and turns the same Checks
// into test failures. Run it with:
//
//	go tool godes test ./examples/kvstore -run '^TestGodes$'
//
// The dstseam tag keeps a plain `go test` green: godes.Run fails closed rather
// than run an unseeded world.
func TestGodes(t *testing.T) {
	godes.Run(t, godes.Options{Seeds: []int64{1}, Budget: 30 * time.Second}, func(w *godes.World) {
		s, err := Build(w.T(), testHost{w}, w.Seed(), SampleConfig(w.Seed()))
		if err != nil {
			w.T().Errorf("build: %v", err)
			return
		}
		defer s.Stop()
		if err := s.Drive(); err != nil {
			w.T().Errorf("drive: %v", err)
			return
		}
		for _, v := range s.Checks() {
			if v.State == runner.Fail {
				w.T().Errorf("%s: %s", v.Name, v.Detail)
			}
		}
	})
}

// testHost adapts the World to the system's hostEnv. Mount and VFSDigest go
// straight through; Node runs synchronously with the runner's label helper so
// a server's goroutines belong to the node before Build returns.
type testHost struct{ w *godes.World }

func (h testHost) Mount(name string) (string, error) { return h.w.Mount(name) }
func (h testHost) VFSDigest() (string, error)        { return h.w.VFSDigest() }
func (h testHost) Node(name string, fn func(), _ ...runner.NodeOptions) {
	runner.WithNode(name, fn)
}
