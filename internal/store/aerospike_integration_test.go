//go:build integration

package store

import (
	"errors"
	"math/rand"
	"os"
	"sort"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	as "github.com/aerospike/aerospike-client-go/v8"

	"github.com/hirshberg-asaf/aerospike/internal/config"
	"github.com/hirshberg-asaf/aerospike/internal/model"
)

// All records live in the reserved ID range, far above any loaded data:
//
//	check: base+1, smoke test: base+2, spike: base+100..209,
//	these tests: users base+10000.., items base+20000..
//
// Every test deletes what it created.
const (
	userIDBase = model.ReservedIDBase + 10_000
	itemIDBase = model.ReservedIDBase + 20_000
)

var idCounter atomic.Int64

type env struct {
	t      *testing.T
	cfg    *config.Config
	pol    *Policies
	client *as.Client
	st     *Aerospike
}

func newEnv(t *testing.T) *env {
	t.Helper()
	cfg, pol := integrationEnv(t)
	c, err := Connect(cfg, pol)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(c.Close)
	return &env{t: t, cfg: cfg, pol: pol, client: c, st: NewAerospike(c, pol, cfg, SystemClock{})}
}

func integrationEnv(t *testing.T) (*config.Config, *Policies) {
	t.Helper()
	if os.Getenv("AS_SEEDS") == "" {
		t.Skip("AS_SEEDS is not set: skipping integration tests (source your .env first)")
	}
	cfg, err := config.FromEnv()
	if err != nil {
		t.Fatalf("config: %v", err)
	}
	return cfg, NewPolicies(cfg)
}

func (e *env) key(set string, id int64) *as.Key {
	k, aerr := as.NewKey(e.cfg.Namespace, set, id)
	if aerr != nil {
		e.t.Fatal(SafeError(aerr))
	}
	return k
}

func (e *env) exists(set string, id int64) bool {
	ok, aerr := e.client.Exists(e.pol.Read, e.key(set, id))
	if aerr != nil {
		e.t.Fatalf("exists: %s", SafeError(aerr))
	}
	return ok
}

// freshUser returns an unused user ID (any leftover from a crashed run is removed
// first) and registers its deletion.
func (e *env) freshUser() int64 {
	id := userIDBase + idCounter.Add(1)
	e.client.Delete(e.pol.Delete, e.key(e.cfg.UsersSet, id))
	e.t.Cleanup(func() { e.client.Delete(e.pol.Delete, e.key(e.cfg.UsersSet, id)) })
	return id
}

func (e *env) freshItem() int64 {
	id := itemIDBase + idCounter.Add(1)
	e.t.Cleanup(func() { e.client.Delete(e.pol.Delete, e.key(e.cfg.ItemsSet, id)) })
	return id
}

func (e *env) createUser(prefs model.Prefs) int64 {
	id := e.freshUser()
	if err := e.st.CreateUser(id, prefs); err != nil {
		e.t.Fatalf("CreateUser: %v", err)
	}
	return id
}

// rawViews reads the views bin straight from the server, bypassing the store's
// read-side filtering, so tests can assert what the server itself kept.
func (e *env) rawViews(id int64) []RawView {
	rec, aerr := e.client.Get(e.pol.Read, e.key(e.cfg.UsersSet, id), model.BinViews)
	if aerr != nil {
		e.t.Fatalf("raw get: %s", SafeError(aerr))
	}
	return DecodeViewMap(rec.Bins[model.BinViews])
}

func itemIDs(vs []model.View) []int64 {
	out := make([]int64, len(vs))
	for i, v := range vs {
		out[i] = v.ItemID
	}
	return out
}

func TestConnectAndDurableDelete(t *testing.T) {
	e := newEnv(t)
	if n := len(e.client.GetNodes()); n < 1 {
		t.Fatalf("expected at least 1 node, got %d", n)
	}
	if !e.pol.Delete.DurableDelete {
		t.Log("NOTE: AS_DURABLE_DELETE is false; this run does not exercise durable delete")
	}
	id := e.createUser(model.Prefs{"t": 1})
	if err := e.st.DeleteUser(id); err != nil {
		t.Fatalf("durable delete not accepted: %v", err)
	}
	if e.exists(e.cfg.UsersSet, id) {
		t.Fatal("record still exists after delete")
	}
	if err := e.st.DeleteUser(id); err != nil {
		t.Fatalf("deleting a missing user must not be an error: %v", err)
	}
}

