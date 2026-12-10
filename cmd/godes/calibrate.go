package main

import (
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/lawRathod/GoDES/internal/seam"
	"github.com/lawRathod/GoDES/runner"
)

const calibrateUsage = `godes calibrate [-record DIR] [-trials N]

Measure the real cost of each CPU-ledger charge class on this machine and print
the rates (picoseconds per unit) to commit as the calibrated constants in
internal/seam/cpu.go.

Three classes are timed directly, OUTSIDE any bubble, at GOMAXPROCS=1, with the
real wall clock; each rate is the median of N trials:

  syscall   one raw getppid: the kernel entry and exit every syscall pays
  byte      the marginal cost of a byte copied by pread from a page-cached file,
            at the etcd run's mean payload size
  message   one 1-byte message written to and read from a loopback TCP socket:
            what the host pays to move a message the simulated network delivers

The dispatch rate is fitted to an etcd run (seed 1, quiet, both of its arms).
The run is started with DSTCPUCAL=1, so the runner prints the host CPU time
each bubble consumed; its record counts every charge. What the three timed
classes do not explain is the work between parks, so

  dispatch = (bubble CPU - syscalls*syscall - bytes*byte - messages*message) / dispatches

and the calibration run's modelled busy equals the CPU it really used. The
bare scheduler cost of a park (a two-goroutine channel ping-pong) is printed
beside it for reference.

  -record DIR    keep the etcd run's records under DIR (default: a temp dir)
  -trials N      trials per timed class (default 7)
`

func calibrateCommand(args []string) error { return runCalibrate(args, os.Stdout, os.Stderr) }

func runCalibrate(args []string, stdout, stderr io.Writer) error {
	fs := flag.NewFlagSet("calibrate", flag.ContinueOnError)
	fs.SetOutput(stderr)
	record := fs.String("record", "", "keep the etcd run's records under this directory")
	trials := fs.Int("trials", 7, "trials per class")
	fs.Usage = func() { fmt.Fprint(stderr, calibrateUsage) }
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil
		}
		return err
	}
	if *trials < 1 {
		return fmt.Errorf("calibrate: -trials must be at least 1")
	}

	root, err := repoRoot()
	if err != nil {
		return err
	}
	dir := *record
	if dir == "" {
		if dir, err = os.MkdirTemp("", "godes-calibrate-"); err != nil {
			return err
		}
		defer os.RemoveAll(dir)
	}
	fmt.Fprintln(stdout, "# calibrate: running etcd seed 1 quiet with DSTCPUCAL=1")
	cmd := exec.Command("go", "tool", "godes", "bench", "etcd", "-seed", "1", "-faults", "quiet", "-record", dir)
	cmd.Dir = root
	cmd.Env = append(os.Environ(), "DSTCPUCAL=1")
	var out strings.Builder
	cmd.Stdout, cmd.Stderr = &out, &out
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("calibrate: etcd run: %w\n%s", err, out.String())
	}
	mix, err := readCalibrationMix(dir, out.String())
	if err != nil {
		return err
	}
	payload := 1
	if mix.Messages > 0 {
		payload = int(mix.Bytes / (2 * mix.Messages))
	}
	payload = min(max(payload, 64), 1<<20)

	prev := runtime.GOMAXPROCS(1)
	defer runtime.GOMAXPROCS(prev)

	park, err := median(*trials, measureDispatch)
	if err != nil {
		return err
	}
	sys, err := median(*trials, measureSyscall)
	if err != nil {
		return err
	}
	perByte, err := median(*trials, func() (float64, error) { return measureByte(payload) })
	if err != nil {
		return err
	}
	message, err := median(*trials, measureMessage)
	if err != nil {
		return err
	}
	m := seam.CPUModel{
		SyscallPs: uint64(sys + 0.5),
		BytePs:    uint64(perByte + 0.5),
		MessagePs: uint64(message + 0.5),
	}
	explained := mix.Syscalls*m.SyscallPs + mix.Bytes*m.BytePs + mix.Messages*m.MessagePs
	cpuPs := uint64(mix.CPUNs) * 1000
	if mix.Dispatches == 0 || cpuPs <= explained {
		return fmt.Errorf("calibrate: the etcd run's CPU (%d ns) does not exceed what syscalls, bytes and messages explain (%d ps) over %d dispatches",
			mix.CPUNs, explained, mix.Dispatches)
	}
	m.DispatchPs = (cpuPs - explained + mix.Dispatches/2) / mix.Dispatches

	fmt.Fprintf(stdout, "# machine: %s\n", machineLine())
	fmt.Fprintf(stdout, "# etcd arms: %s; bubble CPU %d ns\n", strings.Join(mix.Arms, ", "), mix.CPUNs)
	fmt.Fprintf(stdout, "# etcd counts: dispatches=%d syscalls=%d bytes=%d messages=%d -> payload %d bytes\n",
		mix.Dispatches, mix.Syscalls, mix.Bytes, mix.Messages, payload)
	fmt.Fprintf(stdout, "# timed: %d trials per class, median; bare park (scheduler only) %.0f ps\n", *trials, park)
	fmt.Fprintf(stdout, "dispatch_ps=%d syscall_ps=%d byte_ps=%d message_ps=%d\n",
		m.DispatchPs, m.SyscallPs, m.BytePs, m.MessagePs)
	return nil
}

