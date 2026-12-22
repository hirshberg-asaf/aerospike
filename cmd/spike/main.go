// Command spike is a THROWAWAY program for step 3 of the implementation plan.
// It proves, against the real cluster, the risky Aerospike operations before the
// store layer is written. It uses the reserved ID range, cleans up after itself
// and prints findings only: PASS/FAIL where the plan states an expectation, INFO
// where it only records observed behavior. It never prints addresses.
package main

import (
	"errors"
	"fmt"
	"os"
	"sort"
	"strings"

	as "github.com/aerospike/aerospike-client-go/v8"
	astypes "github.com/aerospike/aerospike-client-go/v8/types"

	"github.com/hirshberg-asaf/aerospike/internal/config"
	"github.com/hirshberg-asaf/aerospike/internal/model"
	"github.com/hirshberg-asaf/aerospike/internal/store"
)

const (
	userBase = model.ReservedIDBase + 100 // users 100..199 of the reserved range
	itemBase = model.ReservedIDBase + 200 // items 200..209
	maxUsers = 100
	maxItems = 10
	bin      = model.BinViews
)

var (
	cfg    *config.Config
	pol    *store.Policies
	client *as.Client

	nUser            int64
	pass, fail, info int

	// one ordered-map policy for every put, as the plan specifies
	mp = as.NewMapPolicyWithFlags(as.MapOrder.KEY_VALUE_ORDERED, as.MapWriteFlagsDefault)
)

func main() {
	var err error
	if cfg, err = config.FromEnv(); err != nil {
		fmt.Fprintln(os.Stderr, "error:", err)
		os.Exit(1)
	}
	pol = store.NewPolicies(cfg)
	if client, err = store.Connect(cfg, pol); err != nil {
		fmt.Fprintln(os.Stderr, "error:", err)
		os.Exit(1)
	}
	defer client.Close()

	fmt.Println("spike: config:", cfg.Redacted())
	cleanup("pre-clean")
	defer cleanup("final clean")

	caseOrderedCreate()
	caseRemoveByValueRange()
	caseTrim()
	caseCombinedAddView()
	caseUpdateOnlyMissing()
	caseCreateOnlyExisting()
	casePutPrefsOnly()
	caseBatchGetMissing()

	fmt.Printf("\nSUMMARY: %d PASS, %d FAIL, %d INFO\n", pass, fail, info)
	if fail > 0 {
		os.Exit(1)
	}
}

// ---------- reporting ----------

func report(ok bool, name, format string, args ...any) {
	tag := "PASS"
	if ok {
		pass++
	} else {
		tag = "FAIL"
		fail++
	}
	fmt.Printf("%s  %s: %s\n", tag, name, fmt.Sprintf(format, args...))
}

func note(name, format string, args ...any) {
	info++
	fmt.Printf("INFO  %s: %s\n", name, fmt.Sprintf(format, args...))
}

// errText never prints the raw client error (it embeds a node address).
func errText(err error) string {
	if err == nil {
		return "no error"
	}
	if rc, ok := store.ResultCode(err); ok {
		return fmt.Sprintf("%s (code %d)", rc.String(), int(rc))
	}
	return store.SafeError(err)
}

// ---------- keys, policies, setup ----------

func uKey(n int64) *as.Key {
	k, _ := as.NewKey(cfg.Namespace, cfg.UsersSet, userBase+n)
	return k
}

func iKey(n int64) *as.Key {
	k, _ := as.NewKey(cfg.Namespace, cfg.ItemsSet, itemBase+n)
	return k
}

// freshUser returns a key that does not exist yet.
func freshUser() *as.Key {
	nUser++
	if nUser >= maxUsers {
		panic("spike: out of reserved user IDs")
	}
	return uKey(nUser)
}

func wp(action as.RecordExistsAction) *as.WritePolicy {
	w := *pol.Write
	w.RecordExistsAction = action
	return &w
}

func prefs(tag string) as.BinMap {
	return as.BinMap{model.BinPrefs: map[string]any{"tag": tag, "a": 1, "b": "x"}}
}

