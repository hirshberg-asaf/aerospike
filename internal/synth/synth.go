// Package synth generates deterministic synthetic data from IDs. There is no
// global RNG state: every function derives its own generator from its inputs.
// The size of the generated preferences is a target, not a measured server
// value; it is calibrated against server stats after a load (see docs/model.md).
package synth

import (
	"fmt"
	"time"

	"github.com/hirshberg-asaf/aerospike/internal/model"
)

// rng is splitmix64: tiny, deterministic, and good enough for synthetic data.
type rng struct{ s uint64 }

func newRNG(kind, id int64) *rng {
	r := &rng{s: uint64(kind)*0x9E3779B97F4A7C15 ^ uint64(id)}
	r.next() // mix once so adjacent IDs diverge
	return r
}

func (r *rng) next() uint64 {
	r.s += 0x9E3779B97F4A7C15
	z := r.s
	z = (z ^ (z >> 30)) * 0xBF58476D1CE4E5B9
	z = (z ^ (z >> 27)) * 0x94D049BB133111EB
	return z ^ (z >> 31)
}

// intn returns a value in [0, n).
func (r *rng) intn(n int) int { return int(r.next() % uint64(n)) }

const (
	kindPrefs = 1
	kindTags  = 2
	kindViews = 3
)

var (
	prefLanguages = []string{"en", "de", "fr", "es", "it", "pt", "nl", "sv", "pl", "ja"}
	prefCurrency  = []string{"USD", "EUR", "GBP", "JPY", "CAD", "AUD"}
	prefChannels  = []string{"email", "push", "sms", "none"}
	prefLevels    = []string{"low", "medium", "high"}
	prefDevices   = []string{"mobile", "desktop", "tablet", "tv"}
)

// Prefs returns about 1.5 KB of preferences for a user: 12 categorical string
// preferences, a list of 20 brand affinities and 30 category weights.
func Prefs(userID int64) model.Prefs {
	r := newRNG(kindPrefs, userID)
	pick := func(list []string) string { return list[r.intn(len(list))] }
	p := model.Prefs{
		"language":          pick(prefLanguages),
		"currency":          pick(prefCurrency),
		"notify_channel":    pick(prefChannels),
		"price_sensitivity": pick(prefLevels),
		"brand_loyalty":     pick(prefLevels),
		"discovery":         pick(prefLevels),
		"device":            pick(prefDevices),
		"delivery_speed":    pick(prefLevels),
		"eco_preference":    pick(prefLevels),
		"gift_buyer":        pick([]string{"yes", "no", "sometimes"}),
		"size_profile":      pick([]string{"xs", "s", "m", "l", "xl", "xxl"}),
		"contact_window":    pick([]string{"morning", "afternoon", "evening", "any"}),
	}
	brands := make([]any, 20)
	for i := range brands {
		brands[i] = fmt.Sprintf("brand-%04d:affinity:%02d", r.intn(2000), r.intn(100))
	}
	p["brand_affinity"] = brands
	weights := make(map[string]any, 30)
	for len(weights) < 30 {
		weights[fmt.Sprintf("category:%03d:weight", r.intn(400))] = r.intn(100)
	}
	p["category_weights"] = weights
	return p
}

// ItemTags returns 10 short tags for an item, one from each small vocabulary.
func ItemTags(itemID int64) []string {
	r := newRNG(kindTags, itemID)
	return []string{
		fmt.Sprintf("cat:c%02d", r.intn(40)),
		fmt.Sprintf("sub:s%02d", r.intn(60)),
		fmt.Sprintf("brand:b%03d", r.intn(200)),
		fmt.Sprintf("price:p%d", r.intn(12)),
		fmt.Sprintf("color:%s", []string{"black", "white", "red", "blue", "green", "grey", "pink", "gold"}[r.intn(8)]),
		fmt.Sprintf("size:%s", []string{"xs", "s", "m", "l", "xl", "one"}[r.intn(6)]),
		fmt.Sprintf("material:m%02d", r.intn(15)),
		fmt.Sprintf("rating:r%d", 1+r.intn(5)),
		fmt.Sprintf("season:%s", []string{"spring", "summer", "autumn", "winter", "all"}[r.intn(5)]),
		fmt.Sprintf("ship:%s", []string{"std", "fast", "pickup"}[r.intn(3)]),
	}
}

// ViewSpec is one synthetic view: an item and when it was viewed.
type ViewSpec struct {
	ItemID int64
	TS     time.Time
}

// maxAgeMargin keeps generated timestamps safely inside the 7-day window so a
// view is never already expired when it is written.
const maxAgeMargin = time.Hour

// Views returns 5 to 20 distinct items for an active user, with timestamps
// spread uniformly over the last 7 days (minus a safety margin) before now.
// itemCount is the catalog size; the result is capped by it.
func Views(userID int64, now time.Time, itemCount int64) []ViewSpec {
	r := newRNG(kindViews, userID)
	n := 5 + r.intn(model.MaxViews-5+1)
	if int64(n) > itemCount {
		n = int(itemCount)
	}
	window := int64((model.MaxViewAge - maxAgeMargin) / time.Millisecond)
	seen := make(map[int64]struct{}, n)
	out := make([]ViewSpec, 0, n)
	for len(out) < n {
		item := int64(r.next() % uint64(itemCount))
		if _, dup := seen[item]; dup {
			continue
		}
		seen[item] = struct{}{}
		age := time.Duration(int64(r.next()%uint64(window))) * time.Millisecond
		out = append(out, ViewSpec{ItemID: item, TS: now.Add(-age)})
	}
	return out
}

// categoricalPrefKeys are the string-valued preferences Prefs generates.
var categoricalPrefKeys = []string{
	"language", "currency", "notify_channel", "price_sensitivity", "brand_loyalty", "discovery",
	"device", "delivery_speed", "eco_preference", "gift_buyer", "size_profile", "contact_window",
}

// ValidatePrefsStructure checks that p has the structure Prefs generates: 12
// non-empty string preferences, a brand_affinity list of 20 strings and a
// category_weights map of 30 entries, and nothing else. It accepts both the
// in-memory shapes and the shapes the Aerospike client returns (nested maps come
// back as map[any]any). `recsvc verify` uses it to prove that view writes and
// preference updates leave the preferences intact.
func ValidatePrefsStructure(p model.Prefs) error {
	if p == nil {
		return fmt.Errorf("prefs missing")
	}
	if len(p) != len(categoricalPrefKeys)+2 {
		return fmt.Errorf("prefs has %d top-level fields, want %d", len(p), len(categoricalPrefKeys)+2)
	}
	for _, k := range categoricalPrefKeys {
		if s, ok := p[k].(string); !ok || s == "" {
			return fmt.Errorf("pref %q is missing or not a non-empty string", k)
		}
	}
	brands, ok := p["brand_affinity"].([]any)
	if !ok || len(brands) != 20 {
		return fmt.Errorf("brand_affinity is missing or not a list of 20")
	}
	for _, b := range brands {
		if _, ok := b.(string); !ok {
			return fmt.Errorf("brand_affinity has a non-string element")
		}
	}
	switch w := p["category_weights"].(type) {
	case map[string]any:
		if len(w) != 30 {
			return fmt.Errorf("category_weights has %d entries, want 30", len(w))
		}
	case map[any]any:
		if len(w) != 30 {
			return fmt.Errorf("category_weights has %d entries, want 30", len(w))
		}
	default:
		return fmt.Errorf("category_weights is missing or not a map")
	}
	return nil
}
