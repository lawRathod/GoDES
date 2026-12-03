package cockroach

import (
	"fmt"

	"github.com/lawRathod/GoDES/core"
)

// Config is the world a seed draws: what the cluster is asked to do, and the one structural choice it offers.
type Config struct {
	// Keys is how many key/value pairs the run writes through node 0's KV client.
	Keys int
	// ValueBytes is the size of each value.
	ValueBytes int
	// EveryMs paces the writes; 0 means a burst.
	EveryMs     int
	StoreOnDisk bool
}

func (c Config) String() string {
	mode := "burst"
	if c.EveryMs > 0 {
		mode = fmt.Sprintf("every=%dms", c.EveryMs)
	}
	store := "memory"
	if c.StoreOnDisk {
		store = "disk"
	}
	return fmt.Sprintf("nodes=%d keys=%d value_bytes=%d arrival=%s store=%s", nodes, c.Keys, c.ValueBytes, mode, store)
}

// SampleConfig draws this seed's world.
func SampleConfig(runSeed int64) Config {
	root := uint64(runSeed)
	return Config{
		Keys:        pick(core.NewSubstreamRNG(root, "cockroach.keys"), 5, 20, 50),
		ValueBytes:  pick(core.NewSubstreamRNG(root, "cockroach.value_bytes"), 16, 256, 4096),
		EveryMs:     pick(core.NewSubstreamRNG(root, "cockroach.every_ms"), 0, 10),
		StoreOnDisk: pick(core.NewSubstreamRNG(root, "cockroach.store"), 0, 1) == 1,
	}
}

// pick draws one of xs.
func pick(r core.RNG, xs ...int) int { return xs[r.Int64N(int64(len(xs)))] }