func TestAddViewKeepsNewestTwenty(t *testing.T) {
	e := newEnv(t)
	id := e.createUser(model.Prefs{"k": "v"})
	now := time.Now()
	for i := 0; i < 25; i++ {
		if err := e.st.AddView(id, int64(i), now.Add(-time.Duration(25-i)*time.Minute)); err != nil {
			t.Fatalf("AddView %d: %v", i, err)
		}
	}
	rec, err := e.st.GetUser(id)
	if err != nil {
		t.Fatal(err)
	}
	if len(rec.Views) != 20 || rec.Views[0].ItemID != 24 || rec.Views[19].ItemID != 5 {
		t.Fatalf("got %d views, items %v; want exactly the newest 20 (24..5)", len(rec.Views), itemIDs(rec.Views))
	}
	if n := len(e.rawViews(id)); n != 20 {
		t.Errorf("the server itself holds %d entries, want 20 (trim happens on write)", n)
	}
	if rec.Prefs["k"] != "v" {
		t.Errorf("prefs changed by AddView: %v", rec.Prefs)
	}
}

func TestSameItemTwiceKeepsLatestTimestamp(t *testing.T) {
	e := newEnv(t)
	id := e.createUser(model.Prefs{})
	now := time.Now()
	older, newer := now.Add(-2*time.Hour), now.Add(-time.Hour)
	e.st.AddView(id, 7, older)
	e.st.AddView(id, 7, newer)
	rec, _ := e.st.GetUser(id)
	if len(rec.Views) != 1 || rec.Views[0].TS.UnixMilli() != newer.UnixMilli() {
		t.Fatalf("views: %+v, want one entry at %v", rec.Views, newer)
	}
}

func TestViewOlderThanSevenDaysIsNeverReturned(t *testing.T) {
	e := newEnv(t)
	id := e.createUser(model.Prefs{})
	now := time.Now()
	// (a) write side: AddView drops it immediately.
	if err := e.st.AddView(id, 1, now.Add(-model.MaxViewAge-time.Hour)); err != nil {
		t.Fatal(err)
	}
	if raw := e.rawViews(id); len(raw) != 0 {
		t.Errorf("write side kept an old view on the server: %+v", raw)
	}
	// (b) read side: put an old entry on the server behind the store's back;
	// GetUser must still filter it.
	_, aerr := e.client.Operate(e.pol.UpdateOnly, e.key(e.cfg.UsersSet, id),
		as.MapPutOp(e.pol.Views, model.BinViews, 2, now.Add(-model.MaxViewAge-time.Hour).UnixMilli()))
	if aerr != nil {
		t.Fatalf("raw put: %s", SafeError(aerr))
	}
	e.st.AddView(id, 3, now) // a fresh view that must be returned
	if raw := e.rawViews(id); len(raw) == 0 {
		t.Fatal("test setup: the old entry is not on the server")
	}
	rec, _ := e.st.GetUser(id)
	for _, v := range rec.Views {
		if v.ItemID == 2 || v.ItemID == 1 {
			t.Fatalf("GetUser returned a view older than 7 days: %+v", v)
		}
	}
	if len(rec.Views) != 1 || rec.Views[0].ItemID != 3 {
		t.Fatalf("views: %v, want [3]", itemIDs(rec.Views))
	}
}

func TestAddViewForMissingUserCreatesNothing(t *testing.T) {
	e := newEnv(t)
	id := e.freshUser()
	if err := e.st.AddView(id, 1, time.Now()); !errors.Is(err, model.ErrUserNotFound) {
		t.Fatalf("err = %v, want ErrUserNotFound", err)
	}
	if e.exists(e.cfg.UsersSet, id) {
		t.Fatal("AddView created a record for a missing user")
	}
	if err := e.st.SetPreferences(id, model.Prefs{"a": 1}); !errors.Is(err, model.ErrUserNotFound) || e.exists(e.cfg.UsersSet, id) {
		t.Fatalf("SetPreferences on a missing user: err=%v, record=%t", err, e.exists(e.cfg.UsersSet, id))
	}
	if _, err := e.st.GetUser(id); !errors.Is(err, model.ErrUserNotFound) {
		t.Fatalf("GetUser err = %v", err)
	}
}

func TestCreateUserTwiceReturnsErrUserExists(t *testing.T) {
	e := newEnv(t)
	id := e.createUser(model.Prefs{"v": 1})
	if err := e.st.CreateUser(id, model.Prefs{"v": 2}); !errors.Is(err, model.ErrUserExists) {
		t.Fatalf("err = %v, want ErrUserExists", err)
	}
	rec, _ := e.st.GetUser(id)
	if rec.Prefs["v"] != 1 {
		t.Errorf("the failed create overwrote prefs: %v", rec.Prefs)
	}
}

