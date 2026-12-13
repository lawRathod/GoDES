package main

import (
	"fmt"
	"os"
	"path/filepath"
)

// canonicalRecordPath presents the test process a fixed-width path to the
// record root. The record sink is an output, not a world input, but the test
// process's environment is part of its heap layout: a user-chosen root of a
// different length moves allocations before the bubble starts. The symlink
// keeps the records in the real root while the process sees the same path
// shape on every run, and replay sees the same shape on its own root.
func canonicalRecordPath(root string) (string, func(), error) {
	if root == "" {
		return "", func() {}, nil
	}
	abs, err := filepath.Abs(root)
	if err != nil {
		return "", nil, fmt.Errorf("record path: %w", err)
	}
	// MkdirAll below follows the link only when its target already exists;
	// a dangling link makes it report EEXIST for the link itself.
	if err := os.MkdirAll(abs, 0o755); err != nil {
		return "", nil, fmt.Errorf("record path: %w", err)
	}
	dir := filepath.Join(os.TempDir(), fmt.Sprintf("godes-rec-%08d", os.Getpid()))
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", nil, fmt.Errorf("record path: %w", err)
	}
	link := filepath.Join(dir, "root")
	_ = os.Remove(link)
	if err := os.Symlink(abs, link); err != nil {
		return "", nil, fmt.Errorf("record path: %w", err)
	}
	cleanup := func() {
		_ = os.Remove(link)
		_ = os.Remove(dir)
	}
	return link, cleanup, nil
}
