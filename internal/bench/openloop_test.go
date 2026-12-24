package bench

import (
	"encoding/json"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/hirshberg-asaf/aerospike/internal/metrics"
)

func counterOp(name string, calls *atomic.Int64, f func()) Op {
	return Op{Name: name, Primary: name, Run: func(w *Worker) error {
		calls.Add(1)
		if f != nil {
			f()
		}
		return nil
	}}
}

func openOpts(warmup, duration time.Duration) OpenOptions {
	return OpenOptions{Warmup: warmup, Duration: duration, Interval: 50 * time.Millisecond, MaxInflight: 1000, Seed: 5}
}

func TestOpenLoopHitsTheTargetRate(t *testing.T) {
	var n atomic.Int64
	out, err := RunOpen([]Stream{{Name: "s", Op: counterOp("s", &n, nil), Rate: 2000}}, &Env{}, metrics.NewRecorder(), openOpts(100*time.Millisecond, 500*time.Millisecond))
	if err != nil {
		t.Fatal(err)
	}
	s := out.Streams[0]
	if s.Scheduled < 999 || s.Scheduled > 1001 {
		t.Errorf("scheduled slots = %d, want 2000/s x 0.5s = 1000", s.Scheduled)
	}
	if s.Issued != s.Scheduled || s.Dropped != 0 || s.FromSchedule.Count != s.Issued || s.FromSchedule.OK != s.Issued {
		t.Errorf("%+v", s)
	}
	if n.Load() < s.Issued+150 { // the warmup requests ran too (about 200)
		t.Errorf("only %d calls in total, the warmup did not run", n.Load())
	}
	res := BuildOpenResult(Op{Name: "s", Primary: "s"}, Meta{Op: "s", OpenOpts: openOpts(100*time.Millisecond, 500*time.Millisecond)}, out)
	if f := res.OpenLoop.Streams[0].FractionTarget; f < 0.98 || f > 1.02 || !res.Verdict.Passed {
		t.Errorf("fraction %.3f, verdict %+v", f, res.Verdict)
	}
}

func TestOpenLoopStreamsHaveIndependentRates(t *testing.T) {
	var a, b atomic.Int64
	out, err := RunOpen([]Stream{
		{Name: "fast", Op: counterOp("fast", &a, nil), Rate: 3000},
		{Name: "slow", Op: counterOp("slow", &b, nil), Rate: 300},
	}, &Env{}, metrics.NewRecorder(), openOpts(0, 400*time.Millisecond))
	if err != nil {
		t.Fatal(err)
	}
	fast, slow := out.Streams[0], out.Streams[1]
	if fast.Scheduled < 1198 || fast.Scheduled > 1202 || slow.Scheduled < 118 || slow.Scheduled > 122 {
		t.Errorf("scheduled: fast %d (want 1200), slow %d (want 120)", fast.Scheduled, slow.Scheduled)
	}
	if fast.OpName != "fast" || slow.TargetRate != 300 {
		t.Errorf("%+v %+v", fast, slow)
	}
}

// A system that cannot keep up: slots are dropped, the achieved rate is far below
// the target and the verdict says so, naming the stream.
func TestShortfallIsDroppedAndFailsTheRun(t *testing.T) {
	var n atomic.Int64
	op := counterOp("slowop", &n, func() { time.Sleep(20 * time.Millisecond) })
	o := openOpts(0, 400*time.Millisecond)
	o.MaxInflight = 2 // capacity: 2 requests per 20 ms = 100 per second, against a target of 500
	out, err := RunOpen([]Stream{{Name: "slowop", Op: op, Rate: 500}}, &Env{}, metrics.NewRecorder(), o)
	if err != nil {
		t.Fatal(err)
	}
	s := out.Streams[0]
	if s.Dropped < 100 || s.Issued >= s.Scheduled {
		t.Fatalf("expected many dropped slots: %+v", s)
	}
	res := BuildOpenResult(Op{Name: "slowop", Primary: "slowop"}, Meta{Op: "slowop", OpenOpts: o}, out)
	if res.Verdict.Passed || len(res.Verdict.RateChecks) != 1 || res.Verdict.RateChecks[0].Passed {
		t.Fatalf("verdict: %+v", res.Verdict)
	}
	for _, want := range []string{"stream slowop", "of the 500/s target", "below the 95% required", "slots were dropped", "2 requests were already in flight"} {
		if !strings.Contains(res.Verdict.Reason, want) {
			t.Errorf("reason lacks %q: %s", want, res.Verdict.Reason)
		}
	}
	if res.OpenLoop.DroppedTotal != s.Dropped {
		t.Errorf("dropped total %d", res.OpenLoop.DroppedTotal)
	}
}

