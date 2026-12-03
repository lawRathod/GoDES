module overlaycheck

go 1.27.3

// The check harness installs the machine-plane fault schedule through GoDES/faults (ADR-142).
// The core replace is required as well: a replace directive does not propagate to consumers, so
// the requirement faults declares for core has to be resolved here too. No go.sum: every
// dependency is a local directory.
require (
	github.com/lawRathod/GoDES/core v0.0.0
	github.com/lawRathod/GoDES/faults v0.0.0
)

replace (
	github.com/lawRathod/GoDES/core => ../../core
	github.com/lawRathod/GoDES/faults => ../../faults
)
