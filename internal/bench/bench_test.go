package bench

import (
	"encoding/json"
	"errors"
	"reflect"
	"regexp"
	"sync/atomic"
	"testing"
	"time"

	"github.com/hirshberg-asaf/aerospike/internal/loader"
	"github.com/hirshberg-asaf/aerospike/internal/metrics"
	"github.com/hirshberg-asaf/aerospike/internal/model"
	"github.com/hirshberg-asaf/aerospike/internal/service"
	"github.com/hirshberg-asaf/aerospike/internal/store"
	"github.com/hirshberg-asaf/aerospike/internal/synth"
)

// fixture loads users 0..users-1 (the first `active` are active) into the
// in-memory fake and wires the timing decorators the way recsvc bench does.
type fixture struct {
	mem  *store.Memory
	rec  *metrics.Recorder
	env  *Env
	user int64
}

func newFixture(t *testing.T, users, active, items int64, withTags bool) *fixture {
	t.Helper()
	m := store.NewMemory(store.SystemClock{})
	frac := float64(active) / float64(users)
	if _, err := loader.Run(loader.Options{Users: users, Items: items, ActiveFraction: frac, Workers: 4}, m); err != nil {
		t.Fatal(err)
	}
	rec := metrics.NewRecorder()
	ms := metrics.WrapStore(m, m, rec)
	pool := make([]model.Prefs, 8)
	for i := range pool {
		pool[i] = synth.Prefs(int64(1_000_000 + i))
	}
	return &fixture{mem: m, rec: rec, user: users, env: &Env{
		Svc: metrics.WrapService(service.New(ms, ms), rec), Users: ms,
		Items: items, Active: active, WithTags: withTags, PrefsPool: pool,
	}}
}

func short(c int) Options {
	return Options{Concurrency: c, Duration: 150 * time.Millisecond, Warmup: 50 * time.Millisecond, Interval: 40 * time.Millisecond, Seed: 3}
}

func TestRegistryHasTheThreeOpsAndIsExtensible(t *testing.T) {
	names := Names()
	if !reflect.DeepEqual(names, []string{"add_view", "create_user", "delete_user", "mixed", "read", "set_pref"}) {
		t.Fatalf("names = %v", names)
	}
	for _, n := range names {
		op, ok := Lookup(n)
		if !ok || op.Primary == "" || (op.Run == nil) == (len(op.Streams) == 0) {
			t.Errorf("%s: %+v (an operation has a Run function or streams, not both and not neither)", n, op)
		}
	}
	if mixed, _ := Lookup("mixed"); len(mixed.Streams) != 5 || mixed.Run != nil {
		t.Errorf("mixed: %+v", mixed)
	} else if _, err := Run(mixed, &Env{Active: 1, Items: 1}, metrics.NewRecorder(), short(1)); err == nil {
		t.Error("a mixed operation must not run closed loop")
	}
	if _, ok := Lookup("nope"); ok {
		t.Error("unknown op found")
	}
	mustPanic := func(name string, f func()) {
		defer func() {
			if recover() == nil {
				t.Errorf("%s: no panic", name)
			}
		}()
		f()
	}
	mustPanic("duplicate", func() { Register(Op{Name: "read", Primary: "x", Run: func(*Worker) error { return nil }}) })
	mustPanic("empty", func() { Register(Op{}) })

	// a new operation is added by registering it; runner.go and result.go are untouched
	var calls atomic.Int64
	Register(Op{Name: "extensibility_probe", Primary: "probe", Run: func(w *Worker) error { calls.Add(1); return nil }})
	defer func() { // leave the global registry as it was (the test may run more than once per process)
		regMu.Lock()
		delete(registry, "extensibility_probe")
		regMu.Unlock()
	}()
	op, _ := Lookup("extensibility_probe")
	rec := metrics.NewRecorder()
	if _, err := Run(op, &Env{}, rec, short(2)); err != nil || calls.Load() == 0 {
		t.Fatalf("err=%v calls=%d", err, calls.Load())
	}
}

func TestReadRecordsTheProfileAndItsTwoSteps(t *testing.T) {
	f := newFixture(t, 200, 20, 100, true)
	op, _ := Lookup("read")
	out, err := Run(op, f.env, f.rec, short(4))
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{metrics.OpProfileTotal, metrics.OpUserGet, metrics.OpTagsBatch} {
		if o, ok := out.Snapshot.Op(name); !ok || o.Count == 0 || o.Errors() != 0 {
			t.Errorf("%s: %+v", name, o)
		}
	}
	// without tags there is no batch at all
	f2 := newFixture(t, 200, 20, 100, false)
	out2, _ := Run(op, f2.env, f2.rec, short(4))
	if o, ok := out2.Snapshot.Op(metrics.OpTagsBatch); ok && o.Count != 0 {
		t.Errorf("withTags=false recorded %d tag batches", o.Count)
	}
	if o, _ := out2.Snapshot.Op(metrics.OpProfileTotal); o.Count == 0 {
		t.Error("no reads recorded")
	}
}

