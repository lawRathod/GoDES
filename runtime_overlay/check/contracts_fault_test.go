//go:build dstseed && faultcheck

package overlaycheck

import (
	"errors"
	"fmt"
	"math/rand"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"syscall"
	"testing"
	"testing/synctest"
	"time"

	"github.com/lawRathod/GoDES/faults"
)

func TestContractFaultDeadlineScale(t *testing.T) {
	declareContract(t, "faulthooks/runtime/time.hook:14")
	installSchedule(t, magnitudeSchedule(t, faults.Fault{
		Site: faults.SiteTimer, Kind: faults.Delay, Rate: 1000, Scale: 500,
	}))

	var elapsed time.Duration
	synctest.Test(t, func(t *testing.T) {
		start := time.Now()
		time.Sleep(100 * time.Millisecond)
		elapsed = time.Since(start)
	})
	if elapsed < 45*time.Millisecond || elapsed > 55*time.Millisecond {
		t.Fatalf("a 100ms sleep under a 500 permille deadline scale took %v, want about 50ms", elapsed)
	}
	if _, _, permille, _, _, _ := dstFaultCfg(); permille != 500 {
		t.Fatalf("installed deadline permille = %d, want 500", permille)
	}
	if _, _, fired := dstFaultStats(); fired == 0 {
		t.Fatal("deadline fault did not fire")
	}
}

func TestContractFaultClockScale(t *testing.T) {
	declareContract(t, "faulthooks/runtime/synctest.hook:16")
	installSchedule(t, magnitudeSchedule(t, faults.Fault{
		Site: faults.SiteClock, Kind: faults.Delay, Rate: 1000, Scale: 2000,
	}))

	var elapsed time.Duration
	synctest.Test(t, func(t *testing.T) {
		start := time.Now()
		time.Sleep(50 * time.Millisecond)
		elapsed = time.Since(start)
	})
	if elapsed < 95*time.Millisecond || elapsed > 110*time.Millisecond {
		t.Fatalf("a 50ms sleep under a 2000 permille clock scale took %v, want about 100ms", elapsed)
	}
}

func TestContractFaultSkew(t *testing.T) {
	declareContract(t, "faulthooks/runtime/synctest.hook:16")
	installSchedule(t, magnitudeSchedule(t, faults.Fault{
		Site: faults.SiteClock, Kind: faults.Skew, Rate: 1000, Offset: 1000 * time.Millisecond,
	}))

	var elapsed time.Duration
	synctest.Test(t, func(t *testing.T) {
		start := time.Now()
		time.Sleep(10 * time.Millisecond)
		elapsed = time.Since(start)
	})
	if elapsed < time.Second {
		t.Fatalf("a 1000ms skew produced only %v of elapsed time", elapsed)
	}
	if _, _, _, _, _, offset := dstFaultCfg(); offset != 1000 {
		t.Fatalf("installed skew offset = %dms, want 1000", offset)
	}
	if _, _, fired := dstFaultStats(); fired != 1 {
		t.Fatalf("skew fired %d times, want once (a jump, not a per-advance transform)", fired)
	}
}

func TestContractFaultTimerDrop(t *testing.T) {
	declareContract(t, "faulthooks/runtime/time.hook:16")
	installSchedule(t, magnitudeSchedule(t, faults.Fault{
		Site: faults.SiteTimer, Kind: faults.Drop, Rate: 1000,
	}))

	var elapsed time.Duration
	synctest.Test(t, func(t *testing.T) {
		start := time.Now()
		time.Sleep(10 * time.Millisecond)
		elapsed = time.Since(start)
	})
	if elapsed < time.Hour {
		t.Fatalf("a dropped timer resolved after %v, want the deferred maxWhen deadline", elapsed)
	}
}

func TestContractFaultSeedCollapse(t *testing.T) {
	declareContract(t, "faulthooks/math/rand/rand.hook:19")
	installSchedule(t, magnitudeSchedule(t, faults.Fault{
		Site: faults.SiteRand, Kind: faults.Collapse, Rate: 1000,
	}))

	var a, b int64
	synctest.Test(t, func(t *testing.T) {
		dstSetSeed(42)
		a = rand.New(rand.NewSource(1)).Int63()
		b = rand.New(rand.NewSource(2)).Int63()
	})
	if a != b {
		t.Fatalf("seed collapse left two generators distinct: %d vs %d", a, b)
	}
}