// setup creates a user with prefs and n views: key 5000-i -> value 1000+i.
// For n == 0 it creates one view and clears the map in the same Operate, to get
// the "map emptied after removal" state the plan lists as an edge case.
func setup(n int) (*as.Key, error) {
	key := freshUser()
	if aerr := client.Put(wp(as.CREATE_ONLY), key, prefs("setup")); aerr != nil {
		return key, fmt.Errorf("setup put: %s", errText(aerr))
	}
	var o []*as.Operation
	for i := 0; i < max(n, 1); i++ {
		o = append(o, as.MapPutOp(mp, bin, 5000-i, 1000+i))
	}
	if n == 0 {
		o = append(o, as.MapClearOp(bin))
	}
	if _, aerr := client.Operate(wp(as.UPDATE_ONLY), key, o...); aerr != nil {
		return key, fmt.Errorf("setup operate: %s", errText(aerr))
	}
	return key, nil
}

func cleanup(label string) {
	deleted := 0
	del := func(k *as.Key) {
		if ok, _ := client.Exists(pol.Read, k); ok {
			if _, aerr := client.Delete(pol.Delete, k); aerr == nil {
				deleted++
			}
		}
	}
	for n := int64(0); n < maxUsers; n++ {
		del(uKey(n))
	}
	for n := int64(0); n < maxItems; n++ {
		del(iKey(n))
	}
	fmt.Printf("spike: %s: %d reserved records deleted\n", label, deleted)
}

// ---------- reading map bins ----------

type pair struct{ k, v int64 }

func toInt(x any) int64 {
	switch v := x.(type) {
	case int:
		return int64(v)
	case int64:
		return v
	case uint64:
		return int64(v)
	}
	return -1
}

// pairsOf decodes a map bin however the client returns it, sorted by value then key.
func pairsOf(raw any) []pair {
	var out []pair
	switch m := raw.(type) {
	case map[any]any:
		for k, v := range m {
			out = append(out, pair{toInt(k), toInt(v)})
		}
	case []as.MapPair:
		for _, p := range m {
			out = append(out, pair{toInt(p.Key), toInt(p.Value)})
		}
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].v != out[j].v {
			return out[i].v < out[j].v
		}
		return out[i].k < out[j].k
	})
	return out
}

func readViews(key *as.Key) (pairs []pair, goType string, err error) {
	rec, aerr := client.Get(pol.Read, key, bin)
	if aerr != nil {
		return nil, "", errors.New(errText(aerr))
	}
	if rec == nil || rec.Bins[bin] == nil {
		return nil, "<bin absent>", nil
	}
	raw := rec.Bins[bin]
	return pairsOf(raw), fmt.Sprintf("%T", raw), nil
}

func span(ps []pair) string {
	if len(ps) == 0 {
		return "0 entries"
	}
	return fmt.Sprintf("%d entries, values %d..%d", len(ps), ps[0].v, ps[len(ps)-1].v)
}

// shape describes a result value (for the OpResults question).
func shape(raw any) string {
	if r, ok := raw.(as.OpResults); ok {
		parts := make([]string, len(r))
		for i, x := range r {
			parts[i] = fmt.Sprintf("%T=%v", x, brief(x))
		}
		return fmt.Sprintf("OpResults[%d]{%s}", len(r), strings.Join(parts, ", "))
	}
	return fmt.Sprintf("%T=%v", raw, brief(raw))
}

func brief(x any) any {
	switch v := x.(type) {
	case map[any]any:
		return fmt.Sprintf("map(len %d)", len(v))
	case []as.MapPair:
		return fmt.Sprintf("pairs(len %d)", len(v))
	}
	return x
}

// ---------- cases ----------

// A: ordered map creation via MapPutOp, proven by key order of a read-back.
func caseOrderedCreate() {
	const name = "ordered-create"
	key := freshUser()
	if aerr := client.Put(wp(as.CREATE_ONLY), key, prefs("a")); aerr != nil {
		report(false, name, "setup: %s", errText(aerr))
		return
	}
	rec, aerr := client.Operate(wp(as.UPDATE_ONLY), key,
		as.MapPutOp(mp, bin, 30, 300), as.MapPutOp(mp, bin, 10, 100), as.MapPutOp(mp, bin, 20, 200))
	if aerr != nil {
		report(false, name, "MapPutOp failed: %s", errText(aerr))
		return
	}
	note(name, "result shape of 3 puts on one bin: %s", shape(rec.Bins[bin]))
	rec, aerr = client.Operate(pol.Write, key, as.MapGetByIndexRangeCountOp(bin, 0, 3, as.MapReturnType.KEY))
	if aerr != nil {
		report(false, name, "read-back failed: %s", errText(aerr))
		return
	}
	keys, _ := rec.Bins[bin].([]any)
	var got []int64
	for _, k := range keys {
		got = append(got, toInt(k))
	}
	ok := len(got) == 3 && got[0] == 10 && got[1] == 20 && got[2] == 30
	report(ok, name, "inserted keys 30,10,20; keys by index order = %v (want [10 20 30])", got)
	_, gt, _ := readViews(key)
	note(name, "plain Get returns the ordered map bin as Go type %s", gt)
}

