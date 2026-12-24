package bench

import (
	"os"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"time"
)

// HostCPU is a vmstat-style view of the whole machine during the measured
// window, read from /proc (Linux only; absent elsewhere). It answers a question
// the process' own CPU time cannot: was the machine busy with something else, or
// was the hypervisor taking CPU time away (steal)?
type HostCPU struct {
	Source            string    `json:"source"`
	UserPct           float64   `json:"user_pct"`
	NicePct           float64   `json:"nice_pct"`
	SystemPct         float64   `json:"system_pct"`
	IdlePct           float64   `json:"idle_pct"`
	IowaitPct         float64   `json:"iowait_pct"`
	IrqPct            float64   `json:"irq_pct"`
	SoftirqPct        float64   `json:"softirq_pct"`
	StealPct          float64   `json:"steal_pct"`
	CtxSwitchesPerSec float64   `json:"context_switches_per_sec"`
	InterruptsPerSec  float64   `json:"interrupts_per_sec"`
	LoadAvgAtEnd      []float64 `json:"loadavg_at_end,omitempty"` // 1, 5 and 15 minutes
	CgroupCPUMax      string    `json:"cgroup_cpu_max,omitempty"` // CPU quota of the container or cgroup, if any
	CPUModel          string    `json:"cpu_model,omitempty"`
}

// cpuSample is one reading of the aggregate "cpu" line of /proc/stat plus the
// context-switch and interrupt counters.
type cpuSample struct {
	user, nice, system, idle, iowait, irq, softirq, steal uint64
	ctxt, intr                                            uint64
}

// parseProcStat reads the aggregate cpu line (jiffies: user nice system idle
// iowait irq softirq steal ...), "ctxt" and the total of "intr".
func parseProcStat(text string) (cpuSample, bool) {
	var s cpuSample
	found := false
	for _, line := range strings.Split(text, "\n") {
		f := strings.Fields(line)
		if len(f) < 2 {
			continue
		}
		switch f[0] {
		case "cpu":
			vals := make([]uint64, 0, 10)
			for _, x := range f[1:] {
				v, err := strconv.ParseUint(x, 10, 64)
				if err != nil {
					return s, false
				}
				vals = append(vals, v)
			}
			if len(vals) < 4 {
				return s, false
			}
			get := func(i int) uint64 {
				if i < len(vals) {
					return vals[i]
				}
				return 0 // older kernels have fewer columns
			}
			s.user, s.nice, s.system, s.idle = get(0), get(1), get(2), get(3)
			s.iowait, s.irq, s.softirq, s.steal = get(4), get(5), get(6), get(7)
			found = true
		case "ctxt":
			s.ctxt, _ = strconv.ParseUint(f[1], 10, 64)
		case "intr":
			s.intr, _ = strconv.ParseUint(f[1], 10, 64)
		}
	}
	return s, found
}

func (s cpuSample) total() uint64 {
	return s.user + s.nice + s.system + s.idle + s.iowait + s.irq + s.softirq + s.steal
}

// readHostSample reads /proc/stat; ok is false where it does not exist (macOS).
func readHostSample(path string) (cpuSample, bool) {
	b, err := os.ReadFile(path)
	if err != nil {
		return cpuSample{}, false
	}
	return parseProcStat(string(b))
}

// diffHost turns two samples taken `wall` apart into percentages of total CPU time.
func diffHost(a, b cpuSample, wall time.Duration) *HostCPU {
	total := float64(b.total()) - float64(a.total())
	if total <= 0 || wall <= 0 {
		return nil
	}
	pct := func(x, y uint64) float64 { return 100 * (float64(y) - float64(x)) / total }
	h := &HostCPU{
		Source:     "/proc/stat",
		UserPct:    pct(a.user, b.user),
		NicePct:    pct(a.nice, b.nice),
		SystemPct:  pct(a.system, b.system),
		IdlePct:    pct(a.idle, b.idle),
		IowaitPct:  pct(a.iowait, b.iowait),
		IrqPct:     pct(a.irq, b.irq),
		SoftirqPct: pct(a.softirq, b.softirq),
		StealPct:   pct(a.steal, b.steal),
	}
	if b.ctxt >= a.ctxt {
		h.CtxSwitchesPerSec = float64(b.ctxt-a.ctxt) / wall.Seconds()
	}
	if b.intr >= a.intr {
		h.InterruptsPerSec = float64(b.intr-a.intr) / wall.Seconds()
	}
	return h
}

var (
	safeCgroup = regexp.MustCompile(`^[0-9a-z ]{1,40}$`)
	safeModel  = regexp.MustCompile(`^[A-Za-z0-9 ().@,/_+-]{1,100}$`)
)

// addStaticHostInfo adds the load average, the cgroup CPU quota and the CPU model.
// Each value is only kept if it has the expected plain format.
func addStaticHostInfo(h *HostCPU, loadavgPath, cgroupPath, cpuinfoPath string) {
	if b, err := os.ReadFile(loadavgPath); err == nil {
		f := strings.Fields(string(b))
		if len(f) >= 3 {
			var la []float64
			for _, x := range f[:3] {
				if v, err := strconv.ParseFloat(x, 64); err == nil {
					la = append(la, v)
				}
			}
			if len(la) == 3 {
				h.LoadAvgAtEnd = la
			}
		}
	}
	if b, err := os.ReadFile(cgroupPath); err == nil {
		if s := strings.TrimSpace(string(b)); safeCgroup.MatchString(s) {
			h.CgroupCPUMax = s
		}
	}
	if b, err := os.ReadFile(cpuinfoPath); err == nil {
		for _, line := range strings.Split(string(b), "\n") {
			if strings.HasPrefix(line, "model name") {
				if i := strings.Index(line, ":"); i >= 0 {
					if m := strings.TrimSpace(line[i+1:]); safeModel.MatchString(m) {
						h.CPUModel = m
					}
				}
				break
			}
		}
	}
}

// hostWindow measures the host between two moments. Start it with beginHost and
// finish it with End.
type hostWindow struct {
	start   cpuSample
	startAt time.Time
	ok      bool
}

func beginHost() *hostWindow {
	s, ok := readHostSample("/proc/stat")
	return &hostWindow{start: s, startAt: time.Now(), ok: ok}
}

// End returns nil when /proc/stat could not be read at either end.
func (w *hostWindow) End() *HostCPU {
	if w == nil || !w.ok {
		return nil
	}
	e, ok := readHostSample("/proc/stat")
	if !ok {
		return nil
	}
	h := diffHost(w.start, e, time.Since(w.startAt))
	if h != nil {
		addStaticHostInfo(h, "/proc/loadavg", "/sys/fs/cgroup/cpu.max", "/proc/cpuinfo")
	}
	return h
}

// nproc is what the nproc command prints: the number of CPUs this process may
// use (the affinity mask on Linux). GOMAXPROCS is reported next to it because the
// two can differ, and neither knows about a cgroup CPU quota (see cgroup_cpu_max).
func nproc() int { return runtime.NumCPU() }
