package fixed

import (
	"testing"

	"github.com/lawRathod/GoDES/bench/etcdwatch"
	"github.com/lawRathod/GoDES/runner"
)

// TestBench runs the unchanged etcdwatch world with etcd v3.6.2.
func TestBench(t *testing.T) {
	runner.Run(t, etcdwatch.Bench("etcdwatch-fixed"))
}
