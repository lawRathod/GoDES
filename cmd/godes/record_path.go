package main

import (
	"crypto/sha256"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"syscall"
)

// canonicalRecordPath presents the test process a fixed path to a fresh record
// sink. The record root is an output, not a world input, but the test process's
// environment is part of its heap and stack layout: a user-chosen root of a
// different length, a per-process PID, or an already-existing run directory
// moves allocations before the bubble starts. The child writes into an empty
// target through a fixed-width link; cleanup moves its records to the caller's
// real root.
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
	target := filepath.Join(dir, "target")
	_ = os.Remove(link)
	_ = os.RemoveAll(target)
	if err := os.MkdirAll(target, 0o700); err != nil {
		_ = syscall.Flock(int(lock.Fd()), syscall.LOCK_UN)
		_ = lock.Close()
		return "", nil, fmt.Errorf("record path: %w", err)
	}
	if err := os.Symlink(target, link); err != nil {
		_ = syscall.Flock(int(lock.Fd()), syscall.LOCK_UN)
		_ = lock.Close()
		return "", nil, fmt.Errorf("record path: %w", err)
	}
	cleanup := func() {
		_ = moveTree(target, abs)
		_ = os.Remove(link)
		_ = os.RemoveAll(target)
		_ = syscall.Flock(int(lock.Fd()), syscall.LOCK_UN)
		_ = lock.Close()
	}
	return link, cleanup, nil
}

// moveTree merges a canonical target into the caller's real root. The target
// holds one run tree, so rename is the normal path; a cross-device copy keeps
// the contract on a root mounted elsewhere.
func moveTree(src, dst string) error {
	return filepath.WalkDir(src, func(path string, d os.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		rel, err := filepath.Rel(src, path)
		if err != nil {
			return err
		}
		out := filepath.Join(dst, rel)
		if d.IsDir() {
			return os.MkdirAll(out, 0o755)
		}
		if err := os.MkdirAll(filepath.Dir(out), 0o755); err != nil {
			return err
		}
		if err := os.Rename(path, out); err == nil {
			return nil
		}
		in, err := os.Open(path)
		if err != nil {
			return err
		}
		defer in.Close()
		f, err := os.OpenFile(out, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o644)
		if err != nil {
			return err
		}
		_, copyErr := io.Copy(f, in)
		closeErr := f.Close()
		if copyErr != nil {
			return copyErr
		}
		return closeErr
	})
}
