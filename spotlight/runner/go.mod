// The sweep driver: the bubble, the armed/control pairs, the witness verdict and the manifest.
//
// A nested module with an UNCHANGED import path, for the same reason core and net/* are: a bench in
// its own module must be able to drive a sweep without depending on all of GoDES. The parent module
// requires and replaces this one, so temporal and tasqueue keep importing the same path.
module github.com/lawRathod/GoDES/spotlight/runner

go 1.27.3

require (
	github.com/lawRathod/GoDES/core v0.0.0
	github.com/lawRathod/GoDES/export/seam v0.0.0
	github.com/lawRathod/GoDES/faults v0.0.0
	github.com/lawRathod/GoDES/net/fake v0.0.0
	github.com/lawRathod/GoDES/net/seam v0.0.0
	github.com/lawRathod/GoDES/seed v0.0.0
)

replace github.com/lawRathod/GoDES/core => ../../core

replace github.com/lawRathod/GoDES/export/seam => ../../export/seam

replace github.com/lawRathod/GoDES/faults => ../../faults

replace github.com/lawRathod/GoDES/net/seam => ../../net/seam

replace github.com/lawRathod/GoDES/seed => ../../seed

replace github.com/lawRathod/GoDES/net/fake => ../../net/fake
