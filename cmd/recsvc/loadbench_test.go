package main

import (
	"encoding/json"
	"os"
	"path/filepath"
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