// TestChildFaultLostWake is a real deadlock: a semaphore release chosen by the
// fault is skipped, so a waiter never wakes.
func TestChildFaultLostWake(t *testing.T) {
	if os.Getenv("OVERLAY_CHILD_LOSTWAKE") != "1" {
		t.Skip("child probe")
	}
	installFromEnv(t)
	synctest.Test(t, func(t *testing.T) {
		dstSetSeed(42)
		var mu sync.Mutex
		var wg sync.WaitGroup
		for i := 0; i < 4; i++ {
			wg.Add(1)
			go func() {
				defer wg.Done()
				for k := 0; k < 2; k++ {
					mu.Lock()
					mu.Unlock()
				}
			}()
		}
		wg.Wait()
	})
	fmt.Println("LOSTWAKE completed")
}

func TestContractFaultLostWake(t *testing.T) {
	declareContract(t, "faulthooks/runtime/sema.hook:14")

	out, err := runTestBinary(t, "TestChildFaultLostWake", map[string]string{
		"OVERLAY_CHILD_LOSTWAKE": "1",
		"DSTLOSTWAKE":            "0:0:1000",
	}, 30*time.Second)
	if err == nil {
		t.Fatalf("lost-wake fault was armed but the workload completed:\n%s", out)
	}
	if !strings.Contains(out, "deadlock") {
		t.Fatalf("lost-wake child failed for the wrong reason:\n%s", out)
	}
}

// TestChildFaultStrand arms the strand fault and reports how many of the
// spawned goroutines ever ran. A dropped runqput leaves the goroutine
// unqueued, so the count stays below the number spawned. Gosched spins the
// scheduler without depending on wall-clock timers (sysmon is off under the
// seam), and os.Exit avoids waiting for the lost goroutines forever.
func TestChildFaultStrand(t *testing.T) {
	if os.Getenv("OVERLAY_CHILD_STRAND") != "1" {
		t.Skip("child probe")
	}
	installFromEnv(t)
	runtime.GOMAXPROCS(1)
	const n = 16
	done := make(chan int, n)
	for i := 0; i < n; i++ {
		go func(i int) { done <- i }(i)
	}
	for i := 0; i < 100; i++ {
		runtime.Gosched()
	}
	fmt.Printf("STRAND completed=%d\n", len(done))
	os.Exit(0)
}

func TestContractFaultStrand(t *testing.T) {
	declareContract(t, "faulthooks/runtime/proc.hook:14")

	out, err := runTestBinary(t, "TestChildFaultStrand", map[string]string{
		"OVERLAY_CHILD_STRAND": "1",
		"DSTSTRAND":            "0:0:1000",
	}, 20*time.Second)
	if err != nil {
		t.Fatalf("strand child failed before reporting: %v\n%s", err, out)
	}
	var completed int
	if _, err := fmt.Sscanf(field(t, out, "STRAND"), "completed=%d", &completed); err != nil {
		t.Fatalf("bad STRAND line: %v\n%s", err, out)
	}
	if completed >= 16 {
		t.Fatalf("strand fault dropped no goroutine: %d of 16 ran", completed)
	}
}

func TestContractFaultIORead(t *testing.T) {
	declareContract(t, "faulthooks/internal/poll/fd_unix.hook:10")
	path := filepath.Join(t.TempDir(), "io.txt")
	if err := os.WriteFile(path, []byte("payload"), 0o600); err != nil {
		t.Fatal(err)
	}
	installIO(t,
		faults.Fault{Site: faults.SiteIO, Kind: faults.Delay, Rate: 1000, Offset: 20 * time.Millisecond},
		faults.Fault{Site: faults.SiteIO, Kind: faults.Fail, Key: "read", Rate: 1000},
	)
	var err error
	var elapsed time.Duration
	synctest.Test(t, func(t *testing.T) {
		start := time.Now()
		_, err = os.ReadFile(path)
		elapsed = time.Since(start)
	})
	if !errors.Is(err, syscall.EIO) {
		t.Fatalf("read did not carry the injected EIO: %v", err)
	}
	if elapsed < 20*time.Millisecond {
		t.Fatalf("read took %v: the 20ms per-op delay did not apply", elapsed)
	}
}

func TestContractFaultIOPread(t *testing.T) {
	declareContract(t, "faulthooks/internal/poll/fd_unix.hook:15")
	path := filepath.Join(t.TempDir(), "io.txt")
	if err := os.WriteFile(path, []byte("payload"), 0o600); err != nil {
		t.Fatal(err)
	}
	f, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	installIO(t,
		faults.Fault{Site: faults.SiteIO, Kind: faults.Delay, Rate: 1000, Offset: 20 * time.Millisecond},
		faults.Fault{Site: faults.SiteIO, Kind: faults.Fail, Key: "pread", Rate: 1000},
	)
	var readErr error
	var elapsed time.Duration
	synctest.Test(t, func(t *testing.T) {
		start := time.Now()
		_, readErr = f.ReadAt(make([]byte, 3), 0)
		elapsed = time.Since(start)
	})
	if !errors.Is(readErr, syscall.EIO) {
		t.Fatalf("pread did not carry the injected EIO: %v", readErr)
	}
	if elapsed < 20*time.Millisecond {
		t.Fatalf("pread took %v: the delay did not apply", elapsed)
	}
}

