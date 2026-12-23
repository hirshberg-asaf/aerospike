package store

import (
	"sort"
	"time"

	as "github.com/aerospike/aerospike-client-go/v8"

	"github.com/hirshberg-asaf/aerospike/internal/model"
)

// Pure functions: no client, no clock, so they can be unit tested directly.

// RawView is one decoded entry of the views map: item ID -> unix milliseconds.
type RawView struct {
	ItemID   int64
	TSMillis int64
}

// DecodeViewMap decodes the value of the views bin. Observed on the cluster: an
// ordered map comes back as []aerospike.MapPair, and an emptied map as an empty
// list (not a missing bin). A missing bin (nil) and a plain map[any]any are also
// accepted. Entries whose key or value is not an integer are skipped.
func DecodeViewMap(raw any) []RawView {
	var out []RawView
	add := func(k, v any) {
		id, ok1 := toInt64(k)
		ts, ok2 := toInt64(v)
		if ok1 && ok2 {
			out = append(out, RawView{ItemID: id, TSMillis: ts})
		}
	}
	switch m := raw.(type) {
	case []as.MapPair:
		for _, p := range m {
			add(p.Key, p.Value)
		}
	case map[any]any:
		for k, v := range m {
			add(k, v)
		}
	}
	return out
}

// SelectViews applies the read-side rules: drop views older than MaxViewAge
// (a view exactly MaxViewAge old is kept, matching the server's exclusive
// range end used by AddView), sort by timestamp descending with ties broken by
// ascending item ID, and keep at most MaxViews.
func SelectViews(raw []RawView, now time.Time) []model.View {
	cutoff := now.Add(-model.MaxViewAge).UnixMilli()
	kept := make([]RawView, 0, len(raw))
	for _, r := range raw {
		if r.TSMillis >= cutoff {
			kept = append(kept, r)
		}
	}
	sort.Slice(kept, func(i, j int) bool {
		if kept[i].TSMillis != kept[j].TSMillis {
			return kept[i].TSMillis > kept[j].TSMillis
		}
		return kept[i].ItemID < kept[j].ItemID
	})
	if len(kept) > model.MaxViews {
		kept = kept[:model.MaxViews]
	}
	views := make([]model.View, len(kept))
	for i, r := range kept {
		views[i] = model.View{ItemID: r.ItemID, TS: time.UnixMilli(r.TSMillis)}
	}
	return views
}

// DecodePrefs converts the prefs bin (the client returns map[any]any) to Prefs.
func DecodePrefs(raw any) model.Prefs {
	switch m := raw.(type) {
	case map[string]any:
		out := make(model.Prefs, len(m))
		for k, v := range m {
			out[k] = v
		}
		return out
	case map[any]any:
		out := make(model.Prefs, len(m))
		for k, v := range m {
			if ks, ok := k.(string); ok {
				out[ks] = v
			}
		}
		return out
	}
	return nil
}

// DecodeTags converts the tags bin to []string. Observed on the cluster: a list
// comes back as []interface{}. Non-string elements are skipped. Never returns nil.
func DecodeTags(raw any) []string {
	switch l := raw.(type) {
	case []string:
		return append([]string{}, l...)
	case []any:
		out := make([]string, 0, len(l))
		for _, x := range l {
			if s, ok := x.(string); ok {
				out = append(out, s)
			}
		}
		return out
	}
	return []string{}
}

func toInt64(x any) (int64, bool) {
	switch v := x.(type) {
	case int:
		return int64(v), true
	case int64:
		return v, true
	case int32:
		return int64(v), true
	case uint64:
		return int64(v), true
	}
	return 0, false
}
