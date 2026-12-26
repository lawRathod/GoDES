package etcdwatch

import (
	"testing"

	"github.com/lawRathod/GoDES/runner"
)

// TestBench is the whole of this bench's entry point.
func TestBench(t *testing.T) {
	runner.Run(t, Bench("etcdwatch"))
}
