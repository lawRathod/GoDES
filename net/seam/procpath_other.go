//go:build !linux

package seam

// procPath has no portable source outside Linux; a model must tolerate an empty path.
func procPath(fd int) string { return "" }