// add_view and set_pref must only touch the active users 0..active-1.
func TestWritesTargetOnlyActiveUsers(t *testing.T) {
	const users, active = 300, 30
	f := newFixture(t, users, active, 500, true)
	before := map[int64]*model.UserRecord{}
	for id := int64(active); id < users; id++ {
		rec, _ := f.mem.GetUser(id)
		before[id] = rec
	}
	for _, name := range []string{"add_view", "set_pref"} {
		op, _ := Lookup(name)
		out, err := Run(op, f.env, f.rec, short(8))
		if err != nil {
			t.Fatal(err)
		}
		if o, _ := out.Snapshot.Op(op.Primary); o.Count == 0 || o.Errors() != 0 {
			t.Fatalf("%s: %+v", name, o)
		}
	}
	for id := int64(active); id < users; id++ {
		after, _ := f.mem.GetUser(id)
		if !reflect.DeepEqual(before[id].Prefs, after.Prefs) || len(after.Views) != len(before[id].Views) || len(after.Views) != 0 {
			t.Fatalf("non-active user %d was modified", id)
		}
	}
	for id := int64(0); id < active; id++ {
		rec, _ := f.mem.GetUser(id)
		if err := synth.ValidatePrefsStructure(rec.Prefs); err != nil {
			t.Fatalf("active user %d: %v", id, err)
		}
		if len(rec.Views) > model.MaxViews {
			t.Fatalf("active user %d has %d views", id, len(rec.Views))
		}
	}
}

func TestWarmupIsNotRecorded(t *testing.T) {
	var all atomic.Int64
	rec := metrics.NewRecorder()
	op := Op{Name: "warm_probe", Primary: "warm_probe", Run: func(w *Worker) error {
		time.Sleep(time.Millisecond)
		all.Add(1)
		rec.Record("warm_probe", time.Millisecond, nil)
		return nil
	}}
	opts := Options{Concurrency: 4, Warmup: 200 * time.Millisecond, Duration: 200 * time.Millisecond, Interval: 50 * time.Millisecond, Seed: 1}
	out, err := Run(op, &Env{}, rec, opts)
	if err != nil {
		t.Fatal(err)
	}
	got, _ := out.Snapshot.Op("warm_probe")
	if got.Count == 0 || got.Count >= int64(float64(all.Load())*0.8) {
		t.Fatalf("recorded %d of %d calls: the warmup was not dropped", got.Count, all.Load())
	}
	if out.TotalCalls < got.Count {
		t.Errorf("total %d < recorded %d", out.TotalCalls, got.Count)
	}
	phases := map[string]int{}
	for _, iv := range out.Intervals {
		phases[iv.Phase]++
	}
	if phases["warmup"] == 0 || phases["measure"] == 0 {
		t.Errorf("interval phases: %v", phases)
	}
}

func TestRunValidation(t *testing.T) {
	op, _ := Lookup("read")
	rec := metrics.NewRecorder()
	if _, err := Run(op, &Env{Active: 1}, rec, Options{Concurrency: 0, Duration: time.Second}); err == nil {
		t.Error("zero concurrency accepted")
	}
	if _, err := Run(op, &Env{Active: 1}, rec, Options{Concurrency: 1, Duration: 0}); err == nil {
		t.Error("zero duration accepted")
	}
	if _, err := Run(op, &Env{Active: 0}, rec, short(1)); err == nil {
		t.Error("zero active users accepted")
	}
	add, _ := Lookup("add_view")
	if _, err := Run(add, &Env{Active: 5, Items: 0}, rec, short(1)); err == nil {
		t.Error("add_view without a catalog accepted")
	}
	pref, _ := Lookup("set_pref")
	if _, err := Run(pref, &Env{Active: 5}, rec, short(1)); err == nil {
		t.Error("set_pref without a prefs pool accepted")
	}
}

func snap(count, ok, other int64) *Outcome {
	return &Outcome{Measured: time.Second, Snapshot: metrics.Snapshot{Ops: []metrics.OpSnapshot{{Name: "x", Count: count, OK: ok, Other: other}}}}
}

