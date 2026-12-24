package bench

import (
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/hirshberg-asaf/aerospike/internal/metrics"
	"github.com/hirshberg-asaf/aerospike/internal/model"
	"github.com/hirshberg-asaf/aerospike/internal/service"
	"github.com/hirshberg-asaf/aerospike/internal/store"
	"github.com/hirshberg-asaf/aerospike/internal/synth"
)

func TestRunIDRangesAreBetweenTheLoadedUsersAndTheReservedRange(t *testing.T) {
	const reserved = int64(1) << 62
	for _, base := range []int64{CreateIDBase, DeleteIDBase} {
		for _, sec := range []int64{0, 1, 99_999, 100_000, 1_800_000_000, 1_800_000_000 + 12345} {
			b := RunIDBase(base, time.Unix(sec, 0))
			if b < base || b+runIDSpan > base+runSalts*runIDSpan {
				t.Fatalf("base %d second %d: slice %d outside its range", base, sec, b)
			}
			if b < 1<<39 || b+runIDSpan >= reserved || b+runIDSpan > model.ReservedIDBase {
				t.Fatalf("slice %d is not between the loaded users and the reserved range", b)
			}
		}
	}
	if CreateIDBase+runSalts*runIDSpan > DeleteIDBase {
		t.Fatal("the create and delete ranges overlap")
	}
	if RunIDBase(CreateIDBase, time.Unix(1_800_000_000, 0)) == RunIDBase(CreateIDBase, time.Unix(1_800_000_001, 0)) {
		t.Error("two runs started in consecutive seconds share a slice")
	}
	if RunIDBase(DeleteIDBase, time.Unix(7, 0)) != RunIDBase(DeleteIDBase, time.Unix(7+runSalts, 0)) {
		t.Error("the slice must repeat after the salt period")
	}
}

func TestIDSourceAndPoolHandOutEachIDOnce(t *testing.T) {
	src := &IDSource{Base: 1000, Max: 500}
	pool := &IDPool{Base: 9000, N: 500}
	var mu sync.Mutex
	seenSrc, seenPool := map[int64]bool{}, map[int64]bool{}
	var wg sync.WaitGroup
	for g := 0; g < 8; g++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := 0; i < 200; i++ {
				a, aok := src.Next()
				b, bok := pool.Next()
				mu.Lock()
				if aok {
					if seenSrc[a] {
						t.Errorf("source gave %d twice", a)
					}
					seenSrc[a] = true
				}
				if bok {
					if seenPool[b] {
						t.Errorf("pool gave %d twice", b)
					}
					seenPool[b] = true
				}
				mu.Unlock()
			}
		}()
	}
	wg.Wait()
	if len(seenSrc) != 500 || len(seenPool) != 500 || src.Issued() != 500 || pool.Consumed() != 500 {
		t.Fatalf("source %d pool %d issued %d consumed %d", len(seenSrc), len(seenPool), src.Issued(), pool.Consumed())
	}
	for id := range seenSrc {
		if id < 1000 || id >= 1500 {
			t.Fatalf("source id %d outside the range", id)
		}
	}
	if _, ok := src.Next(); ok {
		t.Error("the source went past Max")
	}
	if _, ok := pool.Next(); ok {
		t.Error("the pool went past N")
	}
	unlimited := &IDSource{Base: 5}
	for i := 0; i < 1000; i++ {
		if _, ok := unlimited.Next(); !ok {
			t.Fatal("an unlimited source ran out")
		}
	}
}

func TestSetupAndCleanupUsersOnTheFake(t *testing.T) {
	m := store.NewMemory(store.SystemClock{})
	const base, n = int64(5_000_000_000_000), int64(300)
	if err := SetupUsers(m, base, n, 8, nil); err != nil {
		t.Fatal(err)
	}
	if int64(m.UserCount()) != n {
		t.Fatalf("%d users", m.UserCount())
	}
	for _, id := range []int64{base, base + n/2, base + n - 1} {
		rec, err := m.GetUser(id)
		if err != nil || len(rec.Views) != 0 {
			t.Fatalf("user %d: %v, %d views", id, err, len(rec.Views))
		}
		if err := synth.ValidatePrefsStructure(rec.Prefs); err != nil {
			t.Fatalf("user %d: %v", id, err)
		}
	}
	if err := SetupUsers(m, base, 5, 2, nil); err == nil || !strings.Contains(err.Error(), "failed") {
		t.Errorf("creating users that exist must fail: %v", err)
	}
	if done, err := CleanupUsers(m, base, n, 8, nil); err != nil || done != n || m.UserCount() != 0 {
		t.Fatalf("cleanup: %d, %v, %d left", done, err, m.UserCount())
	}
	if done, err := CleanupUsers(m, base, n, 8, nil); err != nil || done != n {
		t.Errorf("deleting users that no longer exist is not an error: %d, %v", done, err)
	}
	if done, err := CleanupUsers(m, base, 0, 8, nil); err != nil || done != 0 {
		t.Errorf("nothing to clean: %d, %v", done, err)
	}
}

func decorated(m *store.Memory) (*Env, *metrics.Recorder) {
	rec := metrics.NewRecorder()
	ms := metrics.WrapStore(m, m, rec)
	return &Env{Svc: metrics.WrapService(service.New(ms, ms), rec), Users: ms}, rec
}