// The coordinated-omission property. Everything stalls for 150 ms in the middle of
// the run: a closed loop with a few workers would record a few slow calls; the open
// loop records every slot that was due during the stall, each with the time it
// really waited since its SCHEDULED start.
func TestStallIsCountedFromTheScheduledStart(t *testing.T) {
	var n atomic.Int64
	t0 := time.Now()
	stallFrom, stallTo := t0.Add(100*time.Millisecond), t0.Add(250*time.Millisecond)
	op := counterOp("stalled", &n, func() {
		if now := time.Now(); now.After(stallFrom) && now.Before(stallTo) {
			time.Sleep(time.Until(stallTo))
		}
	})
	o := openOpts(0, 500*time.Millisecond)
	o.MaxInflight = 10_000
	out, err := RunOpen([]Stream{{Name: "stalled", Op: op, Rate: 1000}}, &Env{}, metrics.NewRecorder(), o)
	if err != nil {
		t.Fatal(err)
	}
	s := out.Streams[0]
	if s.Dropped != 0 || s.Issued != s.Scheduled || s.FromSchedule.OK != s.Scheduled {
		t.Fatalf("every slot must be issued and complete: %+v", s)
	}
	if s.FromSchedule.Max < 100_000 { // the first stalled request waited about 150 ms
		t.Errorf("max latency from the scheduled start = %d us, want at least 100000", s.FromSchedule.Max)
	}
	if s.FromSchedule.P90 < 20_000 { // about 30% of the slots were due during the stall
		t.Errorf("p90 = %d us: the slots due during the stall are missing from the latency distribution", s.FromSchedule.P90)
	}
}

func TestLateSlotsAreCounted(t *testing.T) {
	var n atomic.Int64
	run := func(lateAfter time.Duration) StreamOutcome {
		o := openOpts(0, 300*time.Millisecond)
		o.LateAfter = lateAfter
		out, err := RunOpen([]Stream{{Name: "s", Op: counterOp("s", &n, nil), Rate: 5000}}, &Env{}, metrics.NewRecorder(), o)
		if err != nil {
			t.Fatal(err)
		}
		return out.Streams[0]
	}
	if s := run(time.Nanosecond); s.Late == 0 || s.Late > s.Issued {
		t.Errorf("with a 1 ns threshold nearly every slot is late: %d of %d", s.Late, s.Issued)
	}
	if s := run(time.Hour); s.Late != 0 {
		t.Errorf("nothing is late within an hour: %d", s.Late)
	}
}

func TestOpenLoopIntervalsNeverMixPhases(t *testing.T) {
	var n atomic.Int64
	const warmup, measured = 130 * time.Millisecond, 300 * time.Millisecond
	out, err := RunOpen([]Stream{{Name: "s", Op: counterOp("s", &n, nil), Rate: 2000}}, &Env{}, metrics.NewRecorder(), openOpts(warmup, measured))
	if err != nil {
		t.Fatal(err)
	}
	var lastWarm, covered float64
	var measureCalls int64
	for i, iv := range out.Streams[0].Intervals {
		switch iv.Phase {
		case "warmup":
			lastWarm = iv.AtSec
		case "measure":
			if iv.AtSec < warmup.Seconds() {
				t.Errorf("a measure interval ends inside the warmup (%.3fs)", iv.AtSec)
			}
			prev := warmup.Seconds()
			if i > 0 {
				prev = out.Streams[0].Intervals[i-1].AtSec
			}
			covered += iv.AtSec - prev
			measureCalls += iv.Calls
		}
	}
	if lastWarm < warmup.Seconds()-0.04 || lastWarm > warmup.Seconds()+0.05 {
		t.Errorf("warmup interval closed at %.3fs, warmup is %.3fs", lastWarm, warmup.Seconds())
	}
	if covered < measured.Seconds()-0.08 {
		t.Errorf("measure intervals cover %.3fs of %.3fs", covered, measured.Seconds())
	}
	if d := measureCalls - out.Streams[0].FromSchedule.Count; d > 40 || d < -40 {
		t.Errorf("measure intervals hold %d completions, the window recorded %d", measureCalls, out.Streams[0].FromSchedule.Count)
	}
	if len(out.Intervals) == 0 || out.Intervals[len(out.Intervals)-1].Phase != "measure" {
		t.Errorf("aggregate intervals: %+v", out.Intervals)
	}
}

