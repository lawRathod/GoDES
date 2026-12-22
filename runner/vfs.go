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
	// Refused counts, by operation, the calls on a path under a mount that the disk does not
	// model and failed with EPERM: chown, lchown, link, symlink and chdir.
	Refused map[string]uint64 `json:"vfs_refused,omitempty"`
	// ProcDenied counts, by normalized path below /proc, the reads the synthetic
	// view refused with ENOENT. It is present when a run tried to read a path the
	// view does not synthesize (for example /proc/self/maps, /proc/net/tcp or
	// another simulated pid's /proc entry). /proc/self, /proc/cpuinfo,
	// /proc/meminfo and /proc/diskstats are synthesized.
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

	// syncMu guards syncs: node name -> counts per 100ms virtual bucket.
	// The mount calls its sync hook under the mount lock, in the bubble.
	syncMu sync.Mutex
	syncs  map[string][]int64
}

var armDiskSeq atomic.Uint64

// diskPrefix names every mount the way the bench sees it: node n1's data directory is
// /tmp/godes-disk-n1 in every process, while its host mirror is the arm's unique base. A system
// that writes its data directory into its files or logs (CockroachDB does both) then writes the
// same bytes on every run of a seed. The name is a child of /tmp, which exists on every Linux
// host, so resolving it (filepath.EvalSymlinks lstats each parent) needs nothing synthesized.
const diskPrefix = "/tmp/godes-disk-"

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
		syncs: map[string][]int64{},
	}
	d := vfs.NewAtLogical(a.base, diskPrefix)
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
//  1. Freeze captures the mount's durable image and makes every later file and directory sync
//     return success without committing anything, so a graceful shutdown cannot flush a
//     post-crash write into the surviving image;
//  2. the net seam closes the node's listeners and every connection in which either endpoint
//     belongs to it, so peers see a dead transport rather than a graceful close;
//  3. stop, when non-nil, closes or abandons the node's process state (an embedded etcd server,
//     for example). Its shutdown path may write and sync; the freeze discards all of it;
//  4. the frozen durable image is restored, and the mount stays down until [Env.Restart].
//
// The freeze takes the mount lock, so a write already inside it finishes first; the captured
// image is the durable state at the instant the freeze returned, and the later restore replaces
// it. The node's addresses are released in step 2, so a fresh server can bind them again.
func (e Env) Crash(node string, stop func()) error {
	return e.crashNode(node, stop, "Crash",
		func(node string) (*vfs.Snapshot, error) { return e.disk.freeze(node) },
		func(node string) { e.Net.CrashNode(node) })
}

// CrashProcess is crash.process: the process dies but its host does not, so the
// OS page cache keeps every unsynced write. The live image is captured first,
// then the stop callback runs and its own writes and syncs are discarded by the
// restore. Peers get ECONNRESET on every established connection. The mount
// stays down until [Env.Restart].
func (e Env) CrashProcess(node string, stop func()) error {
	return e.crashNode(node, stop, "CrashProcess",
		func(node string) (*vfs.Snapshot, error) { return e.disk.freezeLive(node) },
		func(node string) { e.Net.CrashNodeReset(node) })
}

// CrashHost is crash.host: the host is lost, so the disk rolls back to its
// durable image and peers hear nothing on old connections (no FIN, no RST)
// until their own timeouts. The stop callback's writes and syncs are discarded
// by the restore. The mount stays down until [Env.Restart].
func (e Env) CrashHost(node string, stop func()) error {
	return e.crashNode(node, stop, "CrashHost",
		func(node string) (*vfs.Snapshot, error) { return e.disk.freeze(node) },
		func(node string) { e.Net.CrashNodeSilence(node) })
}

// crashNode is the shared sequence behind the three crash kinds. freeze is the
// durability boundary; cut is the transport effect.
func (e Env) crashNode(node string, stop func(), name string,
	freeze func(string) (*vfs.Snapshot, error), cut func(string)) error {
	if e.disk == nil {
		return fmt.Errorf("runner: Env.%s(%q): this Env was not made by the runner", name, node)
	}
	if e.Net == nil {
		return fmt.Errorf("runner: Env.%s(%q): no net seam; a crash needs the simulated transport", name, node)
	}
	if node == "" {
		return fmt.Errorf("runner: Env.%s: the unlabelled harness has no node to crash", name)
	}
	snap, err := freeze(node)
	if err != nil {
		return err
	}
	cut(node)
	if stop != nil {
		stop()
	}
	return e.disk.restore(node, snap)
}