func TestAddViewAfterDeleteCreatesNothing(t *testing.T) {
	e := newEnv(t)
	id := e.createUser(model.Prefs{})
	e.st.AddView(id, 1, time.Now())
	if err := e.st.DeleteUser(id); err != nil {
		t.Fatal(err)
	}
	if err := e.st.AddView(id, 2, time.Now()); !errors.Is(err, model.ErrUserNotFound) {
		t.Fatalf("err = %v, want ErrUserNotFound", err)
	}
	if e.exists(e.cfg.UsersSet, id) {
		t.Fatal("a late view event recreated a deleted user")
	}
}

// One writer replaces prefs sequentially (so "the last written value" is well
// defined) while many goroutines add views to the same user and a reader keeps
// reading. Prefs must never be lost, views must stay consistent.
func TestConcurrentAddViewAndSetPreferences(t *testing.T) {
	e := newEnv(t)
	id := e.createUser(model.Prefs{"seq": 0})
	const (
		viewers     = 16
		viewsEach   = 50
		prefsWrites = 200
		itemsInPlay = 100
		sixDays     = 6 * 24 * time.Hour
		eightDays   = 8 * 24 * time.Hour
		oldEveryNth = 7
	)
	start := time.Now()
	var wg sync.WaitGroup
	for g := 0; g < viewers; g++ {
		wg.Add(1)
		go func(g int) {
			defer wg.Done()
			rnd := rand.New(rand.NewSource(int64(g)))
			for i := 0; i < viewsEach; i++ {
				age := time.Duration(rnd.Int63n(int64(sixDays)))
				if i%oldEveryNth == 0 {
					age = eightDays // must be dropped by the write itself
				}
				if err := e.st.AddView(id, int64(rnd.Intn(itemsInPlay)), time.Now().Add(-age)); err != nil {
					t.Errorf("AddView (goroutine %d, op %d): %v", g, i, err)
					return
				}
			}
		}(g)
	}
	done := make(chan struct{})
	var readerWG sync.WaitGroup
	readerWG.Add(1)
	go func() {
		defer readerWG.Done()
		for {
			select {
			case <-done:
				return
			default:
			}
			rec, err := e.st.GetUser(id)
			if err != nil {
				t.Errorf("GetUser during writes: %v", err)
				return
			}
			if _, ok := rec.Prefs["seq"]; !ok {
				t.Error("prefs lost while views were being added")
				return
			}
			if len(rec.Views) > model.MaxViews {
				t.Errorf("reader saw %d views", len(rec.Views))
				return
			}
		}
	}()
	for i := 1; i <= prefsWrites; i++ {
		if err := e.st.SetPreferences(id, model.Prefs{"seq": i}); err != nil {
			t.Fatalf("SetPreferences %d: %v", i, err)
		}
	}
	wg.Wait()
	close(done)
	readerWG.Wait()

	rec, err := e.st.GetUser(id)
	if err != nil {
		t.Fatal(err)
	}
	if got, _ := toInt64(rec.Prefs["seq"]); got != prefsWrites {
		t.Errorf("prefs seq = %v, want the last written value %d", rec.Prefs["seq"], prefsWrites)
	}
	if len(rec.Views) > model.MaxViews {
		t.Errorf("%d views, want at most %d", len(rec.Views), model.MaxViews)
	}
	cutoff := time.Now().Add(-model.MaxViewAge).UnixMilli()
	for _, r := range e.rawViews(id) {
		if r.TSMillis < cutoff {
			t.Errorf("the server holds a view older than 7 days: item %d", r.ItemID)
		}
	}
	if n := len(e.rawViews(id)); n > model.MaxViews {
		t.Errorf("the server holds %d entries, want at most %d", n, model.MaxViews)
	}
	t.Logf("%d AddView + %d SetPreferences on one record in %v", viewers*viewsEach, prefsWrites, time.Since(start).Round(time.Millisecond))
}

