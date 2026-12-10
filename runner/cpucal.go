package runner

import (
	"fmt"
	"os"
	"time"
)

// cpuCalEnv makes Drive print the host CPU time each bubble consumed, as
// `CPUCAL arm=<arm> cpu_ns=<n>`. `godes calibrate` sets it on the one etcd run
// the CPU model's dispatch rate is fitted to; nothing else reads the line.
const cpuCalEnv = "DSTCPUCAL"

// cpuCalStart reads the process CPU time before a bubble, or -1 when no
// calibration was asked for.
func cpuCalStart() time.Duration {
	if os.Getenv(cpuCalEnv) != "1" {
		return -1
	}
	return processCPU()
}

// cpuCalReport prints what the bubble that started at start consumed. It runs
// outside the bubble, after it closed, so it cannot change the run.
func cpuCalReport(arm string, start time.Duration) {
	if start < 0 {
		return
	}
	fmt.Printf("CPUCAL arm=%s cpu_ns=%d\n", arm, (processCPU() - start).Nanoseconds())
}
