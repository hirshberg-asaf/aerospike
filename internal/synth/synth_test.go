package synth

import (
	"encoding/json"
	"reflect"
	"testing"
	"time"

	"github.com/hirshberg-asaf/aerospike/internal/model"
)

func TestDeterministic(t *testing.T) {
	now := time.UnixMilli(1_800_000_000_000)
	if !reflect.DeepEqual(Prefs(42), Prefs(42)) || !reflect.DeepEqual(ItemTags(7), ItemTags(7)) ||
		!reflect.DeepEqual(Views(42, now, 1000), Views(42, now, 1000)) {
		t.Fatal("output is not deterministic")
	}
	if reflect.DeepEqual(Prefs(1), Prefs(2)) || reflect.DeepEqual(ItemTags(1), ItemTags(2)) {
		t.Error("different IDs gave identical data")
	}
}

func TestPrefsShape(t *testing.T) {
	p := Prefs(9)
	if len(p) != 14 { // 12 categorical + brand_affinity + category_weights
		t.Errorf("%d top-level fields", len(p))
	}
	if b := p["brand_affinity"].([]any); len(b) != 20 {
		t.Errorf("%d brand affinities", len(b))
	}
	if w := p["category_weights"].(map[string]any); len(w) != 30 {
		t.Errorf("%d category weights", len(w))
	}
}

// The bounds are around the JSON length measured on the development machine
// (about 1.5 KB). They guard the generator, not the server storage size.
func TestPrefsJSONSizeRoughlyOneAndAHalfKB(t *testing.T) {
	total := 0
	for i := int64(0); i < 200; i++ {
		b, _ := json.Marshal(Prefs(i))
		total += len(b)
	}
	if avg := total / 200; avg < 1300 || avg > 1800 {
		t.Errorf("average prefs JSON length %d bytes outside 1300..1800", avg)
	}
}

func TestItemTags(t *testing.T) {
	if got := ItemTags(3); len(got) != 10 {
		t.Fatalf("%d tags", len(got))
	}
}

func TestViews(t *testing.T) {
	now := time.UnixMilli(1_800_000_000_000)
	for u := int64(0); u < 500; u++ {
		v := Views(u, now, 2_000_000)
		if len(v) < 5 || len(v) > model.MaxViews {
			t.Fatalf("user %d: %d views", u, len(v))
		}
		seen := map[int64]bool{}
		for _, x := range v {
			if seen[x.ItemID] || x.ItemID < 0 || x.ItemID >= 2_000_000 {
				t.Fatalf("user %d: bad or duplicate item %d", u, x.ItemID)
			}
			seen[x.ItemID] = true
			if age := now.Sub(x.TS); age < 0 || age >= model.MaxViewAge {
				t.Fatalf("user %d: timestamp age %v outside the last 7 days", u, age)
			}
		}
	}
}

func TestViewsCappedByCatalogSize(t *testing.T) {
	if v := Views(1, time.Now(), 3); len(v) != 3 {
		t.Fatalf("got %d views for a 3-item catalog", len(v))
	}
}

func TestValidatePrefsStructure(t *testing.T) {
	good := Prefs(5)
	if err := ValidatePrefsStructure(good); err != nil {
		t.Fatalf("generated prefs rejected: %v", err)
	}
	// the shape the Aerospike client returns for nested maps
	rt := model.Prefs{}
	for k, v := range good {
		if m, ok := v.(map[string]any); ok {
			mm := map[any]any{}
			for kk, vv := range m {
				mm[kk] = vv
			}
			rt[k] = mm
		} else {
			rt[k] = v
		}
	}
	if err := ValidatePrefsStructure(rt); err != nil {
		t.Errorf("round-tripped shape rejected: %v", err)
	}
	bad := map[string]model.Prefs{
		"nil":             nil,
		"replaced by c=3": {"c": 3},
		"extra field":     func() model.Prefs { p := Prefs(5); p["x"] = 1; return p }(),
		"missing pref":    func() model.Prefs { p := Prefs(5); delete(p, "language"); return p }(),
		"empty pref":      func() model.Prefs { p := Prefs(5); p["language"] = ""; return p }(),
		"short brands":    func() model.Prefs { p := Prefs(5); p["brand_affinity"] = []any{"a"}; return p }(),
		"short weights":   func() model.Prefs { p := Prefs(5); p["category_weights"] = map[string]any{"a": 1}; return p }(),
	}
	for name, p := range bad {
		if err := ValidatePrefsStructure(p); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}