// AddView racing DeleteUser on one user. The writers are started BEFORE the
// delete, each is confirmed to be writing, and they keep running after the
// delete until a grace period has passed. UPDATE_ONLY should make every late
// view event fail with ErrUserNotFound instead of recreating the record. The
// test counts those late calls per round; a round with none fails, because then
// the race window was never hit and the result would prove nothing. A record
// that exists afterwards is a FINDING and fails the test.
func TestAddViewRacingDeleteUser(t *testing.T) {
	e := newEnv(t)
	const (
		rounds           = 20
		writers          = 4
		graceAfterDelete = 10 * time.Millisecond
	)
	var totalLanded, totalStartedBefore, resurrected int
	for r := 0; r < rounds; r++ {
		id := e.createUser(model.Prefs{"r": r})
		var deleted atomic.Bool                // set once DeleteUser has returned
		var landed, startedBefore atomic.Int64 // ErrUserNotFound results
		stop := make(chan struct{})
		warm := make(chan struct{}, writers) // one signal per writer after its first successful AddView
		var wg sync.WaitGroup
		for g := 0; g < writers; g++ {
			wg.Add(1)
			go func(g int) {
				defer wg.Done()
				signalled := false
				for i := 0; ; i++ {
					select {
					case <-stop:
						return
					default:
					}
					afterDelete := deleted.Load()
					err := e.st.AddView(id, int64(g*1000+i%100), time.Now())
					switch {
					case err == nil:
						if !signalled {
							signalled = true
							warm <- struct{}{}
						}
					case errors.Is(err, model.ErrUserNotFound):
						landed.Add(1)
						if !afterDelete {
							startedBefore.Add(1) // the call began before DeleteUser returned
						}
					default:
						t.Errorf("round %d: AddView: %v", r, err)
						return
					}
				}
			}(g)
		}
		abort := func(msg string) {
			close(stop)
			wg.Wait()
			t.Fatalf("round %d: %s", r, msg)
		}
		for g := 0; g < writers; g++ {
			select {
			case <-warm:
			case <-time.After(5 * time.Second):
				abort("a writer never completed its first AddView")
			}
		}
		time.Sleep(time.Duration(rand.Intn(2000)) * time.Microsecond)
		if err := e.st.DeleteUser(id); err != nil {
			t.Errorf("round %d: DeleteUser: %v", r, err)
		}
		deleted.Store(true)
		time.Sleep(graceAfterDelete)
		close(stop)
		wg.Wait()

		l, sb := int(landed.Load()), int(startedBefore.Load())
		totalLanded += l
		totalStartedBefore += sb
		t.Logf("round %2d: %d AddView calls returned ErrUserNotFound after the delete (%d of them started before DeleteUser returned)", r, l, sb)
		if l == 0 {
			t.Errorf("round %d: no AddView call landed after the delete: the race window was never hit", r)
		}
		if e.exists(e.cfg.UsersSet, id) {
			resurrected++
			t.Errorf("FINDING: round %d: a record exists after DeleteUser raced AddView", r)
		}
	}
	t.Logf("total: %d rounds, %d calls landed after the delete (%d of them started before DeleteUser returned), %d resurrected records",
		rounds, totalLanded, totalStartedBefore, resurrected)
}

// Equal timestamps on different items at the trim boundary: nothing is asserted
// about which items the server keeps; the test only logs what it observed.
func TestEqualTimestampsAtTrimBoundaryAreLogged(t *testing.T) {
	e := newEnv(t)
	id := e.createUser(model.Prefs{})
	ts := time.Now().Add(-time.Hour)
	for i := int64(100); i < 125; i++ {
		if err := e.st.AddView(id, i, ts); err != nil {
			t.Fatal(err)
		}
	}
	var kept []int64
	for _, r := range e.rawViews(id) {
		kept = append(kept, r.ItemID)
	}
	sort.Slice(kept, func(i, j int) bool { return kept[i] < kept[j] })
	rec, _ := e.st.GetUser(id)
	t.Logf("25 items with one identical timestamp; the server kept %d entries: %v", len(kept), kept)
	t.Logf("GetUser returns (client tie-break by ascending item ID): %v", itemIDs(rec.Views))
}

func TestGetTagsWithMissingItem(t *testing.T) {
	e := newEnv(t)
	a, b, missing := e.freshItem(), e.freshItem(), e.freshItem()
	if err := e.st.PutItemTags(a, []string{"cat:audio", "brand:x"}); err != nil {
		t.Fatal(err)
	}
	if err := e.st.PutItemTags(b, []string{"cat:video"}); err != nil {
		t.Fatal(err)
	}
	got, err := e.st.GetTags([]int64{a, missing, b})
	if err != nil {
		t.Fatalf("a missing item must not be an error: %v", err)
	}
	if len(got[a]) != 2 || got[a][0] != "cat:audio" || len(got[b]) != 1 {
		t.Errorf("tags: %#v", got)
	}
	if v, ok := got[missing]; !ok || v == nil || len(v) != 0 {
		t.Errorf("missing item must map to an empty non-nil slice, got %#v (present=%t)", v, ok)
	}
	if empty, err := e.st.GetTags(nil); err != nil || len(empty) != 0 {
		t.Errorf("GetTags(nil) = %v, %v", empty, err)
	}
}
