package etcd

import (
	"fmt"
	"github.com/lawRathod/GoDES/net/seam"
	"strconv"
	"strings"
	"time"

	"github.com/lawRathod/GoDES/runner"
	"github.com/lawRathod/GoDES/seed"
)

// Config is the world a seed draws: what the etcd node is asked to do, and the few of its own knobs that bite at this scale.
type Config struct {
	// Puts is how many keys the run writes.
	Puts int
	// ValueBytes is the size of each value written.
	ValueBytes int
	// EveryMs paces the writes; 0 means a burst (every write at virtual t=0).
	EveryMs int
	// TickMs is the node's raft heartbeat interval (etcd's --heartbeat-interval).
	TickMs int
	// ElectionMs is the node's raft election timeout (etcd's --election-timeout), which must stay
	// comfortably above TickMs.
	ElectionMs             int
	QuotaBytes             int
	AutoCompactMode        string
	AutoCompactRetention   string
	SnapshotCatchUpEntries uint64
	MetricsAddr            string
	SnapshotCount          int

	DiskReadMs, DiskWriteMs, DiskFsyncMs int
	// DiskWalMs/DiskDbMs charge fsync only on files of one class (WAL directory, bbolt file), so the
	// client-path question can be answered: a put waits for the WAL, not for the backend's own commits.
	DiskWalMs, DiskDbMs int
	// DiskPerClass says a per-class pin was seen, so an unset class means FREE rather than "flat".
	DiskPerClass bool
	DiskPinned   bool
	// DiskJitterPct is the one-sided jitter the model adds, as a percentage of the call's own cost.
	DiskJitterPct int
	// DiskFsyncBandwidthBytesPerSec makes fsync also pay for the bytes still unsynced.
	DiskFsyncBandwidthBytesPerSec int

	pinned []string
	pinErr string
}

func (c Config) String() string {
	mode := "burst"
	if c.EveryMs > 0 {
		mode = fmt.Sprintf("every=%dms", c.EveryMs)
	}
	out := fmt.Sprintf("puts=%d value_bytes=%d arrival=%s tick_ms=%d election_ms=%d snapshot_count=%d",
		c.Puts, c.ValueBytes, mode, c.TickMs, c.ElectionMs, c.SnapshotCount)
	if c.QuotaBytes != 0 {
		out += fmt.Sprintf(" quota_bytes=%d", c.QuotaBytes)
	}
	if c.MetricsAddr != "" {
		out += fmt.Sprintf(" metrics=%s", c.MetricsAddr)
	}
	if c.DiskDeclared() {
		out += fmt.Sprintf(" disk(read=%dms write=%dms fsync=%dms jitter=%d%% bw=%dB/s)",
			c.DiskReadMs, c.DiskWriteMs, c.DiskFsyncMs, c.DiskJitterPct, c.DiskFsyncBandwidthBytesPerSec)
	}
	if c.SnapshotCatchUpEntries != 0 {
		out += fmt.Sprintf(" catchup_entries=%d", c.SnapshotCatchUpEntries)
	}
	if c.AutoCompactRetention != "" {
		out += fmt.Sprintf(" autocompact=%s:%s", c.AutoCompactMode, c.AutoCompactRetention)
	}
	if len(c.pinned) > 0 {
		// IDENTITY, not decoration: this string is the bench's Envelope, so two runs that differ only by a
		// pin must not share a fingerprint.
		out += fmt.Sprintf(" pinned=%s", strings.Join(c.pinned, "+"))
	}
	return out
}