func TestOpenRunValidation(t *testing.T) {
	var n atomic.Int64
	good := Stream{Name: "s", Op: counterOp("s", &n, nil), Rate: 100}
	rec := metrics.NewRecorder()
	for name, tc := range map[string]struct {
		streams []Stream
		opts    OpenOptions
	}{
		"no streams":        {nil, openOpts(0, time.Second)},
		"zero duration":     {[]Stream{good}, openOpts(0, 0)},
		"zero rate":         {[]Stream{{Name: "s", Op: good.Op, Rate: 0}}, openOpts(0, time.Second)},
		"no Run":            {[]Stream{{Name: "s", Op: Op{Name: "x", Primary: "x"}, Rate: 10}}, openOpts(0, time.Second)},
		"zero max inflight": {[]Stream{good}, OpenOptions{Duration: time.Second}},
	} {
		if _, err := RunOpen(tc.streams, &Env{}, rec, tc.opts); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	chk := good
	chk.Op.Check = func(*Env) error { return errTest }
	if _, err := RunOpen([]Stream{chk}, &Env{}, rec, openOpts(0, time.Second)); err == nil {
		t.Error("a failing environment check was ignored")
	}
}

var errTest = errString("environment check failed")

type errString string

func (e errString) Error() string { return string(e) }

func TestResolveStreams(t *testing.T) {
	mixed, _ := Lookup("mixed")
	st, err := ResolveStreams(mixed, nil)
	if err != nil || len(st) != 3 {
		t.Fatalf("%v %v", st, err)
	}
	want := map[string]float64{"read": 10_000, "add_view": 15_000, "set_pref": 1_000}
	for _, s := range st {
		if s.Rate != want[s.Name] || s.Op.Name != s.Name || s.Op.Run == nil {
			t.Errorf("%s: %+v", s.Name, s)
		}
	}
	st, _ = ResolveStreams(mixed, map[string]float64{"read": 15_000, "add_view": 22_500, "set_pref": 1_500})
	if st[0].Rate != 15_000 || st[1].Rate != 22_500 || st[2].Rate != 1_500 {
		t.Errorf("overrides: %+v", st)
	}
	if _, err := ResolveStreams(mixed, map[string]float64{"read": -1}); err == nil || !strings.Contains(err.Error(), "--read-rate") {
		t.Errorf("negative rate: %v", err)
	}
	// the optional streams are left out unless a rate is given, so existing runs are unchanged
	if len(st) != 3 {
		t.Errorf("%d streams by default, want the 3 of the peak", len(st))
	}
	st, err = ResolveStreams(mixed, map[string]float64{"create_user": 50, "delete_user": 50})
	if err != nil || len(st) != 5 || st[3].Name != "create_user" || st[3].Rate != 50 || st[4].Name != "delete_user" || st[4].Op.Name != "delete_user" {
		t.Errorf("with create and delete: %+v %v", st, err)
	}
	if st, _ = ResolveStreams(mixed, map[string]float64{"create_user": 0}); len(st) != 3 {
		t.Errorf("an explicit zero rate must leave the optional stream out: %d streams", len(st))
	}
	if _, err = ResolveStreams(mixed, map[string]float64{"delete_user": -5}); err == nil || !strings.Contains(err.Error(), "--delete-rate") {
		t.Errorf("negative optional rate: %v", err)
	}
	read, _ := Lookup("read")
	if _, err := ResolveStreams(read, nil); err == nil {
		t.Error("a plain operation needs a rate")
	}
	if st, err := ResolveStreams(read, map[string]float64{"read": 5000}); err != nil || len(st) != 1 || st[0].Rate != 5000 {
		t.Errorf("%v %v", st, err)
	}
}

func synthOpen(streams ...StreamOutcome) *OpenOutcome {
	return &OpenOutcome{Measured: 10 * time.Second, Streams: streams, MaxInflight: 256, LateAfter: time.Millisecond}
}

func stream(name string, target float64, ok, bad int64) StreamOutcome {
	return StreamOutcome{Name: name, OpName: name, TargetRate: target, Scheduled: int64(target * 10), Issued: ok + bad,
		FromSchedule: metrics.OpSnapshot{Name: "scheduled", Count: ok + bad, OK: ok, Other: bad}}
}

func TestOpenVerdictBoundaries(t *testing.T) {
	meta := Meta{Op: "mixed", OpenOpts: openOpts(0, 10*time.Second)}
	op := Op{Name: "mixed", Primary: "mixed"}
	cases := []struct {
		name string
		o    *OpenOutcome
		pass bool
		want string
	}{
		{"exactly 95%", synthOpen(stream("read", 1000, 9500, 0)), true, ""},
		{"just under 95%", synthOpen(stream("read", 1000, 9499, 0)), false, "below the 95% required"},
		{"one stream short", synthOpen(stream("read", 1000, 10000, 0), stream("add_view", 1500, 14000, 0)), false, "stream add_view"},
		{"all fine", synthOpen(stream("read", 1000, 10000, 0), stream("add_view", 1500, 15000, 0)), true, ""},
		{"errors over 1%", synthOpen(stream("read", 1000, 9890, 110)), false, "more than the 1% allowed"},
		{"errors exactly 1%", synthOpen(stream("read", 1000, 9900, 100)), true, ""},
		{"no calls", synthOpen(stream("read", 1000, 0, 0)), false, "no calls were recorded"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			v := BuildOpenResult(op, meta, c.o).Verdict
			if v.Passed != c.pass || v.RateThreshold != 0.95 || v.Reason == "" || len(v.RateChecks) == 0 {
				t.Fatalf("%+v", v)
			}
			if c.want != "" && !strings.Contains(v.Reason, c.want) {
				t.Errorf("reason %q lacks %q", v.Reason, c.want)
			}
		})
	}
	o := synthOpen(stream("read", 1000, 10000, 0))
	o.StillInFlight = 7
	if v := BuildOpenResult(op, meta, o).Verdict; v.Passed || !strings.Contains(v.Reason, "drain timeout") {
		t.Errorf("requests still in flight must fail the run: %+v", v)
	}
}

