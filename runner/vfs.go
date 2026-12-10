package runner

import (
	"errors"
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
	// ProcDenied counts, by normalized /proc/self suffix, the reads the synthetic
	// view refused with ENOENT. It is present when a run tried to read a path the
	// view does not synthesize (for example /proc/self/exe or /proc/self/maps).
	ProcDenied map[string]uint64 `json:"proc_denied,omitempty"`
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

	mu         sync.Mutex
	disk       *vfs.Disk
	ip         *vfs.Interposer
	mounts     []string
	installErr error
}

var armDiskSeq atomic.Uint64

// newArmDisk names the arm's disk directory outside the bubble: the host temp directory is a
// host environment fact, and the name draws nothing from the seeded stream. sched supplies the
// vfs.disk faults each mount will consult; clock is the run's virtual time. The interposer is
// installed eagerly, even before a mount is declared, so the synthetic /proc view covers a run
// whose nodes mount nothing (Temporal does not mount a disk today). A stock build has no seam;
// Install returns vfs.ErrNoSeam and every call stays on the host.
func newArmDisk(sched *faults.Schedule, clock func() time.Duration) *armDisk {
	a := &armDisk{
		base:  filepath.Join(os.TempDir(), fmt.Sprintf("godes-vfs-%d-%d", os.Getpid(), armDiskSeq.Add(1))),
		sched: sched,
		clock: clock,
	}
	d := vfs.NewAt(a.base)
	if ip, err := vfs.Install(d, nil); err == nil {
		a.disk, a.ip = d, ip
	} else if !errors.Is(err, vfs.ErrNoSeam) {
		a.installErr = err
	}
	return a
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

// Crash cuts node's power at this instant, then stops it and rolls its disk back:
//
//  1. the mount is marked crashed first, so every later write, fdatasync and fsync on it fails
//     with vfs.ErrCrashed and none can reach the durable image;
//  2. the net seam closes the node's listeners and every connection in which either endpoint
//     belongs to it, so peers see a dead transport rather than a graceful close;
//  3. stop, when non-nil, closes or abandons the node's process state (an embedded etcd server,
//     for example). Its shutdown path may try to sync, but step 1 already forbids it;
//  4. the mount is rolled back to its durable image, which is the state every sync and
//     committed directory change had reached when the mark landed.
//
// A write that was in flight at step 1 is discarded by step 4 even if its syscall was still
// running, because the rollback runs after the mount lock is released by that syscall. The
// node's addresses are released in step 2, so [Env.Restart] and a fresh server can bind them
// again.
func (e Env) Crash(node string, stop func()) error {
	if e.disk == nil {
		return fmt.Errorf("runner: Env.Crash(%q): this Env was not made by the runner", node)
	}
	if e.Net == nil {
		return fmt.Errorf("runner: Env.Crash(%q): no net seam; a crash needs the simulated transport", node)
	}
	if node == "" {
		return fmt.Errorf("runner: Env.Crash: the unlabelled harness has no node to crash")
	}
	if err := e.disk.markCrashed(node); err != nil {
		return err
	}
	e.Net.CrashNode(node)
	if stop != nil {
		stop()
	}
	return e.disk.rollback(node)
}

// Restart brings node back after [Env.Crash]: the durable image becomes the live baseline
// again, and the node's goroutines may bind their addresses and open its files. The bench
// starts the fresh server itself, over the same mount.
func (e Env) Restart(node string) error {
	if e.disk == nil {
		return fmt.Errorf("runner: Env.Restart(%q): this Env was not made by the runner", node)
	}
	return e.disk.restart(node)
}

// VFSDigest is the simulated disk's digest over every mount: logical names and file contents,
// never host scratch paths, descriptors or inode numbers. A test can put it in its Details so
// two processes that ran the same seed are compared on the disk state too.
func (e Env) VFSDigest() (string, error) {
	if e.disk == nil {
		return "", fmt.Errorf("runner: Env.VFSDigest: this Env was not made by the runner")
	}
	return e.disk.digest()
}

// ArmDiskFaults installs sched's vfs.disk faults on node's mount, replacing whatever was
// armed there at mount time. It is for a bench that must arm a disk fault at a chosen point in
// its drive rather than at bring-up. When a file sync is lost, the mount is marked crashed
// before the hook returns, so its own later writes and syncs cannot commit; onLostSync then
// runs while the mount lock is still held and must not block or call Env.Crash. A drive
// goroutine may receive a signal from it and call Env.Crash, which stops the node and rolls the
// marked mount back.
func (e Env) ArmDiskFaults(node string, sched *faults.Schedule, onLostSync func()) error {
	if e.disk == nil {
		return fmt.Errorf("runner: Env.ArmDiskFaults(%q): this Env was not made by the runner", node)
	}
	return e.disk.armFaults(node, sched, onLostSync)
}

func (a *armDisk) mount(node string) (string, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.installErr != nil {
		return "", fmt.Errorf("runner: Env.Mount(%q): %w", node, a.installErr)
	}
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

// markCrashed freezes node's mount without rolling it back. It is the first step of Env.Crash.
func (a *armDisk) markCrashed(node string) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.disk == nil {
		return fmt.Errorf("runner: crash %q: this run mounted no disk", node)
	}
	return a.disk.MarkCrashed(node)
}

// rollback restores node's durable image. It waits for any operation already inside the mount,
// so a write that was in flight when the mark landed cannot survive.
func (a *armDisk) rollback(node string) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.disk == nil {
		return fmt.Errorf("runner: roll back %q: this run mounted no disk", node)
	}
	return a.disk.Rollback(node)
}

// restart clears the crashed state after a rollback.
func (a *armDisk) restart(node string) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.disk == nil {
		return fmt.Errorf("runner: restart %q: this run mounted no disk", node)
	}
	return a.disk.Restart(node)
}

// digest is the disk state a process can compare with another process's.
func (a *armDisk) digest() (string, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.disk == nil {
		return "", fmt.Errorf("runner: digest: this run mounted no disk")
	}
	return a.disk.Digest()
}

// armFaults replaces node's mount hooks with sched's disk faults. When a file sync is lost the
// mount is marked crashed at that instant, before bbolt or etcd can issue another write or
// sync, and onLostSync is called to wake the drive goroutine that will stop the node.
func (a *armDisk) armFaults(node string, sched *faults.Schedule, onLostSync func()) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.disk == nil {
		return fmt.Errorf("runner: arm disk faults on %q: this run mounted no disk", node)
	}
	m, err := a.disk.Lookup(node)
	if err != nil {
		return err
	}
	fa, err := vfs.ScheduleFaults(sched, a.clock)
	if err != nil {
		return err
	}
	if base := fa.LoseSync; base != nil {
		fa.LoseSync = func(p string) bool {
			hit := base(p)
			if hit {
				m.MarkCrashed()
				if onLostSync != nil {
					onLostSync()
				}
			}
			return hit
		}
	}
	m.SetFaults(fa)
	return nil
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
		return nil, a.installErr
	}
	a.ip.Uninstall()
	rec := &VFSRecord{Mounts: append([]string(nil), a.mounts...), Bypass: a.ip.Bypass(), ProcDenied: a.ip.ProcDenied(), Reads: vfsReadsNote}
	sort.Strings(rec.Mounts)
	err := a.disk.Close()
	a.disk, a.ip = nil, nil
	if len(rec.Mounts) == 0 && len(rec.ProcDenied) == 0 {
		return nil, err
	}
	return rec, err
}
