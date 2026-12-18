package vfs

import (
	"strconv"
	"strings"
	"testing"
)

// Writes and syncs advance the mount's /proc/diskstats counters, and another
// mount keeps its own.
func TestMountDiskStatsCounters(t *testing.T) {
	d, m := newMount(t, "n1")
	m2, err := d.Mount("n2")
	must(t, err)
	f := create(t, m, "data")
	writeAt(t, f, "hello", 0)
	if got, want := m.diskStats(), (mountDiskStats{writes: 1, sectorsWritten: 1}); got != want {
		t.Fatalf("after a 5-byte write: diskStats = %+v, want %+v", got, want)
	}
	if _, err := f.Write([]byte(strings.Repeat("x", 1024))); err != nil {
		t.Fatal(err)
	}
	if got, want := m.diskStats(), (mountDiskStats{writes: 2, sectorsWritten: 3}); got != want {
		t.Fatalf("after a 1024-byte write: diskStats = %+v, want %+v", got, want)
	}
	must(t, f.Sync())
	must(t, m.SyncDir("."))
	if got, want := m.diskStats(), (mountDiskStats{writes: 2, sectorsWritten: 3, flushes: 2}); got != want {
		t.Fatalf("after file and directory syncs: diskStats = %+v, want %+v", got, want)
	}
	if got := m2.diskStats(); got != (mountDiskStats{}) {
		t.Fatalf("the other mount's counters moved: %+v", got)
	}
	// The counters describe the disk, not its durable image: a crash keeps them.
	must(t, d.Crash("n1"))
	must(t, d.Restart("n1"))
	if got, want := m.diskStats(), (mountDiskStats{writes: 2, sectorsWritten: 3, flushes: 2}); got != want {
		t.Fatalf("after crash and restart: diskStats = %+v, want %+v", got, want)
	}
}

// /proc/diskstats is recognized as a global synthetic file, reports one
// kernel-format line for the node's mount with the device number a routed
// stat reports, follows the mount's counters, and is empty without a mount.
func TestProcDiskStatsView(t *testing.T) {
	d := New()
	t.Cleanup(func() { _ = d.Close() })
	m1, err := d.Mount("vfs-a")
	must(t, err)
	_, err = d.Mount("vfs b")
	must(t, err)
	names := map[uint32]string{1: "vfs-a", 2: "vfs b"}
	ip := &Interposer{d: d, nodeName: func(node uint32) string { return names[node] }}

	if suffix, view, key := ip.procPath(1, "/proc/diskstats"); suffix != "diskstats" || view != procGlobal || key != "" {
		t.Fatalf("procPath(/proc/diskstats) = (%q, %v, %q), want diskstats/global", suffix, view, key)
	}
	if _, view, _ := ip.procPath(1, "/proc/diskstats/x"); view != procDenied {
		t.Fatalf("procPath(/proc/diskstats/x) view = %v, want denied", view)
	}

	content, info, ok := ip.procGlobalContent(3, "diskstats")
	if !ok || len(content) != 0 || info.size != 0 {
		t.Fatalf("unmounted node: content=%q size=%d ok=%v, want an empty file", content, info.size, ok)
	}

	checkLine := func(node uint32, wantName string, wantWrites, wantSectors, wantFlushes string) {
		t.Helper()
		content, info, ok := ip.procGlobalContent(node, "diskstats")
		if !ok {
			t.Fatalf("node %d /proc/diskstats not synthesized", node)
		}
		if info.size != int64(len(content)) || info.mode != 0444 {
			t.Fatalf("node %d /proc/diskstats stat = size %d mode %v, want size %d 0444", node, info.size, info.mode, len(content))
		}
		lines := strings.Split(strings.TrimSuffix(string(content), "\n"), "\n")
		if len(lines) != 1 {
			t.Fatalf("node %d /proc/diskstats has %d lines, want 1:\n%s", node, len(lines), content)
		}
		fields := strings.Fields(lines[0])
		if len(fields) != 20 {
			t.Fatalf("node %d /proc/diskstats has %d fields, want 20:\n%s", node, len(fields), lines[0])
		}
		wantMajor, wantMinor := procDevMajorMinor(procDiskDev)
		if fields[0] != strconv.FormatUint(uint64(wantMajor), 10) || fields[1] != strconv.FormatUint(uint64(wantMinor), 10) {
			t.Fatalf("node %d device = %s:%s, want %d:%d", node, fields[0], fields[1], wantMajor, wantMinor)
		}
		if fields[2] != wantName {
			t.Fatalf("node %d device name = %q, want %q", node, fields[2], wantName)
		}
		for i, f := range fields {
			if i == 2 {
				continue
			}
			if _, err := strconv.ParseUint(f, 10, 64); err != nil {
				t.Fatalf("node %d field %d = %q is not a number: %v", node, i, f, err)
			}
		}
		if fields[7] != wantWrites || fields[9] != wantSectors || fields[18] != wantFlushes {
			t.Fatalf("node %d writes/sectors/flushes = %s/%s/%s, want %s/%s/%s",
				node, fields[7], fields[9], fields[18], wantWrites, wantSectors, wantFlushes)
		}
	}

	checkLine(1, "vfs-a", "0", "0", "0")
	checkLine(2, "vfs_b", "0", "0", "0")

	f := create(t, m1, "f")
	writeAt(t, f, "abcde", 0)
	must(t, f.Sync())
	checkLine(1, "vfs-a", "1", "1", "1")
	checkLine(2, "vfs_b", "0", "0", "0")

	if major, minor := procDevMajorMinor(259 << 8); major != 259 || minor != 0 {
		t.Fatalf("procDevMajorMinor(259<<8) = %d:%d, want 259:0", major, minor)
	}
	for in, want := range map[string]string{"": "godes", ".": "godes", "..": "godes", "vfs-a": "vfs-a", "a b/c": "a_b_c"} {
		if got := diskstatsName(in); got != want {
			t.Fatalf("diskstatsName(%q) = %q, want %q", in, got, want)
		}
	}
}