// Pin forces one world knob, replacing only that knob's draw.
func (c *Config) Pin(name, value string) error {
	atoi := func() (int, error) {
		n, err := strconv.Atoi(value)
		if err != nil {
			return 0, fmt.Errorf("etcd: pin %s=%q is not an integer", name, value)
		}
		return n, nil
	}
	switch name {
	case "disk_wal_ms", "disk_db_ms":
		n, err := atoi()
		if err != nil {
			return err
		}
		if n < 0 {
			return fmt.Errorf("etcd: pin %s=%d must not be negative", name, n)
		}
		c.DiskPinned, c.DiskPerClass = true, true
		if name == "disk_wal_ms" {
			c.DiskWalMs = n
		} else {
			c.DiskDbMs = n
		}
	case "disk_read_ms", "disk_write_ms", "disk_fsync_ms", "disk_jitter_pct", "disk_bw_bytes_s":
		n, err := atoi()
		if err != nil {
			return err
		}
		if n < 0 {
			return fmt.Errorf("etcd: pin %s=%d must not be negative", name, n)
		}
		switch name {
		case "disk_read_ms":
			c.DiskPinned = true
			c.DiskReadMs = n
		case "disk_write_ms":
			c.DiskPinned = true
			c.DiskWriteMs = n
		case "disk_fsync_ms":
			c.DiskPinned = true
			c.DiskFsyncMs = n
		case "disk_jitter_pct":
			if n > 100 {
				return fmt.Errorf("etcd: pin disk_jitter_pct=%d must not exceed 100", n)
			}
			c.DiskPinned = true
			c.DiskJitterPct = n
		case "disk_bw_bytes_s":
			c.DiskPinned = true
			c.DiskFsyncBandwidthBytesPerSec = n
		}
	case "puts":
		n, err := atoi()
		if err != nil {
			return err
		}
		if n < 1 {
			return fmt.Errorf("etcd: pin puts=%d must be at least 1", n)
		}
		c.Puts = n
	case "value_bytes":
		n, err := atoi()
		if err != nil {
			return err
		}
		if n < 1 {
			return fmt.Errorf("etcd: pin value_bytes=%d must be at least 1", n)
		}
		c.ValueBytes = n
	case "every_ms":
		n, err := atoi()
		if err != nil {
			return err
		}
		if n < 0 {
			return fmt.Errorf("etcd: pin every_ms=%d must not be negative (0 means a burst)", n)
		}
		c.EveryMs = n
	case "tick_ms":
		n, err := atoi()
		if err != nil {
			return err
		}
		c.TickMs = n
	case "election_ms":
		n, err := atoi()
		if err != nil {
			return err
		}
		c.ElectionMs = n
		if c.ElectionMs < 5*c.TickMs {
			return fmt.Errorf("etcd: pin election_ms=%d is below 5x tick_ms=%d, which etcd refuses", c.ElectionMs, c.TickMs)
		}
	case "snapshot_count":
		n, err := atoi()
		if err != nil {
			return err
		}
		c.SnapshotCount = n
	case "quota_bytes":
		n, err := atoi()
		if err != nil {
			return err
		}
		c.QuotaBytes = n
	case "autocompact":
		mode, retention, ok := strings.Cut(value, ":")
		if !ok || (mode != "periodic" && mode != "revision") || retention == "" {
			return fmt.Errorf("etcd: pin autocompact=%q wants mode:retention, e.g. autocompact=periodic:2s", value)
		}
		c.AutoCompactMode, c.AutoCompactRetention = mode, retention
	default:
		return fmt.Errorf("etcd: unknown pin %q (known: %s)", name, strings.Join(PinNames(), ", "))
	}
	c.pinned = append(c.pinned, name)
	return nil
}

// PinNames lists the knobs a pin may name, in the order the help should print them.
func PinNames() []string {
	return []string{"puts", "value_bytes", "every_ms", "tick_ms", "election_ms", "snapshot_count",
		"quota_bytes", "autocompact"}
}

// applyPins applies the run's DSTPIN to a drawn config. A malformed or unknown pin is recorded in pinErr and
// surfaces at Build, which is the one place a config problem can fail the run with a row.
func (c *Config) applyPins() {
	ps, err := runner.Pins()
	if err != nil {
		c.pinErr = err.Error()
		return
	}
	for _, p := range ps {
		if err := c.Pin(p.Name, p.Value); err != nil {
			c.pinErr = err.Error()
			return
		}
	}
}

// SampleConfig draws this seed's world.
func SampleConfig(runSeed int64) Config {
	root := uint64(runSeed)
	c := Config{
		Puts:          pick(seed.NewSubstreamRNG(root, "etcd.puts"), 5, 20, 50),
		ValueBytes:    pick(seed.NewSubstreamRNG(root, "etcd.value_bytes"), 16, 256, 4096),
		EveryMs:       pick(seed.NewSubstreamRNG(root, "etcd.every_ms"), 0, 1, 10),
		TickMs:        pick(seed.NewSubstreamRNG(root, "etcd.tick_ms"), 50, 100),
		ElectionMs:    pick(seed.NewSubstreamRNG(root, "etcd.election_ms"), 1000, 2000),
		SnapshotCount: pick(seed.NewSubstreamRNG(root, "etcd.snapshot_count"), 10, 1000),
	}
	// The draw is finished before a pin touches it, so a pin can only replace a knob -- never renumber the
	// substreams the others came from.
	c.applyPins()
	return c
}

func (c Config) seedForStorm() int64 { return int64(c.Puts) + int64(c.SnapshotCount) }

// pick draws one of xs.
func pick(r seed.RNG, xs ...int) int { return xs[r.Int64N(int64(len(xs)))] }

// DiskDeclared reports whether this world declares a disk cost.
func (c Config) DiskDeclared() bool { return c.DiskPinned }

// FileCost is this world's model, in the shape the seam takes. Nil when nothing was declared.
func (c Config) FileCost() seam.FileCost {
	if !c.DiskDeclared() {
		return nil
	}
	if c.DiskPerClass {
		return pathCost{WALFsync: time.Duration(c.DiskWalMs) * time.Millisecond, DbFsync: time.Duration(c.DiskDbMs) * time.Millisecond, PerClass: true}
	}
	return runner.FixedFileCost{
		Read:                      time.Duration(c.DiskReadMs) * time.Millisecond,
		Write:                     time.Duration(c.DiskWriteMs) * time.Millisecond,
		Fsync:                     time.Duration(c.DiskFsyncMs) * time.Millisecond,
		JitterPct:                 c.DiskJitterPct,
		FsyncBandwidthBytesPerSec: int64(c.DiskFsyncBandwidthBytesPerSec),
	}
}
