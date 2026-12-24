package synth

import (
	"fmt"
	"reflect"
	"testing"
	"time"

	as "github.com/aerospike/aerospike-client-go/v8"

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
	if len(p) != prefsFieldCount {
		t.Errorf("%d top-level fields, want %d", len(p), prefsFieldCount)
	}
	if b := p["brand_affinity"].([]any); len(b) != brandAffinityCount {
		t.Errorf("%d brand affinities", len(b))
	}
	if w := p["category_weights"].(map[string]any); len(w) != categoryWeightCount {
		t.Errorf("%d category weights", len(w))
	}
	if r := p["recent_searches"].([]any); len(r) != recentSearchCount {
		t.Errorf("%d recent searches", len(r))
	}
}

// encodedSize is the size of the document as the Aerospike client packs it.
func encodedSize(t *testing.T, p model.Prefs) int {
	t.Helper()
	n, err := as.NewValue(map[string]any(p)).EstimateSize()
	if err != nil {
		t.Fatal(err)
	}
	return n
}

// wantEncodedSize is the packed size of EVERY generated preferences document. On the
// server a record holds about 65 more bytes of overhead (measured: 1,481.6 stored
// against 1,416.8 packed for the previous generator), and each view about 13 bytes,
// so a user with 20 views is predicted at about 2,507 bytes (the customer's 2.5 KB).
// If you change the generator, this number and docs/model.md change with it.
const wantEncodedSize = 2180

// Every document must encode to exactly the same size, otherwise overwriting a
// user's preferences (set_pref) would change the size of the record.
func TestEveryPrefsDocumentHasTheSameEncodedSize(t *testing.T) {
	for i := int64(0); i < 20000; i++ {
		if n := encodedSize(t, Prefs(i)); n != wantEncodedSize {
			t.Fatalf("user %d: encoded size %d, want %d", i, n, wantEncodedSize)
		}
	}
}

// set_pref writes documents of the same size and structure as the loaded ones.
func TestPoolDocumentsMatchTheLoadedOnes(t *testing.T) {
	pool := PrefsPool(32)
	if len(pool) != 32 {
		t.Fatalf("pool of %d", len(pool))
	}
	loaded := Prefs(0)
	distinct := map[string]bool{}
	for i, doc := range pool {
		if err := ValidatePrefsStructure(doc); err != nil {
			t.Fatalf("pool[%d]: %v", i, err)
		}
		if encodedSize(t, doc) != encodedSize(t, loaded) {
			t.Fatalf("pool[%d] encodes to %d bytes, a loaded document to %d", i, encodedSize(t, doc), encodedSize(t, loaded))
		}
		distinct[fmt.Sprint(doc["brand_affinity"])] = true
	}
	if len(distinct) < 30 {
		t.Errorf("the pool has only %d distinct documents", len(distinct))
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