func TestVerdictThresholdIsMoreThanOnePercent(t *testing.T) {
	op := Op{Name: "x", Primary: "x"}
	cases := []struct {
		name         string
		o            *Outcome
		exceeded, ok bool
	}{
		{"no errors", snap(1000, 1000, 0), false, true},
		{"exactly 1%", snap(1000, 990, 10), false, true},
		{"just over 1%", snap(1000, 989, 11), true, false},
		{"all failed", snap(100, 0, 100), true, false},
		{"no calls at all", snap(0, 0, 0), true, false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			v := BuildResult(op, Meta{Op: "x"}, c.o).Verdict
			if v.Exceeded != c.exceeded || v.Passed != c.ok || v.ErrorRateThreshold != 0.01 || v.Reason == "" {
				t.Fatalf("%+v", v)
			}
		})
	}
}

func TestFailingOpIsReportedInTheResultJSON(t *testing.T) {
	rec := metrics.NewRecorder()
	op := Op{Name: "always_fails", Primary: "always_fails", Run: func(w *Worker) error {
		err := errors.New("boom")
		rec.Record("always_fails", time.Microsecond, err)
		return err
	}}
	out, err := Run(op, &Env{}, rec, short(2))
	if err != nil {
		t.Fatal(err)
	}
	res := BuildResult(op, Meta{Op: op.Name, Opts: short(2)}, out)
	b, _ := json.Marshal(res)
	var m map[string]any
	json.Unmarshal(b, &m)
	v := m["verdict"].(map[string]any)
	if v["error_rate_exceeded"] != true || v["passed"] != false || v["error_rate"].(float64) != 1 {
		t.Fatalf("verdict in JSON: %v", v)
	}
}

