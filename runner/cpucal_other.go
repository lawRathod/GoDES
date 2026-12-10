//go:build !unix

package runner

import "time"

// processCPU has no portable source off unix; calibration reports zero there.
func processCPU() time.Duration { return 0 }
