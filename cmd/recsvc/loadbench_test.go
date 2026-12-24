package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/hirshberg-asaf/aerospike/internal/bench"
	"github.com/hirshberg-asaf/aerospike/internal/loader"
	"github.com/hirshberg-asaf/aerospike/internal/store"
)

func TestParseLoadFlags(t *testing.T) {
	f, err := parseLoadFlags([]string{"--users", "10000", "--items", "2000"})
	if err != nil || f.users != 10000 || f.items != 2000 || f.activeFraction != 0.1 || f.workers != 64 || f.truncate || f.yes {
		t.Fatalf("%+v, %v", f, err)
	}
	if f, err := parseLoadFlags([]string{"--users", "1", "--items", "1", "--truncate", "--yes"}); err != nil || !f.truncate || !f.yes {
		t.Fatalf("%+v, %v", f, err)
	}
	bad := map[string][]string{
		"no flags":             {},
		"no items":             {"--users", "5"},
		"fraction too big":     {"--users", "5", "--items", "5", "--active-fraction", "1.5"},
		"zero workers":         {"--users", "5", "--items", "5", "--workers", "0"},
		"yes without truncate": {"--users", "5", "--items", "5", "--yes"},
		"unknown flag":         {"--users", "5", "--items", "5", "--nope"},
	}
	for name, args := range bad {
		if _, err := parseLoadFlags(args); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

func TestExplainCount(t *testing.T) {
	if s := explainCount(1000, 1000, 2); !strings.Contains(s, "unique records") {
		t.Error(s)
	}
	if s := explainCount(2000, 1000, 2); !strings.Contains(s, "every stored copy") {
		t.Error(s)
	}
	if s := explainCount(1500, 1000, 2); !strings.Contains(s, "DOES NOT MATCH") || !strings.Contains(s, "2000") {
		t.Error(s)
	}
}

func TestParseBenchFlags(t *testing.T) {
	f, err := parseBenchFlags([]string{"--op", "read", "--users", "10000"})
	if err != nil || f.op != "read" || f.active != 1000 || f.concurrency != 16 || f.duration != 30*time.Second || f.warmup != 5*time.Second || !f.tags || f.seed != 1 {
		t.Fatalf("%+v, %v", f, err)
	}
	if f, err := parseBenchFlags([]string{"--op", "read", "--users", "100", "--tags=false", "--active-users", "7"}); err != nil || f.tags || f.active != 7 {
		t.Fatalf("%+v, %v", f, err)
	}
	bad := map[string][]string{
		"no op":              {"--users", "5"},
		"unknown op":         {"--op", "delete_everything", "--users", "5"},
		"no users":           {"--op", "read"},
		"active above users": {"--op", "read", "--users", "5", "--active-users", "6"},
		"zero concurrency":   {"--op", "read", "--users", "5", "--concurrency", "0"},
		"negative items":     {"--op", "read", "--users", "5", "--items", "-1"},
	}
	for name, args := range bad {
		if _, err := parseBenchFlags(args); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

// The whole bench path (flags, decorators, runner, result, file) on the fake.
func TestExecuteBenchEndToEndOnTheFake(t *testing.T) {
	m := store.NewMemory(store.SystemClock{})
	if _, err := loader.Run(loader.Options{Users: 500, Items: 200, ActiveFraction: 0.1, Workers: 4}, m); err != nil {
		t.Fatal(err)
	}
	for _, op := range []string{"read", "add_view", "set_pref"} {
		f, err := parseBenchFlags([]string{"--op", op, "--users", "500", "--items", "200", "--concurrency", "4", "--duration", "150ms", "--warmup", "50ms"})
		if err != nil {
			t.Fatal(err)
		}
		res, _, err := executeBench(f, benchDeps{users: m, tags: m, policies: map[string]any{"commit_level": "COMMIT_ALL"}, configInfo: "seeds=2-hosts-configured", durableDelete: true})
		if err != nil {
			t.Fatalf("%s: %v", op, err)
		}
		if !res.Verdict.Passed || res.Throughput.OK == 0 || res.Dataset.ActiveUsers != 50 {
			t.Fatalf("%s: %+v", op, res)
		}
		path := filepath.Join(t.TempDir(), op+".json")
		if err := bench.WriteJSON(path, res); err != nil {
			t.Fatal(err)
		}
		raw, _ := os.ReadFile(path)
		var back map[string]any
		if err := json.Unmarshal(raw, &back); err != nil || back["verdict"].(map[string]any)["passed"] != true {
			t.Fatalf("%s: written file: %v %s", op, err, raw)
		}
		notes, _ := json.Marshal(res.Notes)
		if !strings.Contains(string(notes), "coordinated omission") {
			t.Errorf("%s: the closed-loop caveat is missing from the notes", op)
		}
	}
}

func TestExecuteBenchDiagnosticNoteWhenDurableDeleteIsOff(t *testing.T) {
	m := store.NewMemory(store.SystemClock{})
	loader.Run(loader.Options{Users: 50, Items: 20, ActiveFraction: 0.2, Workers: 2}, m)
	f, _ := parseBenchFlags([]string{"--op", "set_pref", "--users", "50", "--concurrency", "2", "--duration", "100ms", "--warmup", "0s"})
	res, _, err := executeBench(f, benchDeps{users: m, tags: m, durableDelete: false})
	if err != nil {
		t.Fatal(err)
	}
	b, _ := json.Marshal(res.Notes)
	if !strings.Contains(string(b), "AS_DURABLE_DELETE=false") {
		t.Errorf("notes: %s", b)
	}
}

func TestBytesPerRecord(t *testing.T) {
	b, ok := bytesPerRecord(map[string]string{"objects": "10000", "data_used_bytes": "22447000"})
	if !ok || b != 2244.7 {
		t.Fatalf("%v %v", b, ok)
	}
	for _, m := range []map[string]string{{}, {"objects": "0", "data_used_bytes": "5"}, {"objects": "5"}, {"objects": "x", "data_used_bytes": "5"}} {
		if _, ok := bytesPerRecord(m); ok {
			t.Errorf("%v accepted", m)
		}
	}
	if line := nodeStatLine(map[string]string{"objects": "2", "tombstones": "0", "data_used_bytes": "10"}); !strings.Contains(line, "bytes/record=5.0") {
		t.Error(line)
	}
	if line := nodeStatLine(map[string]string{"objects": "2"}); !strings.Contains(line, "data_used_bytes=n/a") || strings.Contains(line, "bytes/record") {
		t.Error(line)
	}
}

func TestParseOpenLoopFlags(t *testing.T) {
	// mixed: the customer's peak by default
	f, err := parseBenchFlags([]string{"--op", "mixed", "--users", "1000000", "--active-users", "100000", "--items", "200000"})
	if err != nil || !f.openLoop || f.rates["read"] != 10000 || f.rates["add_view"] != 15000 || f.rates["set_pref"] != 1000 || !f.tags {
		t.Fatalf("%+v, %v", f, err)
	}
	// 1.5 x the peak
	f, err = parseBenchFlags([]string{"--op", "mixed", "--users", "1000", "--scale", "1.5"})
	if err != nil || f.rates["read"] != 15000 || f.rates["add_view"] != 22500 || f.rates["set_pref"] != 1500 {
		t.Fatalf("scale: %+v, %v", f, err)
	}
	// explicit rates (and scale on top of them)
	f, err = parseBenchFlags([]string{"--op", "mixed", "--users", "1000", "--read-rate", "4000", "--add-view-rate", "6000", "--set-pref-rate", "200", "--scale", "2"})
	if err != nil || f.rates["read"] != 8000 || f.rates["add_view"] != 12000 || f.rates["set_pref"] != 400 {
		t.Fatalf("explicit: %+v, %v", f, err)
	}
	// a single operation at a fixed rate
	f, err = parseBenchFlags([]string{"--op", "read", "--users", "1000", "--rate", "5000", "--tags=false"})
	if err != nil || !f.openLoop || f.rates["read"] != 5000 || f.tags {
		t.Fatalf("single: %+v, %v", f, err)
	}
	// closed loop is untouched
	if f, err := parseBenchFlags([]string{"--op", "read", "--users", "1000"}); err != nil || f.openLoop || f.concurrency != 16 {
		t.Fatalf("closed loop: %+v, %v", f, err)
	}
	bad := map[string][]string{
		"rate with mixed":                {"--op", "mixed", "--users", "10", "--rate", "5"},
		"concurrency with mixed":         {"--op", "mixed", "--users", "10", "--concurrency", "8"},
		"concurrency with rate":          {"--op", "read", "--users", "10", "--rate", "5", "--concurrency", "8"},
		"mixed without tags":             {"--op", "mixed", "--users", "10", "--tags=false"},
		"stream rate on a plain op":      {"--op", "read", "--users", "10", "--read-rate", "5"},
		"stream rate on a plain open op": {"--op", "read", "--users", "10", "--rate", "5", "--add-view-rate", "5"},
		"scale on a closed loop":         {"--op", "read", "--users", "10", "--scale", "2"},
		"max-inflight on a closed loop":  {"--op", "read", "--users", "10", "--max-inflight", "5"},
		"late-after on a closed loop":    {"--op", "read", "--users", "10", "--late-after", "2ms"},
		"zero scale":                     {"--op", "mixed", "--users", "10", "--scale", "0"},
		"zero stream rate":               {"--op", "mixed", "--users", "10", "--set-pref-rate", "0"},
		"negative rate":                  {"--op", "read", "--users", "10", "--rate", "-3"},
	}
	for name, args := range bad {
		if _, err := parseBenchFlags(args); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

func openFixture(t *testing.T) *store.Memory {
	t.Helper()
	m := store.NewMemory(store.SystemClock{})
	if _, err := loader.Run(loader.Options{Users: 500, Items: 200, ActiveFraction: 0.2, Workers: 4}, m); err != nil {
		t.Fatal(err)
	}
	return m
}

// The whole open-loop path on the fake: three streams at low rates, all reached.
func TestExecuteMixedOpenLoopOnTheFake(t *testing.T) {
	m := openFixture(t)
	f, err := parseBenchFlags([]string{"--op", "mixed", "--users", "500", "--items", "200",
		"--read-rate", "400", "--add-view-rate", "600", "--set-pref-rate", "100",
		"--duration", "500ms", "--warmup", "100ms", "--max-inflight", "64"})
	if err != nil {
		t.Fatal(err)
	}
	res, out, err := executeBench(f, benchDeps{users: m, tags: m, policies: map[string]any{"commit_level": "COMMIT_ALL"}, configInfo: "seeds=2-hosts-configured", durableDelete: true, connQueue: 256})
	if err != nil || out != nil {
		t.Fatalf("err=%v out=%v", err, out)
	}
	if !res.Verdict.Passed || res.OpenLoop == nil || len(res.OpenLoop.Streams) != 3 || res.Run.Mode != "open_loop" || res.Run.Concurrency != 0 {
		t.Fatalf("%+v", res.Verdict)
	}
	want := map[string]float64{"read": 400, "add_view": 600, "set_pref": 100}
	for _, s := range res.OpenLoop.Streams {
		if s.TargetPerSec != want[s.Name] || s.FractionTarget < 0.95 || s.Dropped != 0 || s.OK == 0 || s.FromScheduledStart.Count != s.Calls {
			t.Errorf("%s: %+v", s.Name, s)
		}
	}
	if res.Throughput.PrimaryMetric != "mixed" || res.Throughput.OKPerSec < 1000 {
		t.Errorf("throughput: %+v", res.Throughput)
	}
	names := map[string]bool{}
	for _, l := range res.Latency {
		names[l.Name] = true
	}
	for _, n := range []string{"profile_total", "user_get", "tags_batch", "add_view", "set_pref"} {
		if !names[n] {
			t.Errorf("the decorators' step %s is missing from latency_us", n)
		}
	}
	notes, _ := json.Marshal(res.Notes)
	if !strings.Contains(string(notes), "SCHEDULED start") || !strings.Contains(string(notes), "no coordinated omission") {
		t.Errorf("notes: %s", notes)
	}
	raw, _ := json.Marshal(res)
	if regexp.MustCompile(`\d+\.\d+\.\d+\.\d+|[A-Za-z0-9-]+:\d{4,5}`).Match(raw) {
		t.Error("address-like text in the open-loop result")
	}
	text := formatOpenSummary(res)
	for _, w := range []string{"stream", "achieved/s", "read", "add_view", "set_pref", "SCHEDULED start", "dropped slots 0"} {
		if !strings.Contains(text, w) {
			t.Errorf("summary lacks %q:\n%s", w, text)
		}
	}
	if line := formatHostLine(res); !strings.Contains(line, "nproc=") || !strings.Contains(line, "GOMAXPROCS=") {
		t.Errorf("host line: %s", line)
	}
}

// An impossible rate: slots are dropped, the run fails and the reason says which stream.
func TestExecuteMixedFailsClearlyBelowNinetyFivePercent(t *testing.T) {
	m := openFixture(t)
	f, err := parseBenchFlags([]string{"--op", "mixed", "--users", "500", "--items", "200",
		"--read-rate", "50", "--add-view-rate", "3000000", "--set-pref-rate", "50",
		"--duration", "300ms", "--warmup", "0s", "--max-inflight", "4"})
	if err != nil {
		t.Fatal(err)
	}
	res, _, err := executeBench(f, benchDeps{users: m, tags: m, durableDelete: true, connQueue: 256})
	if err != nil {
		t.Fatal(err)
	}
	if res.Verdict.Passed || res.OpenLoop.DroppedTotal == 0 {
		t.Fatalf("a 3,000,000/s stream on a 4-request cap must fail: %+v dropped=%d", res.Verdict, res.OpenLoop.DroppedTotal)
	}
	for _, w := range []string{"stream add_view", "target", "below the 95% required", "dropped"} {
		if !strings.Contains(res.Verdict.Reason, w) {
			t.Errorf("reason lacks %q: %s", w, res.Verdict.Reason)
		}
	}
	if !res.OpenLoop.Saturated || res.OpenLoop.SaturationWarning() == "" {
		t.Errorf("dropped slots must mark the run saturated: %+v", res.OpenLoop)
	}
	failed := map[string]bool{}
	for _, c := range res.Verdict.RateChecks {
		failed[c.Stream] = !c.Passed
	}
	if !failed["add_view"] {
		t.Errorf("rate checks: %+v", res.Verdict.RateChecks)
	}
}

func TestExecuteSingleOpAtAFixedRate(t *testing.T) {
	m := openFixture(t)
	f, _ := parseBenchFlags([]string{"--op", "set_pref", "--users", "500", "--rate", "500", "--duration", "400ms", "--warmup", "0s", "--max-inflight", "32"})
	res, _, err := executeBench(f, benchDeps{users: m, tags: m, durableDelete: true})
	if err != nil || !res.Verdict.Passed || len(res.OpenLoop.Streams) != 1 || res.OpenLoop.Streams[0].Name != "set_pref" {
		t.Fatalf("%v %+v", err, res)
	}
}

func TestSortedKeys(t *testing.T) {
	got := strings.Join(sortedKeys(map[string]float64{"zeta": 1, "set_pref": 1, "read": 1, "alpha": 1, "add_view": 1}), ",")
	if got != "read,add_view,set_pref,alpha,zeta" {
		t.Fatal(got)
	}
}

func TestParseCreateAndDeleteFlags(t *testing.T) {
	// off by default: the mixed run is exactly what it was
	f, err := parseBenchFlags([]string{"--op", "mixed", "--users", "1000"})
	if err != nil || len(f.rates) != 3 || f.rates["create_user"] != 0 || f.rates["delete_user"] != 0 {
		t.Fatalf("defaults: %+v, %v", f.rates, err)
	}
	f, err = parseBenchFlags([]string{"--op", "mixed", "--users", "1000", "--create-rate", "50", "--delete-rate", "50"})
	if err != nil || len(f.rates) != 5 || f.rates["create_user"] != 50 || f.rates["delete_user"] != 50 || f.rates["read"] != 10000 {
		t.Fatalf("with create and delete: %+v, %v", f.rates, err)
	}
	f, err = parseBenchFlags([]string{"--op", "mixed", "--users", "1000", "--create-rate", "50", "--delete-rate", "50", "--scale", "1.5"})
	if err != nil || f.rates["create_user"] != 75 || f.rates["delete_user"] != 75 || f.rates["read"] != 15000 {
		t.Fatalf("scaled: %+v, %v", f.rates, err)
	}
	if f, err = parseBenchFlags([]string{"--op", "mixed", "--users", "1000", "--create-rate", "0"}); err != nil || len(f.rates) != 3 {
		t.Fatalf("an explicit zero leaves the stream out: %+v, %v", f.rates, err)
	}
	// the new ops closed loop and at a fixed rate
	if f, err = parseBenchFlags([]string{"--op", "create_user", "--users", "1000", "--pool-users", "300000"}); err != nil || f.openLoop || f.poolUsers != 300000 {
		t.Fatalf("closed loop create_user: %+v, %v", f, err)
	}
	if f, err = parseBenchFlags([]string{"--op", "delete_user", "--users", "1000", "--rate", "50"}); err != nil || !f.openLoop || f.rates["delete_user"] != 50 {
		t.Fatalf("open loop delete_user: %+v, %v", f, err)
	}
	bad := map[string][]string{
		"create-rate on a plain op":   {"--op", "read", "--users", "10", "--create-rate", "5"},
		"delete-rate on a rate run":   {"--op", "read", "--users", "10", "--rate", "5", "--delete-rate", "5"},
		"negative create rate":        {"--op", "mixed", "--users", "10", "--create-rate", "-1"},
		"pool-users on read":          {"--op", "read", "--users", "10", "--pool-users", "5"},
		"pool-users on a plain mixed": {"--op", "mixed", "--users", "10", "--pool-users", "5"},
		"negative pool":               {"--op", "create_user", "--users", "10", "--pool-users", "-5"},
		"pool above the limit":        {"--op", "create_user", "--users", "10", "--pool-users", "6000000"},
		"scale without open loop":     {"--op", "create_user", "--users", "10", "--scale", "2"},
	}
	for name, args := range bad {
		if _, err := parseBenchFlags(args); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	if f, err = parseBenchFlags([]string{"--op", "mixed", "--users", "10", "--delete-rate", "5", "--pool-users", "9000"}); err != nil || f.poolUsers != 9000 {
		t.Errorf("pool-users with a delete stream: %+v, %v", f, err)
	}
}

func TestSortedKeysIncludesTheNewStreams(t *testing.T) {
	got := strings.Join(sortedKeys(map[string]float64{"delete_user": 1, "set_pref": 1, "create_user": 1, "read": 1, "add_view": 1}), ",")
	if got != "read,add_view,set_pref,create_user,delete_user" {
		t.Fatal(got)
	}
}

func TestExecuteCreateUserClosedLoopCleansUp(t *testing.T) {
	m := openFixture(t)
	f, err := parseBenchFlags([]string{"--op", "create_user", "--users", "500", "--concurrency", "4", "--duration", "2s", "--warmup", "0s", "--pool-users", "300"})
	if err != nil {
		t.Fatal(err)
	}
	res, _, err := executeBench(f, benchDeps{users: m, tags: m, durableDelete: true, connQueue: 256})
	if err != nil {
		t.Fatal(err)
	}
	if !res.Verdict.Passed || res.Throughput.OK != 300 || res.Run.EndedEarly == "" {
		t.Fatalf("%+v ended early %q", res.Verdict, res.Run.EndedEarly)
	}
	if m.UserCount() != 500 {
		t.Fatalf("%d users left: the created users were not cleaned up (want the 500 loaded ones)", m.UserCount())
	}
	joined := strings.Join(res.Notes, "|")
	if !strings.Contains(joined, "create_user: 300 users were created") || !strings.Contains(joined, "deleted again afterwards") || !strings.Contains(joined, "ended early") {
		t.Errorf("notes: %s", joined)
	}
}

func TestExecuteDeleteUserClosedLoopSetsUpAndCleansUp(t *testing.T) {
	m := openFixture(t)
	f, _ := parseBenchFlags([]string{"--op", "delete_user", "--users", "500", "--concurrency", "4", "--duration", "2s", "--warmup", "0s", "--pool-users", "400"})
	res, _, err := executeBench(f, benchDeps{users: m, tags: m, durableDelete: true, connQueue: 256})
	if err != nil {
		t.Fatal(err)
	}
	if !res.Verdict.Passed || res.Throughput.OK != 400 || res.Run.EndedEarly == "" {
		t.Fatalf("%+v ended early %q, ok %d", res.Verdict, res.Run.EndedEarly, res.Throughput.OK)
	}
	if m.UserCount() != 500 {
		t.Fatalf("%d users: the loaded users must be untouched and the pool gone", m.UserCount())
	}
	joined := strings.Join(res.Notes, "|")
	if !strings.Contains(joined, "400 users were created beforehand") || !strings.Contains(joined, "outside the measured window") || !strings.Contains(joined, "durable_delete=true") {
		t.Errorf("notes: %s", joined)
	}
}

// The cleanup also runs when the run itself fails after the setup.
func TestSetupIsCleanedUpWhenTheRunFails(t *testing.T) {
	m := openFixture(t)
	// 5 users in the pool, a 300 ms warmup: the pool is used up during the warmup, an error
	f, _ := parseBenchFlags([]string{"--op", "delete_user", "--users", "500", "--concurrency", "4", "--duration", "1s", "--warmup", "300ms", "--pool-users", "5"})
	if _, _, err := executeBench(f, benchDeps{users: m, tags: m, durableDelete: true, connQueue: 256}); err == nil {
		t.Fatal("expected the warmup error")
	}
	if m.UserCount() != 500 {
		t.Fatalf("%d users left after a failed run, want the 500 loaded ones", m.UserCount())
	}
}

func TestExecuteMixedWithCreateAndDeleteStreams(t *testing.T) {
	m := openFixture(t)
	f, err := parseBenchFlags([]string{"--op", "mixed", "--users", "500", "--items", "200",
		"--read-rate", "300", "--add-view-rate", "400", "--set-pref-rate", "60", "--create-rate", "80", "--delete-rate", "80",
		"--duration", "500ms", "--warmup", "100ms", "--max-inflight", "64"})
	if err != nil {
		t.Fatal(err)
	}
	res, _, err := executeBench(f, benchDeps{users: m, tags: m, durableDelete: true, connQueue: 256})
	if err != nil {
		t.Fatal(err)
	}
	if !res.Verdict.Passed || len(res.OpenLoop.Streams) != 5 {
		t.Fatalf("%+v streams=%d", res.Verdict, len(res.OpenLoop.Streams))
	}
	want := map[string]float64{"read": 300, "add_view": 400, "set_pref": 60, "create_user": 80, "delete_user": 80}
	for _, s := range res.OpenLoop.Streams {
		if s.TargetPerSec != want[s.Name] || s.FractionTarget < 0.95 || s.Dropped != 0 || s.OK == 0 {
			t.Errorf("%s: %+v", s.Name, s)
		}
	}
	if m.UserCount() != 500 {
		t.Fatalf("%d users left: created users and the unused pool must be cleaned up", m.UserCount())
	}
	joined := strings.Join(res.Notes, "|")
	if !strings.Contains(joined, "create_user:") || !strings.Contains(joined, "delete_user:") {
		t.Errorf("notes: %s", joined)
	}
	text := formatOpenSummary(res)
	if !strings.Contains(text, "create_user") || !strings.Contains(text, "delete_user") {
		t.Errorf("summary:\n%s", text)
	}
	// the three original streams are unchanged: the active users are still intact
	for id := int64(0); id < 100; id++ {
		rec, err := m.GetUser(id)
		if err != nil || len(rec.Views) > 20 {
			t.Fatalf("user %d: %v", id, err)
		}
	}
}

func TestBytesPerRecordNetOfTombstones(t *testing.T) {
	// the figures observed on the cluster after the create and delete runs
	m := map[string]string{"objects": "1000000", "tombstones": "637458", "data_used_bytes": "2299485680"}
	net, tomb, ok := bytesPerRecordNet(m)
	if !ok || tomb != 637458 || net < 2268.88 || net > 2268.90 {
		t.Fatalf("net %.3f tombstones %d ok %t", net, tomb, ok)
	}
	line := nodeStatLine(m)
	if !strings.Contains(line, "bytes/record=2299.5") || !strings.Contains(line, "(2268.9 without the 637458 tombstones at 48 bytes each)") {
		t.Errorf("line: %s", line)
	}
	// nothing to take out: the line is as before
	if line := nodeStatLine(map[string]string{"objects": "2", "tombstones": "0", "data_used_bytes": "10"}); strings.Contains(line, "without") || !strings.Contains(line, "bytes/record=5.0") {
		t.Errorf("no tombstones: %s", line)
	}
	for _, bad := range []map[string]string{{}, {"objects": "5", "data_used_bytes": "10"}, {"objects": "5", "tombstones": "9", "data_used_bytes": "10"}, {"objects": "0", "tombstones": "1", "data_used_bytes": "100"}} {
		if _, _, ok := bytesPerRecordNet(bad); ok {
			t.Errorf("%v accepted", bad)
		}
	}
}
