//go:build !dstseed

package overlaycheck

// Stock toolchain: only contracts that do not touch the seam are compiled.
// TestMain requires exactly those to register.
const overlayPresent = false