// calibrationMix is the etcd run: its bubbles' host CPU and their charge
// counts, summed over every arm that printed a CPUCAL line.
type calibrationMix struct {
	Arms                                  []string
	CPUNs                                 int64
	Dispatches, Syscalls, Bytes, Messages uint64
}

var cpuCalRE = regexp.MustCompile(`CPUCAL arm=(\S+) cpu_ns=(\d+)`)

func readCalibrationMix(dir, output string) (calibrationMix, error) {
	var mix calibrationMix
	cpu := map[string]int64{}
	for _, m := range cpuCalRE.FindAllStringSubmatch(output, -1) {
		ns, err := strconv.ParseInt(m[2], 10, 64)
		if err != nil {
			return mix, err
		}
		cpu[m[1]] = ns
	}
	if len(cpu) == 0 {
		return mix, fmt.Errorf("calibrate: the etcd run printed no CPUCAL line:\n%s", output)
	}
	paths, _ := filepath.Glob(filepath.Join(dir, "*", "*", "*", "record.json"))
	sort.Strings(paths)
	for _, path := range paths {
		b, err := os.ReadFile(path)
		if err != nil {
			return mix, err
		}
		var rec runner.Record
		if err := json.Unmarshal(b, &rec); err != nil {
			return mix, fmt.Errorf("calibrate: %s: %w", path, err)
		}
		ns, ok := cpu[rec.Arm]
		if !ok || rec.CPU == nil {
			continue
		}
		delete(cpu, rec.Arm)
		mix.Arms = append(mix.Arms, rec.Arm)
		mix.CPUNs += ns
		rows := []runner.CPUCounts{rec.CPU.Unattributed}
		for _, n := range rec.CPU.Nodes {
			rows = append(rows, runner.CPUCounts{Dispatches: n.Dispatches, Syscalls: n.Syscalls, Bytes: n.Bytes, Messages: n.Messages})
		}
		for _, r := range rows {
			mix.Dispatches += r.Dispatches
			mix.Syscalls += r.Syscalls
			mix.Bytes += r.Bytes
			mix.Messages += r.Messages
		}
	}
	if len(cpu) != 0 {
		return mix, fmt.Errorf("calibrate: no record with a cpu block for arm(s) %v under %s", cpu, dir)
	}
	return mix, nil
}

// median runs one measurement n times and returns the median picoseconds.
func median(n int, fn func() (float64, error)) (float64, error) {
	xs := make([]float64, 0, n)
	for i := 0; i < n; i++ {
		v, err := fn()
		if err != nil {
			return 0, err
		}
		xs = append(xs, v)
	}
	sort.Float64s(xs)
	return xs[len(xs)/2], nil
}

func psPer(d time.Duration, n int) float64 { return float64(d.Nanoseconds()) * 1000 / float64(n) }

