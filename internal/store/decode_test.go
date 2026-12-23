package store

import (
	"testing"
	"time"

	as "github.com/aerospike/aerospike-client-go/v8"

	"github.com/hirshberg-asaf/aerospike/internal/model"
)

var now = time.UnixMilli(1_800_000_000_000)

func TestDecodeViewMapShapes(t *testing.T) {
	cases := []struct {
		name string
		in   any
		want int
	}{
		{"MapPair list (ordered map, observed on cluster)", []as.MapPair{{Key: 1, Value: 100}, {Key: int64(2), Value: int64(200)}}, 2},
		{"empty list (emptied map, observed on cluster)", []as.MapPair{}, 0},
		{"missing bin", nil, 0},
		{"plain map", map[any]any{1: 10, 2: 20, 3: 30}, 3},
		{"non-integer entries skipped", []as.MapPair{{Key: "x", Value: 1}, {Key: 1, Value: "y"}, {Key: 5, Value: 6}}, 1},
		{"unknown type", "oops", 0},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := DecodeViewMap(tc.in); len(got) != tc.want {
				t.Fatalf("got %d entries, want %d: %+v", len(got), tc.want, got)
			}
		})
	}
	got := DecodeViewMap([]as.MapPair{{Key: 7, Value: 123}})
	if got[0].ItemID != 7 || got[0].TSMillis != 123 {
		t.Errorf("decoded %+v", got[0])
	}
}

func TestSelectViewsSevenDayBoundary(t *testing.T) {
	cutoff := now.Add(-model.MaxViewAge).UnixMilli()
	raw := []RawView{
		{ItemID: 1, TSMillis: cutoff - 1}, // 1 ms too old: dropped
		{ItemID: 2, TSMillis: cutoff},     // exactly 7 days: kept
		{ItemID: 3, TSMillis: cutoff + 1},
	}
	got := SelectViews(raw, now)
	if len(got) != 2 || got[0].ItemID != 3 || got[1].ItemID != 2 {
		t.Fatalf("got %+v, want items [3 2]", got)
	}
}

func TestSelectViewsSortsNewestFirstTiesByItemID(t *testing.T) {
	ts := now.UnixMilli() - 1000
	raw := []RawView{
		{ItemID: 30, TSMillis: ts}, {ItemID: 10, TSMillis: ts}, {ItemID: 20, TSMillis: ts + 500}, {ItemID: 5, TSMillis: ts},
	}
	got := SelectViews(raw, now)
	want := []int64{20, 5, 10, 30}
	for i, w := range want {
		if got[i].ItemID != w {
			t.Fatalf("order = %+v, want item order %v", got, want)
		}
	}
	if !got[0].TS.Equal(time.UnixMilli(ts + 500)) {
		t.Errorf("timestamp not converted: %v", got[0].TS)
	}
}

func TestSelectViewsKeepsNewestTwenty(t *testing.T) {
	var raw []RawView
	for i := 0; i < 25; i++ {
		raw = append(raw, RawView{ItemID: int64(i), TSMillis: now.UnixMilli() - int64(25-i)*1000})
	}
	got := SelectViews(raw, now)
	if len(got) != model.MaxViews {
		t.Fatalf("len = %d, want %d", len(got), model.MaxViews)
	}
	if got[0].ItemID != 24 || got[19].ItemID != 5 {
		t.Errorf("kept %d..%d, want the newest items 24..5", got[0].ItemID, got[19].ItemID)
	}
}

func TestSelectViewsEmpty(t *testing.T) {
	if got := SelectViews(nil, now); len(got) != 0 {
		t.Fatalf("got %+v", got)
	}
}

func TestDecodePrefs(t *testing.T) {
	if got := DecodePrefs(map[any]any{"a": 1, 7: "skipped"}); len(got) != 1 || got["a"] != 1 {
		t.Errorf("map[any]any: %+v", got)
	}
	if got := DecodePrefs(map[string]any{"b": 2}); got["b"] != 2 {
		t.Errorf("map[string]any: %+v", got)
	}
	if DecodePrefs(nil) != nil {
		t.Error("nil input must give nil prefs")
	}
}

func TestDecodeTags(t *testing.T) {
	if got := DecodeTags([]any{"a", 3, "b"}); len(got) != 2 || got[0] != "a" || got[1] != "b" {
		t.Errorf("[]any: %v", got)
	}
	if got := DecodeTags([]string{"x"}); len(got) != 1 {
		t.Errorf("[]string: %v", got)
	}
	if got := DecodeTags(nil); got == nil || len(got) != 0 {
		t.Errorf("nil must give an empty non-nil slice, got %#v", got)
	}
}
