//go:build dstseam

// Package skipbench is a TestBench that skips before runner.Run, so a sweep
// cell produces no record. It is the failing control for the sweep's driver
// row: a dead cell must be visible, not silently absent.
package skipbench

import "testing"

func TestBench(t *testing.T) {
	t.Skip("deliberate: this bench produces no record")
}