// B: remove-by-value-range with a nil (open) bound; begin inclusive, end exclusive.
func caseRemoveByValueRange() {
	for _, c := range []struct {
		name       string
		begin, end any
		want       int64
		wantFirst  int64
		wantLen    int
		describe   string
	}{
		{"value-range/nil-begin", nil, 300, 2, 300, 2, "remove values < 300 (begin=nil, end=300 exclusive)"},
		{"value-range/nil-end", 250, nil, 2, 100, 2, "remove values >= 250 (begin=250, end=nil)"},
	} {
		key := freshUser()
		client.Put(wp(as.CREATE_ONLY), key, prefs("b"))
		_, aerr := client.Operate(wp(as.UPDATE_ONLY), key,
			as.MapPutOp(mp, bin, 1, 100), as.MapPutOp(mp, bin, 2, 200), as.MapPutOp(mp, bin, 3, 300), as.MapPutOp(mp, bin, 4, 400))
		if aerr != nil {
			report(false, c.name, "setup: %s", errText(aerr))
			continue
		}
		rec, aerr := client.Operate(wp(as.UPDATE_ONLY), key,
			as.MapRemoveByValueRangeOp(bin, c.begin, c.end, as.MapReturnType.COUNT))
		if aerr != nil {
			report(false, c.name, "%s: server/client error %s", c.describe, errText(aerr))
			continue
		}
		left, _, _ := readViews(key)
		ok := toInt(rec.Bins[bin]) == c.want && len(left) == c.wantLen && left[0].v == c.wantFirst
		report(ok, c.name, "%s: removed count=%v, left %s (want removed=%d, first value=%d)",
			c.describe, rec.Bins[bin], span(left), c.want, c.wantFirst)
	}
}

// C: trim to the newest 20, for 0 / 5 / 20 / 25 entries, three strategies.
func caseTrim() {
	noneInv := as.MapReturnType.NONE | as.MapReturnType.INVERTED
	type strat struct {
		name  string
		apply func(*as.Key) (string, error)
	}
	strategies := []strat{
		{"s1 rank-range(-20) INVERTED", func(k *as.Key) (string, error) {
			_, aerr := client.Operate(pol.Write, k, as.MapRemoveByRankRangeOp(bin, -20, noneInv))
			return "1 op", asErr(aerr)
		}},
		{"s1b rank-range-count(-20,20) INVERTED", func(k *as.Key) (string, error) {
			_, aerr := client.Operate(pol.Write, k, as.MapRemoveByRankRangeCountOp(bin, -20, 20, noneInv))
			return "1 op", asErr(aerr)
		}},
		{"s2 size check + remove lowest", func(k *as.Key) (string, error) {
			rec, aerr := client.Operate(pol.Write, k, as.MapSizeOp(bin))
			if aerr != nil {
				return "", errors.New("size: " + errText(aerr))
			}
			size := int(toInt(rec.Bins[bin]))
			if size <= model.MaxViews {
				return "1 round trip (no trim needed)", nil
			}
			_, aerr = client.Operate(pol.Write, k, as.MapRemoveByRankRangeCountOp(bin, 0, size-model.MaxViews, as.MapReturnType.NONE))
			return "2 round trips", asErr(aerr)
		}},
	}
	for _, size := range []int{0, 5, 20, 25} {
		for i, s := range strategies {
			name := fmt.Sprintf("trim/%s/size=%d", strings.Fields(s.name)[0], size)
			key, err := setup(size)
			if err != nil {
				report(false, name, "%v", err)
				continue
			}
			if i == 0 && size == 0 {
				_, gt, _ := readViews(key)
				note("trim/empty-map-state", "after clearing the map, Get returns: %s", gt)
			}
			cost, err := s.apply(key)
			if err != nil {
				report(false, name, "%s: error: %v", s.name, err)
				continue
			}
			left, _, rerr := readViews(key)
			if rerr != nil {
				report(false, name, "read-back: %v", rerr)
				continue
			}
			want := min(size, model.MaxViews)
			ok := len(left) == want
			if ok && want > 0 {
				ok = left[0].v == int64(1000+size-want) && left[want-1].v == int64(1000+size-1)
			}
			report(ok, name, "%s [%s]: left %s (want %d entries, the highest values)", s.name, cost, span(left), want)
		}
	}
	// A record with prefs but no views bin at all.
	key := freshUser()
	client.Put(wp(as.CREATE_ONLY), key, prefs("noviews"))
	_, aerr := client.Operate(pol.Write, key, as.MapRemoveByRankRangeOp(bin, -20, noneInv))
	note("trim/s1/no-views-bin", "rank-range trim on a record with no views bin: %s", errText(aerr))
}

