package bench

import (
	"runtime"
	"syscall"
	"time"
)

// processCPU returns the user plus system CPU time consumed by this process so
// far (getrusage). If the call fails it returns 0.
func processCPU() time.Duration {
	var ru syscall.Rusage
	if err := syscall.Getrusage(syscall.RUSAGE_SELF, &ru); err != nil {
		return 0
	}
	tv := func(t syscall.Timeval) time.Duration {
		return time.Duration(t.Sec)*time.Second + time.Duration(t.Usec)*time.Microsecond
	}
	return tv(ru.Utime) + tv(ru.Stime)
}

// cpuUtilization is CPU time divided by (wall time x number of cores): 1.0 means
// every core was busy for the whole interval.
func cpuUtilization(cpu, wall time.Duration) float64 {
	if wall <= 0 {
		return 0
	}
	return float64(cpu) / (float64(wall) * float64(runtime.NumCPU()))
}
