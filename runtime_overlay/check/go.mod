module overlaycheck

go 1.27.3

// The check harness installs the machine-plane fault schedule through GoDES/faults
// (ADR-142) and reads the run seed's time type. The GoDES module is replaced with
// the checkout, so no go.sum is needed: every dependency is a local directory.
require github.com/lawRathod/GoDES v0.0.0

replace github.com/lawRathod/GoDES => ../..
