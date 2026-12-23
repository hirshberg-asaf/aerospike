package main

import (
	"strings"
	"testing"
	"time"

	"github.com/hirshberg-asaf/aerospike/internal/model"
	"github.com/hirshberg-asaf/aerospike/internal/store"
	"github.com/hirshberg-asaf/aerospike/internal/synth"
)

var vnow = time.UnixMilli(1_800_000_000_000)

func goodRaw(views ...store.RawView) *store.RawRecord {
	return &store.RawRecord{Prefs: synth.Prefs(1), Views: views}
}

func gotWith(ts ...time.Time) *model.UserRecord {
	g := &model.UserRecord{}
	for i, t := range ts {
		g.Views = append(g.Views, model.View{ItemID: int64(i), TS: t})
	}
	return g
}

func TestCheckUserHealthyRecord(t *testing.T) {
	recent := vnow.Add(-time.Hour)
	f := checkUser(goodRaw(store.RawView{ItemID: 1, TSMillis: recent.UnixMilli()}), gotWith(recent), vnow)
	if len(f.hard) != 0 || f.staleRaw != 0 {
		t.Fatalf("%+v", f)
	}
}

func TestCheckUserFlagsEachViolation(t *testing.T) {
	recent := vnow.Add(-time.Hour)
	old := vnow.Add(-model.MaxViewAge - time.Hour)
	var many []store.RawView
	for i := 0; i < 21; i++ {
		many = append(many, store.RawView{ItemID: int64(i), TSMillis: recent.UnixMilli()})
	}
	cases := []struct {
		name string
		raw  *store.RawRecord
		got  *model.UserRecord
		want string
	}{
		{"21 stored views", goodRaw(many...), gotWith(recent), "21 views stored"},
		{"prefs replaced", &store.RawRecord{Prefs: model.Prefs{"c": 3}}, gotWith(), "prefs:"},
		{"prefs missing", &store.RawRecord{}, gotWith(), "prefs:"},
		{"GetUser returns an old view", goodRaw(), gotWith(old), "older than 7 days"},
		{"GetUser out of order", goodRaw(), gotWith(vnow.Add(-2*time.Hour), vnow.Add(-time.Hour)), "not newest first"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := checkUser(tc.raw, tc.got, vnow)
			if !strings.Contains(strings.Join(f.hard, "|"), tc.want) {
				t.Fatalf("violations %v, want one containing %q", f.hard, tc.want)
			}
		})
	}
}

func TestCheckUserStaleStoredViewsAreInformationNotViolations(t *testing.T) {
	old := vnow.Add(-model.MaxViewAge - 3*time.Hour)
	f := checkUser(goodRaw(store.RawView{ItemID: 1, TSMillis: old.UnixMilli()}), gotWith(), vnow)
	if len(f.hard) != 0 || f.staleRaw != 1 || f.oldestStale < 7*24*time.Hour {
		t.Fatalf("%+v", f)
	}
}

func TestSampleIDs(t *testing.T) {
	a := sampleIDs(1_000_000, 500, 7)
	b := sampleIDs(1_000_000, 500, 7)
	if len(a) != 500 || len(a) != len(b) {
		t.Fatalf("len %d / %d", len(a), len(b))
	}
	seen := map[int64]bool{}
	for i, id := range a {
		if id < 0 || id >= 1_000_000 || seen[id] || a[i] != b[i] {
			t.Fatalf("bad sample at %d: %d", i, id)
		}
		seen[id] = true
	}
	if all := sampleIDs(10, 100, 1); len(all) != 10 || all[0] != 0 || all[9] != 9 {
		t.Errorf("n >= users must return every ID: %v", all)
	}
	if c := sampleIDs(1_000_000, 500, 8); c[0] == a[0] && c[1] == a[1] && c[2] == a[2] {
		t.Error("different seeds gave the same sample")
	}
}

func TestJSONSafeHandlesClientMapShapes(t *testing.T) {
	in := map[string]any{"a": map[any]any{"x": 1, 2: []any{map[any]any{"k": "v"}}}}
	out := jsonSafe(in).(map[string]any)
	inner := out["a"].(map[string]any)
	if inner["x"] != 1 || inner["2"] == nil {
		t.Fatalf("%v", out)
	}
}
