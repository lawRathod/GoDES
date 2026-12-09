package runner

import (
	"fmt"
	"time"

	"github.com/lawRathod/GoDES/net/seam"
)

type FixedFileCost struct {
	Read, Write, Fsync time.Duration
	// JitterPct adds a one-sided spread of up to this percentage of the call's own cost, drawn from
	// the caller's stream. 0 is a fixed cost.
	JitterPct int
	// FsyncBandwidthBytesPerSec makes the barrier pay for what it flushes: an fsync of n unsynced
	// bytes adds ceil(1000*n/bandwidth) ms. 0 charges nothing for the bytes.
	FsyncBandwidthBytesPerSec int64
}

var _ seam.FileCost = FixedFileCost{}

// Cost implements seam.FileCost. Pure: its arguments and draw only.
func (f FixedFileCost) Cost(c seam.FileCall, draw float64) time.Duration {
	var base time.Duration
	switch c.Kind {
	case seam.FileRead:
		base = f.Read
	case seam.FileWrite:
		base = f.Write
	case seam.FileFsync:
		base = f.Fsync
		if f.FsyncBandwidthBytesPerSec > 0 && c.Unsynced > 0 {
			ms := (int64(c.Unsynced)*1000 + f.FsyncBandwidthBytesPerSec - 1) / f.FsyncBandwidthBytesPerSec
			base += time.Duration(ms) * time.Millisecond
		}
	}
	if base <= 0 || f.JitterPct <= 0 {
		return base
	}
	// One-sided: the declared cost is the floor and the draw only ever adds, so a "4 ms" declaration
	// never means less than 4 ms.
	add := int64(float64(base/time.Millisecond) * float64(f.JitterPct) / 100.0 * draw)
	return base + time.Duration(add)*time.Millisecond
}

// Name is what the record says the model was.
func (f FixedFileCost) Name() string {
	s := fmt.Sprintf("fixed(read=%dms,write=%dms,fsync=%dms", f.Read.Milliseconds(), f.Write.Milliseconds(), f.Fsync.Milliseconds())
	if f.JitterPct > 0 {
		s += fmt.Sprintf(",jitter=%d%%", f.JitterPct)
	}
	if f.FsyncBandwidthBytesPerSec > 0 {
		s += fmt.Sprintf(",fsync_bw=%dB/s", f.FsyncBandwidthBytesPerSec)
	}
	return s + ")"
}