// measureDispatch is two goroutines handing a token back and forth: every
// hand-off parks one goroutine and wakes the other.
func measureDispatch() (float64, error) {
	const rounds = 200_000
	ping, pong := make(chan struct{}), make(chan struct{})
	go func() {
		for range ping {
			pong <- struct{}{}
		}
	}()
	start := time.Now()
	for i := 0; i < rounds; i++ {
		ping <- struct{}{}
		<-pong
	}
	d := time.Since(start)
	close(ping)
	return psPer(d, 2*rounds), nil
}

func measureSyscall() (float64, error) {
	const calls = 200_000
	start := time.Now()
	for i := 0; i < calls; i++ {
		syscall.Syscall(syscall.SYS_GETPPID, 0, 0, 0)
	}
	return psPer(time.Since(start), calls), nil
}

// measureByte is the marginal cost of a byte: a pread of payload bytes minus
// a pread of one byte, over payload-1 bytes, from a file the page cache holds.
func measureByte(payload int) (float64, error) {
	f, err := os.CreateTemp("", "godes-calibrate-")
	if err != nil {
		return 0, err
	}
	defer os.Remove(f.Name())
	defer f.Close()
	if _, err := f.Write(make([]byte, payload)); err != nil {
		return 0, err
	}
	buf := make([]byte, payload)
	const calls = 50_000
	timed := func(n int) (time.Duration, error) {
		start := time.Now()
		for i := 0; i < calls; i++ {
			if _, err := f.ReadAt(buf[:n], 0); err != nil {
				return 0, err
			}
		}
		return time.Since(start), nil
	}
	if _, err := timed(payload); err != nil { // warm the page cache
		return 0, err
	}
	big, err := timed(payload)
	if err != nil {
		return 0, err
	}
	small, err := timed(1)
	if err != nil {
		return 0, err
	}
	extra := big - small
	if extra < 0 {
		extra = 0
	}
	return psPer(extra, calls*(payload-1)), nil
}

// measureMessage writes one byte to a loopback TCP connection and reads it at
// the other end, on one goroutine: the host's cost of one small message, both
// sides, with no scheduler hand-off in it.
func measureMessage() (float64, error) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return 0, err
	}
	defer ln.Close()
	accepted := make(chan net.Conn, 1)
	go func() {
		c, err := ln.Accept()
		if err != nil {
			accepted <- nil
			return
		}
		accepted <- c
	}()
	client, err := net.Dial("tcp", ln.Addr().String())
	if err != nil {
		return 0, err
	}
	defer client.Close()
	server := <-accepted
	if server == nil {
		return 0, fmt.Errorf("calibrate: loopback accept failed")
	}
	defer server.Close()
	if tc, ok := client.(*net.TCPConn); ok {
		_ = tc.SetNoDelay(true)
	}
	const msgs = 50_000
	b := []byte{1}
	r := make([]byte, 1)
	start := time.Now()
	for i := 0; i < msgs; i++ {
		if _, err := client.Write(b); err != nil {
			return 0, err
		}
		if _, err := io.ReadFull(server, r); err != nil {
			return 0, err
		}
	}
	return psPer(time.Since(start), msgs), nil
}

// machineLine names the hardware the rates belong to.
func machineLine() string {
	model := "unknown CPU"
	if b, err := os.ReadFile("/proc/cpuinfo"); err == nil {
		for _, line := range strings.Split(string(b), "\n") {
			if k, v, ok := strings.Cut(line, ":"); ok && strings.TrimSpace(k) == "model name" {
				model = strings.TrimSpace(v)
				break
			}
		}
	}
	kernel := "unknown kernel"
	var u syscall.Utsname
	if syscall.Uname(&u) == nil {
		var sb strings.Builder
		for _, c := range u.Release {
			if c == 0 {
				break
			}
			sb.WriteByte(byte(c))
		}
		kernel = sb.String()
	}
	return fmt.Sprintf("%s, %d CPUs, linux %s, %s/%s, %s", model, runtime.NumCPU(), kernel,
		runtime.GOOS, runtime.GOARCH, runtime.Version())
}
