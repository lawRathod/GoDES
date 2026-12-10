module overlaycheck

go 1.27.3

require (
	// The check harness installs the machine-plane fault schedule through GoDES/faults
	// (ADR-142) and reads the run seed's time type. The GoDES module is replaced with
	// the checkout, so its own packages come from this tree.
	github.com/lawRathod/GoDES v0.0.0
	// The leak scoreboard probes the direct syscall entry points module code
	// reaches through golang.org/x/sys/unix. The bench modules use the same
	// version, so the probe tests the code real services build.
	golang.org/x/sys v0.47.0
)

replace github.com/lawRathod/GoDES => ../..

replace golang.org/x/sys => ../../third_party/x-sys