func asErr(aerr as.Error) error {
	if aerr == nil {
		return nil
	}
	return errors.New(errText(aerr))
}

// D: the plan's AddView operation list in ONE Operate: put, remove older than cutoff, trim.
func caseCombinedAddView() {
	noneInv := as.MapReturnType.NONE | as.MapReturnType.INVERTED
	addView := func(key *as.Key, item, ts, cutoff int64) (as.OpResults, string, error) {
		rec, aerr := client.Operate(wp(as.UPDATE_ONLY), key,
			as.MapPutOp(mp, bin, item, ts),
			as.MapRemoveByValueRangeOp(bin, nil, cutoff, as.MapReturnType.COUNT),
			as.MapRemoveByRankRangeOp(bin, -model.MaxViews, noneInv))
		if aerr != nil {
			return nil, "", errors.New(errText(aerr))
		}
		r, _ := rec.Bins[bin].(as.OpResults)
		return r, shape(rec.Bins[bin]), nil
	}
	has := func(ps []pair, k int64) (int64, bool) {
		for _, p := range ps {
			if p.k == k {
				return p.v, true
			}
		}
		return 0, false
	}

	// D1: 20 existing + 1 new, nothing old: the lowest value must be trimmed.
	key, err := setup(20)
	if err == nil {
		_, sh, e := addView(key, 9000, 2000, 900)
		left, _, _ := readViews(key)
		_, newIn := has(left, 9000)
		_, oldestIn := has(left, 5000) // key 5000 has the lowest value 1000
		report(e == nil && len(left) == 20 && newIn && !oldestIn, "addview/trim-oldest",
			"20 existing + 1 new: left %s, new present=%t, oldest present=%t, err=%v; op result shape %s", span(left), newIn, oldestIn, e, sh)
	}
	// D2: cutoff removes 5 of the 20 old entries; trim has nothing to do.
	if key, err = setup(20); err == nil {
		_, _, e := addView(key, 9000, 2000, 1005)
		left, _, _ := readViews(key)
		report(e == nil && len(left) == 16, "addview/age-removal",
			"cutoff 1005 removes values 1000..1004: left %s (want 16 = 20 - 5 + 1), err=%v", span(left), e)
	}
	// D3: an out-of-order event older than the cutoff is put and then removed again.
	if key, err = setup(20); err == nil {
		_, _, e := addView(key, 9001, 500, 900)
		left, _, _ := readViews(key)
		_, in := has(left, 9001)
		report(e == nil && !in && len(left) == 20, "addview/too-old-event",
			"event with ts 500 < cutoff 900: left %s, present=%t (want absent), err=%v", span(left), in, e)
	}
	// D4: same item twice keeps one entry with the latest timestamp.
	if key, err = setup(20); err == nil {
		_, _, e := addView(key, 5000, 3000, 900) // key 5000 existed with value 1000
		left, _, _ := readViews(key)
		v, in := has(left, 5000)
		report(e == nil && in && v == 3000 && len(left) == 20, "addview/dedup",
			"item 5000 re-viewed: left %s, its value now %d (want 3000), err=%v", span(left), v, e)
	}
}