func TestContractFaultIOWrite(t *testing.T) {
	declareContract(t, "faulthooks/internal/poll/fd_unix.hook:20")
	path := filepath.Join(t.TempDir(), "io.txt")
	installIO(t,
		faults.Fault{Site: faults.SiteIO, Kind: faults.Delay, Rate: 1000, Offset: 20 * time.Millisecond},
		faults.Fault{Site: faults.SiteIO, Kind: faults.Fail, Key: "read", Rate: 1000},
	)
	var writeErr error
	var elapsed time.Duration
	synctest.Test(t, func(t *testing.T) {
		start := time.Now()
		writeErr = os.WriteFile(path, []byte("payload"), 0o600)
		elapsed = time.Since(start)
	})
	if writeErr != nil {
		t.Fatalf("write was failed by a read-keyed fault: %v", writeErr)
	}
	if elapsed < 20*time.Millisecond {
		t.Fatalf("write took %v: the delay did not apply", elapsed)
	}
}

func TestContractFaultIOPwrite(t *testing.T) {
	declareContract(t, "faulthooks/internal/poll/fd_unix.hook:25")
	path := filepath.Join(t.TempDir(), "io.txt")
	f, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	installIO(t,
		faults.Fault{Site: faults.SiteIO, Kind: faults.Delay, Rate: 1000, Offset: 20 * time.Millisecond},
		faults.Fault{Site: faults.SiteIO, Kind: faults.Fail, Key: "read", Rate: 1000},
	)
	var writeErr error
	var elapsed time.Duration
	synctest.Test(t, func(t *testing.T) {
		start := time.Now()
		_, writeErr = f.WriteAt([]byte("payload"), 0)
		elapsed = time.Since(start)
	})
	if writeErr != nil {
		t.Fatalf("pwrite was failed by a read-keyed fault: %v", writeErr)
	}
	if elapsed < 20*time.Millisecond {
		t.Fatalf("pwrite took %v: the delay did not apply", elapsed)
	}
}

func TestContractFaultRawFsync(t *testing.T) {
	declareContract(t,
		"faulthooks/syscall/zsyscall_linux_amd64.hook:11",
		"faulthooks/syscall/zsyscall_linux_amd64.hook:16",
	)
	path := filepath.Join(t.TempDir(), "io.txt")
	f, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if _, err := f.Write([]byte("payload")); err != nil {
		t.Fatal(err)
	}
	fd := int(f.Fd())

	before := dstIORead()
	if err := syscall.Fdatasync(fd); err != nil {
		t.Fatalf("Fdatasync: %v", err)
	}
	afterData := dstIORead()
	if afterData != before+1 {
		t.Fatalf("Fdatasync counted %d durability operations, want 1", afterData-before)
	}
	if err := syscall.Fsync(fd); err != nil {
		t.Fatalf("Fsync: %v", err)
	}
	afterSync := dstIORead()
	if afterSync != afterData+1 {
		t.Fatalf("Fsync counted %d durability operations, want 1", afterSync-afterData)
	}
}

func TestContractFaultTrapSyscall(t *testing.T) {
	declareContract(t, "faulthooks/syscall/syscall_linux.hook:12")
	path := filepath.Join(t.TempDir(), "io.txt")
	if err := os.WriteFile(path, []byte("payload"), 0o600); err != nil {
		t.Fatal(err)
	}
	f, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	buf := make([]byte, 3)
	before := dstTrapRead()
	if _, err := syscall.Read(int(f.Fd()), buf); err != nil {
		t.Fatalf("syscall.Read: %v", err)
	}
	if got := dstTrapRead() - before; got != 1 {
		t.Fatalf("Syscall counted %d raw file traps, want 1", got)
	}
}

func TestContractFaultTrapSyscall6(t *testing.T) {
	declareContract(t, "faulthooks/syscall/syscall_linux.hook:15")
	path := filepath.Join(t.TempDir(), "io.txt")
	if err := os.WriteFile(path, []byte("payload"), 0o600); err != nil {
		t.Fatal(err)
	}
	f, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	buf := make([]byte, 3)
	before := dstTrapRead()
	if _, err := syscall.Pread(int(f.Fd()), buf, 0); err != nil {
		t.Fatalf("syscall.Pread: %v", err)
	}
	if got := dstTrapRead() - before; got != 1 {
		t.Fatalf("Syscall6 counted %d raw file traps, want 1", got)
	}
}