func TestOpenResultJSONShape(t *testing.T) {
	o := synthOpen(stream("read", 1000, 10000, 0), stream("set_pref", 100, 1000, 0))
	o.Host = &HostCPU{Source: "/proc/stat", StealPct: 1.5, IdlePct: 50}
	o.Streams[0].Late, o.Streams[0].Dropped = 3, 2
	res := BuildOpenResult(Op{Name: "mixed", Primary: "mixed"}, Meta{Op: "mixed", ConfigRedacted: "seeds=2-hosts-configured", OpenOpts: openOpts(0, 10*time.Second)}, o)
	b, err := json.Marshal(res)
	if err != nil {
		t.Fatal(err)
	}
	var m map[string]any
	json.Unmarshal(b, &m)
	for _, k := range []string{"run", "dataset", "effective_client_policies", "config_redacted", "throughput", "latency_us", "client_saturation", "intervals", "verdict", "open_loop", "host_cpu"} {
		if _, ok := m[k]; !ok {
			t.Errorf("missing %q", k)
		}
	}
	run := m["run"].(map[string]any)
	if run["mode"] != "open_loop" || run["nproc"] == nil || run["gomaxprocs"] == nil {
		t.Errorf("run: %v", run)
	}
	ol := m["open_loop"].(map[string]any)
	if ol["dropped_slots_total"].(float64) != 2 || ol["late_slots_total"].(float64) != 3 || ol["max_inflight"].(float64) != 256 {
		t.Errorf("open_loop: %v", ol)
	}
	s0 := ol["streams"].([]any)[0].(map[string]any)
	for _, k := range []string{"name", "target_per_sec", "achieved_ok_per_sec", "fraction_of_target", "scheduled_slots", "issued", "dropped_slots", "late_slots", "ok", "error_rate",
		"latency_from_scheduled_start_us", "service_time_us", "issue_delay_us", "intervals"} {
		if _, ok := s0[k]; !ok {
			t.Errorf("stream lacks %q", k)
		}
	}
	if s0["achieved_ok_per_sec"].(float64) != 1000 || s0["fraction_of_target"].(float64) != 1 {
		t.Errorf("stream: %v", s0)
	}
	th := m["throughput"].(map[string]any)
	if th["ok"].(float64) != 11000 || th["primary_metric"] != "mixed" {
		t.Errorf("throughput: %v", th)
	}
}