// Restart brings node back after a crash: the durable image becomes the live baseline
// again, and the node's goroutines may bind their addresses and open its files. The bench
// starts the fresh server itself, over the same mount.
func (e Env) Restart(node string) error {
	if e.disk == nil {
		return fmt.Errorf("runner: Env.Restart(%q): this Env was not made by the runner", node)
	}
	if e.Net != nil {
		// A crash.host leaves its addresses marked down until the host is back;
		// the fresh server's bind would clear them anyway, and clearing here
		// also covers a start that binds a different address.
		e.Net.ResumeNode(node)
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
// its drive rather than at bring-up. When a file sync is lost, onLostSync runs with the logical
// path of the sync while the mount lock is still held and must not block or call Env.Crash. A
// drive goroutine may receive a signal from it and call Env.Crash, which freezes the durable
// image at that instant, stops the node, and restores the frozen image.
func (e Env) ArmDiskFaults(node string, sched *faults.Schedule, onLostSync func(path string)) error {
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
		d := vfs.NewAtLogical(a.base, diskPrefix)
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
	m.OnSync(func(dir bool) { a.noteSync(node) })
	fa, err := vfs.ScheduleFaultsFor(a.sched, node, a.clock)
	if err != nil {
		return "", fmt.Errorf("runner: Env.Mount(%q): %w", node, err)
	}
	m.SetFaults(fa)
	return m.Dir(), nil
}

// noteSync records one durability barrier for node on the run's 100ms grid.
// A run beyond the grid's cap folds into the last bucket, which the timeline
// reports as truncated.
func (a *armDisk) noteSync(node string) {
	ms := a.clock().Milliseconds()
	if ms < 0 {
		ms = 0
	}
	b := int(ms / netBucketMs)
	if b >= timelineMaxBuckets {
		b = timelineMaxBuckets - 1
	}
	a.syncMu.Lock()
	s := a.syncs[node]
	if len(s) <= b {
		s = append(s, make([]int64, b+1-len(s))...)
	}
	s[b]++
	a.syncs[node] = s
	a.syncMu.Unlock()
}

// syncSeries returns a copy of each node's fsync counts on the 100ms grid.
func (a *armDisk) syncSeries() map[string][]int64 {
	if a == nil {
		return nil
	}
	a.syncMu.Lock()
	defer a.syncMu.Unlock()
	out := make(map[string][]int64, len(a.syncs))
	for node, s := range a.syncs {
		out[node] = append([]int64(nil), s...)
	}
	return out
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
	return vfs.ValidateFaults(s)
}

// freeze captures node's durable image and makes its later syncs no-ops.
func (a *armDisk) freeze(node string) (*vfs.Snapshot, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.disk == nil {
		return nil, fmt.Errorf("runner: freeze %q: this run mounted no disk", node)
	}
	return a.disk.Freeze(node)
}

// freezeLive captures node's live image for a process crash and makes its later
// syncs no-ops.
func (a *armDisk) freezeLive(node string) (*vfs.Snapshot, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.disk == nil {
		return nil, fmt.Errorf("runner: freeze live %q: this run mounted no disk", node)
	}
	return a.disk.FreezeLive(node)
}

// mounted reports whether node has a mount, without creating one.
func (a *armDisk) mounted(node string) bool {
	if a == nil {
		return false
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.disk == nil {
		return false
	}
	_, err := a.disk.Lookup(node)
	return err == nil
}

// restore puts a frozen image back and leaves the mount down.
func (a *armDisk) restore(node string, snap *vfs.Snapshot) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.disk == nil {
		return fmt.Errorf("runner: restore %q: this run mounted no disk", node)
	}
	return a.disk.Restore(node, snap)
}

// restart clears the crashed state after a restore.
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

// armFaults replaces node's mount hooks with sched's disk faults. A lost sync reports its path
// to the drive goroutine, which decides when to freeze and stop the node.
func (a *armDisk) armFaults(node string, sched *faults.Schedule, onLostSync func(path string)) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.disk == nil {
		return fmt.Errorf("runner: arm disk faults on %q: this run mounted no disk", node)
	}
	m, err := a.disk.Lookup(node)
	if err != nil {
		return err
	}
	fa, err := vfs.ScheduleFaultsFor(sched, node, a.clock)
	if err != nil {
		return err
	}
	if base := fa.LoseSync; base != nil {
		fa.LoseSync = func(p string) bool {
			hit := base(p)
			if hit && onLostSync != nil {
				onLostSync(p)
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
	rec := &VFSRecord{Mounts: append([]string(nil), a.mounts...), Bypass: a.ip.Bypass(), Refused: a.ip.Refused(), ProcDenied: a.ip.ProcDenied(), Reads: vfsReadsNote}
	sort.Strings(rec.Mounts)
	err := a.disk.Close()
	a.disk, a.ip = nil, nil
	if len(rec.Mounts) == 0 && len(rec.ProcDenied) == 0 {
		return nil, err
	}
	return rec, err
}
