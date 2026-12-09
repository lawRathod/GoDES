//go:build dstfault

package machine_test

import (
	"os"
	"syscall"
	"testing"
	"testing/synctest"
	"time"

	"github.com/lawRathod/GoDES/faults"
	"github.com/lawRathod/GoDES/faults/machine"
	"github.com/lawRathod/GoDES/seed"
)

// The syscall-layer site, tested directly instead of inferred from a bench.
func TestSyscallAndFDPathsBothReachTheAction(t *testing.T) {
	sched, err := faults.New(42, 0, faults.Fault{
		Site: faults.SiteIO, Kind: faults.Delay, Rate: 1000, Offset: time.Millisecond, Key: "fsync"})
	if err != nil {
		t.Fatalf("schedule: %v", err)
	}
	armed, err := machine.InstallWith(sched, machine.Options{Sleep: func(time.Duration) {}})
	if err != nil {
		t.Fatalf("install: %v", err)
	}
	if !armed {
		t.Fatal("no fault was armed: the experiment would prove nothing")
	}
	// The I/O site is a deliberate no-op without a virtual clock (dstIOFault returns nil when
	// dstFaultBubbleNow() == 0), so the calls themselves must happen inside the bubble.
	synctest.Test(t, syscallAndFDPaths)
}

func syscallAndFDPaths(t *testing.T) {
	f, err := os.CreateTemp(t.TempDir(), "seam-sync")
	if err != nil {
		t.Fatalf("temp file: %v", err)
	}
	defer func() { _ = f.Close() }()
	if _, err := f.Write([]byte("x")); err != nil {
		t.Fatalf("write: %v", err)
	}

	_, reached0, fired0 := machine.Stats()
	t.Logf("after install: reached=%d fired=%d", reached0, fired0)

	// The control: the fd layer, which every bench has already proven live.
	if err := f.Sync(); err != nil {
		t.Fatalf("os.File.Sync: %v", err)
	}
	_, reached1, fired1 := machine.Stats()
	t.Logf("after os.File.Sync (fd layer): reached=%d fired=%d", reached1, fired1)

	// The question: the syscall layer, which is how etcd and bbolt actually sync.
	if err := syscall.Fdatasync(int(f.Fd())); err != nil {
		t.Fatalf("syscall.Fdatasync: %v", err)
	}
	if err := syscall.Fsync(int(f.Fd())); err != nil {
		t.Fatalf("syscall.Fsync: %v", err)
	}
	_, reached2, fired2 := machine.Stats()
	t.Logf("after syscall.Fdatasync+Fsync: reached=%d fired=%d", reached2, fired2)

	if reached1 == 0 {
		t.Skipf("control did not fire: os.File.Sync left reached=%d fired=%d, so this run cannot "+
			"judge the syscall hook", reached1, fired1)
	}
	if reached2 <= reached1 {
		t.Fatalf("the syscall hook is NOT reached: os.File.Sync moved reached to %d, and "+
			"syscall.Fdatasync/Fsync left it at %d (fired %d -> %d). The overlay is not reaching the "+
			"syscall package this binary links, or the recipe did not apply", reached1, reached2, fired1, fired2)
	}
	t.Logf("both layers reach the action: fd=%d syscall=%d", reached1, reached2)
}
