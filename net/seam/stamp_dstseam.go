//go:build dstseam

package seam

// Import the shared seam probe so a dstseam build of this adapter carries its
// link-time receipt for the generated runtime overlay, even when no other
// package in the build does.
import _ "github.com/lawRathod/GoDES/internal/seam"
