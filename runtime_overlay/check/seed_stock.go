//go:build !dstseed

package overlaycheck

// Stubs so the check builds and runs on a stock toolchain, where there is no
// seam: no identity, and decisions have no address.

func seedRuntime(seed string) {}

func actorIdentity() uint64 { return 0 }

func decisionValue(actor uint64, site, ordinal uint32) uint64 { return 0 }
