package main

import (
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"sort"
	"time"

	as "github.com/aerospike/aerospike-client-go/v8"

	"github.com/hirshberg-asaf/aerospike/internal/model"
)

// runInspect prints one user record as stored, for debugging. The data is
// synthetic; no addresses are involved.
func runInspect(args []string) error {
	fs := flag.NewFlagSet("inspect", flag.ContinueOnError)
	user := fs.Int64("user", -1, "user ID to print (required)")
	tags := fs.Bool("tags", false, "also read the tags of the viewed items")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if *user < 0 {
		return errors.New("inspect: --user ID is required")
	}
	a, err := openApp()
	if err != nil {
		return err
	}
	defer a.close()

	rec, err := a.st.Inspect(*user)
	if err != nil {
		return err
	}
	ttl := fmt.Sprintf("%d", rec.Expiration)
	if rec.Expiration == uint32(as.TTLDontExpire) {
		ttl = "never expires"
	}
	fmt.Printf("user %d: generation=%d expiration=%s\n", *user, rec.Generation, ttl)

	pj, _ := json.MarshalIndent(jsonSafe(map[string]any(rec.Prefs)), "  ", "  ")
	fmt.Printf("prefs (%d top-level fields):\n  %s\n", len(rec.Prefs), pj)

	var tagMap map[int64][]string
	if *tags && len(rec.Views) > 0 {
		ids := make([]int64, len(rec.Views))
		for i, v := range rec.Views {
			ids[i] = v.ItemID
		}
		if tagMap, err = a.st.GetTags(ids); err != nil {
			return err
		}
	}
	now := time.Now()
	cutoff := now.Add(-model.MaxViewAge).UnixMilli()
	fmt.Printf("views as stored (%d entries, newest first):\n", len(rec.Views))
	for _, v := range rec.Views {
		age := now.Sub(time.UnixMilli(v.TSMillis)).Round(time.Second)
		mark := ""
		if v.TSMillis < cutoff {
			mark = "  [older than 7 days: stored, filtered on read]"
		}
		line := fmt.Sprintf("  item=%d ts=%s age=%s%s", v.ItemID, time.UnixMilli(v.TSMillis).UTC().Format(time.RFC3339), age, mark)
		if tagMap != nil {
			line += fmt.Sprintf(" tags=%v", tagMap[v.ItemID])
		}
		fmt.Println(line)
	}
	return nil
}

// jsonSafe converts the map[any]any values the client returns into
// map[string]any so encoding/json can print them (keys sorted by the encoder).
func jsonSafe(v any) any {
	switch x := v.(type) {
	case map[string]any:
		out := make(map[string]any, len(x))
		for k, e := range x {
			out[k] = jsonSafe(e)
		}
		return out
	case map[any]any:
		keys := make([]string, 0, len(x))
		tmp := make(map[string]any, len(x))
		for k, e := range x {
			ks := fmt.Sprint(k)
			keys = append(keys, ks)
			tmp[ks] = jsonSafe(e)
		}
		sort.Strings(keys)
		return tmp
	case []any:
		out := make([]any, len(x))
		for i, e := range x {
			out[i] = jsonSafe(e)
		}
		return out
	}
	return v
}
