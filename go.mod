module github.com/lawRathod/GoDES

go 1.27.3

// Primary toolchain, and the first entry in runtime_overlay/mkpatch.py's
// SUPPORTED_GO. The go directive is the floor shared by every supported
// release, so go1.27.3 still builds this module with GOTOOLCHAIN=local.
toolchain go1.27.4

// The library is standard library only: no third-party requirements, so anyone
// can import it without inheriting a bench's dependency graph. The benches live
// in their own modules under bench/, the overlay checks in runtime_overlay/check.

tool github.com/lawRathod/GoDES/cmd/godes