// E: UPDATE_ONLY on a missing record.
func caseUpdateOnlyMissing() {
	key := freshUser() // never created
	_, aerr := client.Operate(wp(as.UPDATE_ONLY), key, as.MapPutOp(mp, bin, 1, 100))
	rc, isAS := store.ResultCode(aerr)
	exists, _ := client.Exists(pol.Read, key)
	report(aerr != nil && isAS && rc == astypes.KEY_NOT_FOUND_ERROR && !exists, "update-only/operate-missing",
		"error=%s, errors.Is(ErrKeyNotFound)=%t, record created=%t (want KEY_NOT_FOUND_ERROR, not created)",
		errText(aerr), aerr != nil && errors.Is(aerr, as.ErrKeyNotFound), exists)

	key = freshUser()
	aerr = client.Put(wp(as.UPDATE_ONLY), key, prefs("e"))
	rc, isAS = store.ResultCode(aerr)
	exists, _ = client.Exists(pol.Read, key)
	report(aerr != nil && isAS && rc == astypes.KEY_NOT_FOUND_ERROR && !exists, "update-only/put-missing",
		"error=%s, record created=%t (want KEY_NOT_FOUND_ERROR, not created)", errText(aerr), exists)
}

// F: CREATE_ONLY on an existing record.
func caseCreateOnlyExisting() {
	key, err := setup(3)
	if err != nil {
		report(false, "create-only/existing", "%v", err)
		return
	}
	aerr := client.Put(wp(as.CREATE_ONLY), key, prefs("second"))
	rc, isAS := store.ResultCode(aerr)
	rec, _ := client.Get(pol.Read, key, model.BinPrefs)
	tag := ""
	if rec != nil {
		if m, ok := rec.Bins[model.BinPrefs].(map[any]any); ok {
			tag, _ = m["tag"].(string)
		}
	}
	report(aerr != nil && isAS && rc == astypes.KEY_EXISTS_ERROR && tag == "setup", "create-only/existing",
		"error=%s, existing prefs tag still %q (want KEY_EXISTS_ERROR, tag \"setup\")", errText(aerr), tag)
}

// G: a Put of only prefs replaces prefs and leaves views alone; also record TTL.
func casePutPrefsOnly() {
	key, err := setup(7)
	if err != nil {
		report(false, "put-prefs-only", "%v", err)
		return
	}
	before, gt, _ := readViews(key)
	aerr := client.Put(wp(as.UPDATE_ONLY), key, as.BinMap{model.BinPrefs: map[string]any{"c": 3}})
	if aerr != nil {
		report(false, "put-prefs-only", "put failed: %s", errText(aerr))
		return
	}
	rec, aerr := client.Get(pol.Read, key, model.BinPrefs, bin)
	if aerr != nil || rec == nil {
		report(false, "put-prefs-only", "get failed: %s", errText(aerr))
		return
	}
	after := pairsOf(rec.Bins[bin])
	pm, _ := rec.Bins[model.BinPrefs].(map[any]any)
	report(len(after) == len(before) && len(pm) == 1, "put-prefs-only",
		"views before=%s, after=%s; prefs now has %d key(s) (want views unchanged, prefs replaced by exactly 1 key); views Go type %s",
		span(before), span(after), len(pm), gt)
	note("ttl", "record expiration as returned by the server after writes with TTLDontExpire: %d (client constant %d)",
		rec.Expiration, uint32(as.TTLDontExpire))
}

// H: BatchGet with present and missing items.
func caseBatchGetMissing() {
	for n := int64(1); n <= 2; n++ {
		if aerr := client.Put(pol.Write, iKey(n), as.BinMap{model.BinTags: []string{"cat:audio", "brand:x"}}); aerr != nil {
			report(false, "batchget/missing", "setup: %s", errText(aerr))
			return
		}
	}
	keys := []*as.Key{iKey(1), iKey(3) /* missing */, iKey(2)}
	recs, aerr := client.BatchGet(pol.Batch, keys, model.BinTags)
	if aerr != nil {
		report(false, "batchget/missing", "BatchGet failed: %s", errText(aerr))
		return
	}
	var desc []string
	for _, r := range recs {
		if r == nil {
			desc = append(desc, "nil")
		} else {
			desc = append(desc, fmt.Sprintf("record(tags %T)", r.Bins[model.BinTags]))
		}
	}
	ok := len(recs) == 3 && recs[0] != nil && recs[1] == nil && recs[2] != nil
	report(ok, "batchget/missing", "3 keys, middle one absent: len=%d, positional results [%s], err=%s (want nil record at position 1, no error)",
		len(recs), strings.Join(desc, ", "), errText(aerr))
}