func TestCreateUserCreatesStandardUsersAboveTheLoadedOnes(t *testing.T) {
	m := store.NewMemory(store.SystemClock{})
	env, rec := decorated(m)
	env.CreateIDs = &IDSource{Base: RunIDBase(CreateIDBase, time.Now()), Max: 250}
	op, _ := Lookup("create_user")
	out, err := Run(op, env, rec, Options{Concurrency: 8, Duration: 2 * time.Second, Interval: 50 * time.Millisecond, Seed: 1})
	if err != nil {
		t.Fatal(err)
	}
	if out.EndedEarly == "" || !strings.Contains(out.EndedEarly, "used up") {
		t.Fatalf("the run must end when the ID cap is reached: %q", out.EndedEarly)
	}
	if out.Measured > time.Second {
		t.Errorf("measured %v: the window was not shortened", out.Measured)
	}
	c, _ := out.Snapshot.Op(metrics.OpCreateUser)
	if c.Count != 250 || c.OK != 250 || c.Errors() != 0 {
		t.Fatalf("create_user: %+v (the exhaustion signal must not count as a failed call)", c)
	}
	if m.UserCount() != 250 {
		t.Fatalf("%d users exist", m.UserCount())
	}
	for i := int64(0); i < 250; i++ {
		id := env.CreateIDs.Base + i
		rec, err := m.GetUser(id)
		if err != nil {
			t.Fatalf("user %d: %v", id, err)
		}
		if id < CreateIDBase || id >= model.ReservedIDBase || len(rec.Views) != 0 || synth.ValidatePrefsStructure(rec.Prefs) != nil {
			t.Fatalf("user %d: not a standard user in the create range", id)
		}
	}
	res := BuildResult(op, Meta{Op: "create_user", Opts: Options{Concurrency: 8, Duration: 2 * time.Second}}, out)
	if res.Run.EndedEarly == "" || !strings.Contains(strings.Join(res.Notes, "|"), "ended early") || !res.Verdict.Passed {
		t.Errorf("result: %q %v %+v", res.Run.EndedEarly, res.Notes, res.Verdict)
	}
	if done, err := CleanupUsers(m, env.CreateIDs.Base, env.CreateIDs.Issued(), 8, nil); err != nil || done != 250 || m.UserCount() != 0 {
		t.Errorf("cleanup: %d %v %d", done, err, m.UserCount())
	}
}

func TestDeleteUserDeletesTheUsersOfTheSetupPhase(t *testing.T) {
	m := store.NewMemory(store.SystemClock{})
	// 40 ordinary users that must not be touched
	for i := int64(0); i < 40; i++ {
		m.CreateUser(i, synth.Prefs(i))
	}
	const n = 400
	base := RunIDBase(DeleteIDBase, time.Now())
	if err := SetupUsers(m, base, n, 8, nil); err != nil {
		t.Fatal(err)
	}
	env, rec := decorated(m)
	env.DeletePool = &IDPool{Base: base, N: n}
	op, _ := Lookup("delete_user")
	out, err := Run(op, env, rec, Options{Concurrency: 8, Duration: 2 * time.Second, Interval: 50 * time.Millisecond, Seed: 1})
	if err != nil {
		t.Fatal(err)
	}
	d, _ := out.Snapshot.Op(metrics.OpDeleteUser)
	if out.EndedEarly == "" || d.Count != n || d.OK != n || d.Errors() != 0 {
		t.Fatalf("ended early %q, delete_user %+v", out.EndedEarly, d)
	}
	if m.UserCount() != 40 {
		t.Fatalf("%d users left, want the 40 ordinary ones", m.UserCount())
	}
	for i := int64(0); i < 40; i++ {
		if !m.HasUser(i) {
			t.Fatalf("user %d was deleted", i)
		}
	}
	if env.DeletePool.Consumed() != n {
		t.Errorf("consumed %d", env.DeletePool.Consumed())
	}
}

func TestPoolUsedUpDuringTheWarmupIsAnError(t *testing.T) {
	m := store.NewMemory(store.SystemClock{})
	env, rec := decorated(m)
	env.CreateIDs = &IDSource{Base: CreateIDBase, Max: 10}
	op, _ := Lookup("create_user")
	_, err := Run(op, env, rec, Options{Concurrency: 4, Warmup: 300 * time.Millisecond, Duration: time.Second, Seed: 1})
	if err == nil || !strings.Contains(err.Error(), "warmup") || !strings.Contains(err.Error(), "--pool-users") {
		t.Fatalf("err = %v", err)
	}
}

func TestNewOpsNeedTheirSetup(t *testing.T) {
	create, _ := Lookup("create_user")
	del, _ := Lookup("delete_user")
	rec := metrics.NewRecorder()
	if _, err := Run(create, &Env{}, rec, short(1)); err == nil {
		t.Error("create_user without a source of IDs was accepted")
	}
	if _, err := Run(del, &Env{}, rec, short(1)); err == nil {
		t.Error("delete_user without a setup pool was accepted")
	}
	if _, err := Run(del, &Env{DeletePool: &IDPool{N: 0}}, rec, short(1)); err == nil {
		t.Error("an empty pool was accepted")
	}
}

// In an open loop a used-up pool is not a silent early end: it is a failed call.
func TestOpenLoopCountsAnExhaustedPoolAsFailures(t *testing.T) {
	m := store.NewMemory(store.SystemClock{})
	env, rec := decorated(m)
	env.CreateIDs = &IDSource{Base: CreateIDBase, Max: 20}
	op, _ := Lookup("create_user")
	o := openOpts(0, 400*time.Millisecond)
	out, err := RunOpen([]Stream{{Name: "create_user", Op: op, Rate: 500}}, env, rec, o)
	if err != nil {
		t.Fatal(err)
	}
	res := BuildOpenResult(Op{Name: "create_user", Primary: "create_user"}, Meta{Op: "create_user", OpenOpts: o}, out)
	s := res.OpenLoop.Streams[0]
	if s.OK != 20 || s.Other == 0 || res.Verdict.Passed || !errors.Is(ErrExhausted, ErrExhausted) {
		t.Fatalf("%+v %+v", s, res.Verdict)
	}
}
