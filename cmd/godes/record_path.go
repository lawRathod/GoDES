package main

import (
	"crypto/sha256"
	"fmt"
	"os"
	"path/filepath"
	"syscall"
)

// canonicalRecordPath presents the test process a fixed path to the record
// root. The record sink is an output, not a world input, but the test
// process's environment is part of its heap and stack layout: a user-chosen
// root of a different length or a per-process PID moves allocations and the
// initial stack before the bubble starts. The link keeps the records in the
// real root while every run of one cell sees the same path content, and replay
// sees that same content on its own root.
//
// key is the cell identity (target, seed and effective selectors), not the
// output root. Processes of the same cell serialize on a lock, so a sweep and
// a replay cannot replace each other's link while a test binary is using it.
func canonicalRecordPath(root, key string) (string, func(), error) {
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
	sum := sha256.Sum256([]byte(key))
	dir := filepath.Join(os.TempDir(), fmt.Sprintf("godes-rec-%x", sum[:8]))
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", nil, fmt.Errorf("record path: %w", err)
	}
	lock, err := os.OpenFile(filepath.Join(dir, "lock"), os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return "", nil, fmt.Errorf("record path: %w", err)
	}
	if err := syscall.Flock(int(lock.Fd()), syscall.LOCK_EX); err != nil {
		_ = lock.Close()
		return "", nil, fmt.Errorf("record path: %w", err)
	}
	link := filepath.Join(dir, "root")
	_ = os.Remove(link)
	if err := os.Symlink(abs, link); err != nil {
		_ = syscall.Flock(int(lock.Fd()), syscall.LOCK_UN)
		_ = lock.Close()
		return "", nil, fmt.Errorf("record path: %w", err)
	}
	cleanup := func() {
		_ = os.Remove(link)
		_ = syscall.Flock(int(lock.Fd()), syscall.LOCK_UN)
		_ = lock.Close()
	}
	return link, cleanup, nil
}