func TestResultJSONShapeAndNoAddresses(t *testing.T) {
	f := newFixture(t, 100, 10, 50, true)
	op, _ := Lookup("read")
	yes := true
	meta := Meta{
		Op: "read", GitCommit: "abc1234", ReadWithTags: &yes, Opts: short(2),
		Dataset:        Dataset{Users: 100, ActiveUsers: 10, Items: 50},
		Policies:       map[string]any{"read_total_timeout_ms": 100, "commit_level": "COMMIT_ALL"},
		ConfigRedacted: "seeds=2-hosts-configured namespace=ecom03 auth=false",
	}
	out, err := Run(op, f.env, f.rec, meta.Opts)
	if err != nil {
		t.Fatal(err)
	}
	res := BuildResult(op, meta, out)
	b, err := json.MarshalIndent(res, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	var m map[string]any
	if err := json.Unmarshal(b, &m); err != nil {
		t.Fatal(err)
	}
	for _, k := range []string{"run", "dataset", "effective_client_policies", "config_redacted", "throughput", "latency_us", "client_saturation", "intervals", "verdict"} {
		if m[k] == nil {
			t.Errorf("missing %q", k)
		}
	}
	run := m["run"].(map[string]any)
	for _, k := range []string{"op", "concurrency", "start_utc", "end_utc", "git_commit", "go_version", "gomaxprocs", "read_with_tags", "measured_sec"} {
		if run[k] == nil {
			t.Errorf("run.%s missing", k)
		}
	}
	th := m["throughput"].(map[string]any)
	if th["ok"].(float64) <= 0 || th["ok_ops_per_sec"].(float64) <= 0 || th["primary_metric"] != "profile_total" {
		t.Errorf("throughput: %v", th)
	}
	sat := m["client_saturation"].(map[string]any)
	if sat["cores"].(float64) < 1 || sat["cpu_utilization"].(float64) < 0 {
		t.Errorf("saturation: %v", sat)
	}
	names := map[string]bool{}
	for _, l := range m["latency_us"].([]any) {
		names[l.(map[string]any)["name"].(string)] = true
	}
	if !names["profile_total"] || !names["user_get"] || !names["tags_batch"] {
		t.Errorf("latency names: %v", names)
	}
	if addr := regexp.MustCompile(`\d+\.\d+\.\d+\.\d+|[A-Za-z0-9-]+:\d{4,5}`); addr.Match(b) {
		t.Errorf("address-like text in the result JSON: %s", addr.Find(b))
	}
}

func TestDefaultOutPath(t *testing.T) {
	got := DefaultOutPath("add_view", time.Date(2026, 12, 24, 9, 5, 7, 0, time.UTC))
	if got != "results/add_view-20261224T090507Z.json" {
		t.Fatal(got)
	}
}

func TestWriteJSONCreatesTheDirectory(t *testing.T) {
	p := t.TempDir() + "/sub/dir/x.json"
	if err := WriteJSON(p, map[string]int{"a": 1}); err != nil {
		t.Fatal(err)
	}
}

// No interval may mix warmup and measured time: intervals labelled "measure"
// must lie entirely after the warmup, and the warmup interval is closed exactly
// when the warmup ends.
func TestIntervalsNeverMixWarmupAndMeasuredTime(t *testing.T) {
	rec := metrics.NewRecorder()
	op := Op{Name: "iv_probe", Primary: "iv_probe", Run: func(w *Worker) error {
		time.Sleep(time.Millisecond)
		rec.Record("iv_probe", time.Millisecond, nil)
		return nil
	}}
	const warmup, measured, interval = 130 * time.Millisecond, 240 * time.Millisecond, 50 * time.Millisecond
	out, err := Run(op, &Env{}, rec, Options{Concurrency: 2, Warmup: warmup, Duration: measured, Interval: interval, Seed: 1})
	if err != nil {
		t.Fatal(err)
	}
	var lastWarm float64
	var measureIntervals int
	for _, iv := range out.Intervals {
		switch iv.Phase {
		case "warmup":
			lastWarm = iv.AtSec
			if iv.AtSec > warmup.Seconds()+0.04 {
				t.Errorf("a warmup interval ends at %.3fs, after the warmup (%.3fs)", iv.AtSec, warmup.Seconds())
			}
		case "measure":
			measureIntervals++
			if iv.AtSec < warmup.Seconds() {
				t.Errorf("a measure interval ends at %.3fs, inside the warmup", iv.AtSec)
			}
		}
	}
	if lastWarm < warmup.Seconds()-0.04 {
		t.Errorf("the warmup interval was closed at %.3fs, before the warmup ended (%.3fs)", lastWarm, warmup.Seconds())
	}
	if measureIntervals < 3 || measureIntervals > 5 {
		t.Errorf("%d measure intervals for %v of measurement at %v each", measureIntervals, measured, interval)
	}
	// every call counted in a measure interval happened after the warmup:
	var measuredCalls int64
	for _, iv := range out.Intervals {
		if iv.Phase == "measure" {
			measuredCalls += iv.Calls
		}
	}
	// The measure intervals must cover the WHOLE measured window: their calls add
	// up to the recorded total (up to the few calls in flight at the edges).
	got, _ := out.Snapshot.Op("iv_probe")
	if d := measuredCalls - got.Count; d > 8 || d < -8 {
		t.Errorf("measure intervals hold %d calls but the measured window recorded %d", measuredCalls, got.Count)
	}
	var covered float64
	for i, iv := range out.Intervals {
		if iv.Phase == "measure" {
			prev := warmup.Seconds()
			if i > 0 {
				prev = out.Intervals[i-1].AtSec
			}
			covered += iv.AtSec - prev
		}
	}
	if covered < measured.Seconds()-0.06 {
		t.Errorf("the measure intervals cover %.3fs of the %.3fs measured window", covered, measured.Seconds())
	}
}

func TestNextFreePathNeverOverwrites(t *testing.T) {
	dir := t.TempDir()
	p := dir + "/load-20261224T092143Z.json"
	if got := NextFreePath(p); got != p {
		t.Fatalf("free path changed: %s", got)
	}
	if err := WriteJSON(p, 1); err != nil {
		t.Fatal(err)
	}
	second := NextFreePath(p)
	if second != dir+"/load-20261224T092143Z-2.json" {
		t.Fatalf("second = %s", second)
	}
	WriteJSON(second, 2)
	if third := NextFreePath(p); third != dir+"/load-20261224T092143Z-3.json" {
		t.Fatalf("third = %s", third)
	}
}

// Closed-loop results keep their shape: the additive open-loop fields are absent.
func TestClosedLoopResultHasNoOpenLoopFields(t *testing.T) {
	f := newFixture(t, 100, 10, 50, true)
	op, _ := Lookup("read")
	out, err := Run(op, f.env, f.rec, short(2))
	if err != nil {
		t.Fatal(err)
	}
	b, _ := json.Marshal(BuildResult(op, Meta{Op: "read", Opts: short(2)}, out))
	var m map[string]any
	json.Unmarshal(b, &m)
	if _, has := m["open_loop"]; has {
		t.Error("a closed-loop result has an open_loop section")
	}
	run := m["run"].(map[string]any)
	if _, has := run["mode"]; has {
		t.Error("a closed-loop result has run.mode")
	}
	if run["nproc"] == nil || run["gomaxprocs"] == nil || run["num_cpu"] == nil {
		t.Errorf("run: %v", run)
	}
	v := m["verdict"].(map[string]any)
	if _, has := v["rate_checks"]; has {
		t.Error("a closed-loop verdict has rate_checks")
	}
}
