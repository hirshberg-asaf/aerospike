package bench

import (
	"math"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

const statA = `cpu  1000 0 500 8000 100 10 20 50 0 0
cpu0 500 0 250 4000 50 5 10 25 0 0
intr 5000 1 2 3
ctxt 70000
btime 1700000000
`

const statB = `cpu  1600 0 800 8800 200 20 30 150 0 0
cpu0 800 0 400 4400 100 10 15 75 0 0
intr 9000 1 2 3
ctxt 130000
btime 1700000000
`

func TestParseProcStat(t *testing.T) {
	s, ok := parseProcStat(statA)
	if !ok || s.user != 1000 || s.system != 500 || s.idle != 8000 || s.iowait != 100 || s.steal != 50 || s.ctxt != 70000 || s.intr != 5000 {
		t.Fatalf("%+v %v", s, ok)
	}
	if s.total() != 1000+500+8000+100+10+20+50 {
		t.Errorf("total = %d", s.total())
	}
	// an old kernel has only 4 columns
	if o, ok := parseProcStat("cpu  1 2 3 4\nctxt 9\n"); !ok || o.idle != 4 || o.steal != 0 || o.ctxt != 9 {
		t.Errorf("old kernel: %+v %v", o, ok)
	}
	for _, bad := range []string{"", "nothing here", "cpu  1 2 x 4\n", "cpu  1 2\n"} {
		if _, ok := parseProcStat(bad); ok {
			t.Errorf("%q accepted", bad)
		}
	}
}

func TestDiffHostPercentagesAndRates(t *testing.T) {
	a, _ := parseProcStat(statA)
	b, _ := parseProcStat(statB)
	h := diffHost(a, b, 10*time.Second)
	if h == nil {
		t.Fatal("nil")
	}
	// deltas: user 600, system 300, idle 800, iowait 100, irq 10, softirq 10, steal 100 => total 1920
	want := map[string]float64{"user": 600, "system": 300, "idle": 800, "iowait": 100, "steal": 100}
	got := map[string]float64{"user": h.UserPct, "system": h.SystemPct, "idle": h.IdlePct, "iowait": h.IowaitPct, "steal": h.StealPct}
	for k, w := range want {
		if math.Abs(got[k]-100*w/1920) > 1e-9 {
			t.Errorf("%s = %.4f, want %.4f", k, got[k], 100*w/1920)
		}
	}
	sum := h.UserPct + h.NicePct + h.SystemPct + h.IdlePct + h.IowaitPct + h.IrqPct + h.SoftirqPct + h.StealPct
	if math.Abs(sum-100) > 1e-9 {
		t.Errorf("percentages add up to %.6f", sum)
	}
	if h.CtxSwitchesPerSec != 6000 || h.InterruptsPerSec != 400 {
		t.Errorf("rates: %v %v", h.CtxSwitchesPerSec, h.InterruptsPerSec)
	}
	if diffHost(a, a, time.Second) != nil || diffHost(a, b, 0) != nil {
		t.Error("an empty interval must give nil")
	}
}

func TestStaticHostInfoKeepsOnlyPlainValues(t *testing.T) {
	dir := t.TempDir()
	write := func(name, content string) string {
		p := filepath.Join(dir, name)
		os.WriteFile(p, []byte(content), 0o644)
		return p
	}
	h := &HostCPU{}
	addStaticHostInfo(h,
		write("loadavg", "0.52 0.40 0.31 2/345 12345\n"),
		write("cpumax", "200000 100000\n"),
		write("cpuinfo", "processor\t: 0\nmodel name\t: Intel(R) Xeon(R) Platinum 8259CL CPU @ 2.50GHz\nflags\t: fpu\n"))
	if len(h.LoadAvgAtEnd) != 3 || h.LoadAvgAtEnd[0] != 0.52 || h.CgroupCPUMax != "200000 100000" || !strings.Contains(h.CPUModel, "Xeon") {
		t.Fatalf("%+v", h)
	}
	h2 := &HostCPU{}
	addStaticHostInfo(h2, write("la2", "x y z"), write("cg2", "/some/path/10.0.0.1:3000"), write("ci2", "model name\t: host-10.0.0.1:3000;rm -rf\n"))
	if h2.LoadAvgAtEnd != nil || h2.CgroupCPUMax != "" || h2.CPUModel != "" {
		t.Errorf("unsafe values were kept: %+v", h2)
	}
	addStaticHostInfo(&HostCPU{}, "/nonexistent/a", "/nonexistent/b", "/nonexistent/c") // must not panic
}

func TestHostWindowIsNilWithoutProc(t *testing.T) {
	if _, ok := readHostSample("/nonexistent/stat"); ok {
		t.Fatal("read a file that does not exist")
	}
	w := &hostWindow{ok: false}
	if w.End() != nil {
		t.Error("a window that could not start must end as nil")
	}
	if nproc() < 1 {
		t.Error("nproc")
	}
}
