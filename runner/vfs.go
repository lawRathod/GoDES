package runner

import (
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"sync"
	"sync/atomic"
	"time"

	"github.com/lawRathod/GoDES/faults"
	"github.com/lawRathod/GoDES/vfs"
)

// VFSRecord is the simulated disk's block in record.json. It is present only when the run
// mounted a node's disk with Env.Mount.
type VFSRecord struct {
	// Mounts is the nodes that mounted a disk, in name order.
	Mounts []string `json:"mounts"`
	// Bypass counts, by os operation, the bubble's path calls the disk did not own: a path under
	// no node's mount reached the host file system.
	Bypass map[string]uint64 `json:"vfs_bypass"`
	// Reads states what the disk does not see.
	Reads string `json:"reads"`
}

const vfsReadsNote = "reads go to the kernel object; mmap reads (bbolt's) are neither charged nor faulted"

// armDisk is one arm's simulated disk. It is made on the first Env.Mount, so a run that mounts
// nothing installs no interposer and every file call stays stock.
type armDisk struct {
	base  string
	sched *faults.Schedule
	clock func() time.Duration

	mu     sync.Mutex
	disk   *vfs.Disk
	ip     *vfs.Interposer
	mounts []string
}

var armDiskSeq atomic.Uint64

// newArmDisk names the arm's disk directory outside the bubble: the host temp directory is a
// host environment fact, and the name draws nothing from the seeded stream. sched supplies the
// vfs.disk faults each mount will consult; clock is the run's virtual time.
func newArmDisk(sched *faults.Schedule, clock func() time.Duration) *armDisk {
	return &armDisk{
		base:  filepath.Join(os.TempDir(), fmt.Sprintf("godes-vfs-%d-%d", os.Getpid(), armDiskSeq.Add(1))),
		sched: sched,
		clock: clock,
	}
}

// Mount gives node a simulated disk and returns its root directory. Inside the bubble, package
// os calls on paths under it from node's goroutines (env.Node or WithNode) reach the node's
// mount: writes are journaled, fsync and fdatasync commit, stat reports the virtual size and
// the bubble time of the last write, and a crash keeps only what was synced. Another node's
// goroutine gets an error for the same path. Calling it again for the same node returns the
// same directory.
func (e Env) Mount(node string) (string, error) {
	if e.disk == nil {
		return "", fmt.Errorf("runner: Env.Mount(%q): this Env was not made by the runner", node)
	}
	return e.disk.mount(node)
}

func (a *armDisk) mount(node string) (string, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.disk == nil {
		d := vfs.NewAt(a.base)
		ip, err := vfs.Install(d, nil)
		if err != nil {
			return "", fmt.Errorf("runner: Env.Mount(%q): %w", node, err)
		}
		a.disk, a.ip = d, ip
	}
	if _, err := a.disk.Lookup(node); err != nil {
		a.mounts = append(a.mounts, node)
	}
	m, err := a.disk.Mount(node)
	if err != nil {
		return "", err
	}
	fa, err := vfs.ScheduleFaults(a.sched, a.clock)
	if err != nil {
		return "", fmt.Errorf("runner: Env.Mount(%q): %w", node, err)
	}
	m.SetFaults(fa)
	return m.Dir(), nil
}

// vfsFaultsOf names the schedule's disk faults. They act only on a mounted disk, so a run that
// declares one and mounts nothing is refused rather than reporting an armed fault it could
// never inject.
func vfsFaultsOf(s *faults.Schedule) []string {
	if s == nil {
		return nil
	}
	var out []string
	for _, f := range s.Faults() {
		if f.Site.IsDisk() {
			out = append(out, fmt.Sprintf("%s/%s", f.Site, f.Kind))
		}
	}
	return out
}

// validateDiskFaults refuses a disk fault the VFS cannot realise, before the world is built.
func validateDiskFaults(s *faults.Schedule) error {
	_, err := vfs.ScheduleFaults(s, nil)
	return err
}

// close uninstalls the interposer, removes the disk and returns the record block; nil when the
// arm mounted nothing.
func (a *armDisk) close() (*VFSRecord, error) {
	if a == nil {
		return nil, nil
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.disk == nil {
		return nil, nil
	}
	a.ip.Uninstall()
	rec := &VFSRecord{Mounts: append([]string(nil), a.mounts...), Bypass: a.ip.Bypass(), Reads: vfsReadsNote}
	sort.Strings(rec.Mounts)
	err := a.disk.Close()
	a.disk, a.ip = nil, nil
	return rec, err
}
