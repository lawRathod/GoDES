// The fault vocabulary: primitives, windows, seeded draws and coverage. Stdlib + core
// only, and it takes no *core.Simulation: a draw is a pure hash of the derived name, so
// the patched runtime can call it from a //go:nosplit scheduler site and a bench in its
// own module can import it. Any bench may depend on this module (ADR-142).
module github.com/lawRathod/GoDES/faults

go 1.27.3

require github.com/lawRathod/GoDES/core v0.0.0

replace github.com/lawRathod/GoDES/core => ../core