// Dropped slots set "saturated" and produce the warning; the verdict is NOT changed by it.
func TestDroppedSlotsSetSaturatedWithoutChangingTheVerdict(t *testing.T) {
	meta := Meta{Op: "mixed", OpenOpts: openOpts(0, 10*time.Second)}
	op := Op{Name: "mixed", Primary: "mixed"}

	clean := BuildOpenResult(op, meta, synthOpen(stream("read", 1000, 10000, 0), stream("add_view", 1500, 15000, 0)))
	if clean.OpenLoop.Saturated || clean.OpenLoop.Streams[0].Saturated || clean.OpenLoop.SaturationWarning() != "" {
		t.Fatalf("no dropped slots must not be saturated: %+v", clean.OpenLoop)
	}
	for _, n := range clean.Notes {
		if strings.Contains(n, "SATURATED") {
			t.Errorf("a clean run has the warning in its notes: %s", n)
		}
	}

	o := synthOpen(stream("read", 1000, 10000, 0), stream("add_view", 1500, 15000, 0))
	o.Streams[0].Dropped, o.Streams[1].Dropped = 34, 62 // 0.4% of the slots: well within 95% and 1%
	sat := BuildOpenResult(op, meta, o)
	if !sat.OpenLoop.Saturated || !sat.OpenLoop.Streams[0].Saturated || !sat.OpenLoop.Streams[1].Saturated {
		t.Fatalf("dropped slots must set saturated: %+v", sat.OpenLoop)
	}
	if sat.Verdict.Passed != clean.Verdict.Passed || sat.Verdict.Reason != clean.Verdict.Reason || !sat.Verdict.Passed {
		t.Errorf("the verdict must not change: clean %+v, saturated %+v", clean.Verdict, sat.Verdict)
	}
	w := sat.OpenLoop.SaturationWarning()
	for _, want := range []string{"WARNING: SATURATED", "96 slots were dropped", "read 34", "add_view 62", "256 requests were already in flight", "does not change the pass/fail"} {
		if !strings.Contains(w, want) {
			t.Errorf("warning lacks %q: %s", want, w)
		}
	}
	found := false
	for _, n := range sat.Notes {
		found = found || strings.Contains(n, "WARNING: SATURATED")
	}
	if !found {
		t.Error("the warning is not in the result notes")
	}
	// only the stream that dropped slots is flagged
	o2 := synthOpen(stream("read", 1000, 10000, 0), stream("add_view", 1500, 15000, 0))
	o2.Streams[1].Dropped = 3
	r2 := BuildOpenResult(op, meta, o2)
	if r2.OpenLoop.Streams[0].Saturated || !r2.OpenLoop.Streams[1].Saturated || !r2.OpenLoop.Saturated {
		t.Errorf("per-stream flags: %+v", r2.OpenLoop.Streams)
	}
	b, _ := json.Marshal(sat)
	var m map[string]any
	json.Unmarshal(b, &m)
	ol := m["open_loop"].(map[string]any)
	if ol["saturated"] != true || ol["streams"].([]any)[0].(map[string]any)["saturated"] != true {
		t.Errorf("JSON: %v", ol)
	}
	b2, _ := json.Marshal(clean)
	var m2 map[string]any
	json.Unmarshal(b2, &m2)
	if v, ok := m2["open_loop"].(map[string]any)["saturated"]; !ok || v != false {
		t.Errorf("a clean run must say saturated: false, got %v (present=%t)", v, ok)
	}
	var nilLoop *OpenLoopResult
	if nilLoop.SaturationWarning() != "" {
		t.Error("a closed-loop result (no open_loop section) has no warning")
	}
}
