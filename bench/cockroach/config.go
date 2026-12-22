package cockroach

import (
	"fmt"

	"github.com/lawRathod/GoDES/runner"
)

// Config is the world one seed draws. The first bench draws nothing from the seed: it is one
// single-node cluster and one fixed SQL workload, so a run either reaches the end or names where
// CockroachDB stopped under the simulation.
type Config struct {
	// Rows is how many single-row INSERTs the drive sends, one implicit transaction each.
	Rows int `json:"rows"`
	// Store is where the node keeps its Pebble store: "disk" for the node's simulated disk
	// (runner.Env.Mount), or "mem" for Pebble's in-memory filesystem.
	Store string `json:"store"`
	// HoldMs is how long, in virtual milliseconds, the node runs idle between the writes and the
	// read-back, so its periodic work (liveness heartbeats, lease renewals, the disk monitor, jobs)
	// runs inside the world.
	HoldMs int `json:"hold_ms"`

	pinErr string
}

// SampleConfig is the world for seed. It is a function of the seed and the pins alone, so a world
// that fails bring-up is still a row.
func SampleConfig(seed int64) Config {
	_ = seed
	c := Config{Rows: 50, Store: "disk"}
	if _, err := runner.ApplyPins(&c); err != nil {
		c.pinErr = err.Error()
	} else if c.Rows <= 0 {
		c.pinErr = fmt.Sprintf("cockroach: rows=%d, want at least 1", c.Rows)
	} else if c.HoldMs < 0 {
		c.pinErr = fmt.Sprintf("cockroach: hold_ms=%d, want 0 or more", c.HoldMs)
	} else if c.Store != "disk" && c.Store != "mem" {
		c.pinErr = fmt.Sprintf("cockroach: store=%q, want disk or mem", c.Store)
	}
	return c
}

func (c Config) String() string {
	return fmt.Sprintf("rows=%d store=%s hold_ms=%d", c.Rows, c.Store, c.HoldMs)
}
