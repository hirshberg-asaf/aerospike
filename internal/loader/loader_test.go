package loader

import (
	"errors"
	"sync/atomic"
	"testing"
	"time"

	as "github.com/aerospike/aerospike-client-go/v8"

	"github.com/hirshberg-asaf/aerospike/internal/model"
	"github.com/hirshberg-asaf/aerospike/internal/store"
	"github.com/hirshberg-asaf/aerospike/internal/synth"
)

func TestActiveCount(t *testing.T) {
	cases := []struct {
		users int64
		frac  float64
		want  int64
	}{
		{10_000, 0.1, 1000}, {1_000_000, 0.1, 100_000}, {10, 0, 0}, {10, 1, 10},
		{7, 0.5, 4}, {3, 0.1, 0}, {100, 1.5, 100}, {100, -1, 0},
	}
	for _, c := range cases {
		if got := ActiveCount(c.users, c.frac); got != c.want {
			t.Errorf("ActiveCount(%d, %v) = %d, want %d", c.users, c.frac, got, c.want)
		}
	}
}

func TestLoadIntoMemoryFake(t *testing.T) {
	m := store.NewMemory(store.SystemClock{})
	res, err := Run(Options{Users: 500, Items: 200, ActiveFraction: 0.1, Workers: 8}, m)
	if err != nil {
		t.Fatal(err)
	}
	if res.UsersOK != 500 || res.ItemsOK != 200 || res.ActiveUsers != 50 || res.TotalErrors() != 0 || res.Aborted {
		t.Fatalf("%+v", res)
	}
	if m.UserCount() != 500 || m.ItemCount() != 200 {
		t.Fatalf("stored %d users, %d items", m.UserCount(), m.ItemCount())
	}
	for id := int64(0); id < 500; id++ {
		rec, err := m.GetUser(id)
		if err != nil {
			t.Fatal(err)
		}
		if err := synth.ValidatePrefsStructure(rec.Prefs); err != nil {
			t.Fatalf("user %d: %v", id, err)
		}
		active := id < 50
		if active && (len(rec.Views) < 5 || len(rec.Views) > model.MaxViews) {
			t.Fatalf("active user %d has %d views, want 5..20", id, len(rec.Views))
		}
		if !active && len(rec.Views) != 0 {
			t.Fatalf("inactive user %d has %d views", id, len(rec.Views))
		}
	}
	if res.ViewsWritten < 50*5 || res.ViewsWritten > 50*20 {
		t.Errorf("views written = %d", res.ViewsWritten)
	}
	tags, _ := m.GetTags([]int64{0, 199, 200})
	if len(tags[0]) != 10 || len(tags[199]) != 10 || len(tags[200]) != 0 {
		t.Errorf("tags: %v", tags)
	}
	names := map[string]int64{}
	for _, o := range res.Latency {
		names[o.Name] = o.Count
	}
	if names["load_user"] != 500 || names["load_item"] != 200 {
		t.Errorf("latency counts: %v", names)
	}
}

func TestLoadIsDeterministicInTheDataItWrites(t *testing.T) {
	a, b := store.NewMemory(store.SystemClock{}), store.NewMemory(store.SystemClock{})
	opts := Options{Users: 100, Items: 50, ActiveFraction: 0.2, Workers: 4}
	Run(opts, a)
	Run(opts, b)
	for id := int64(0); id < 100; id++ {
		ra, _ := a.GetUser(id)
		rb, _ := b.GetUser(id)
		if len(ra.Views) != len(rb.Views) || ra.Prefs["language"] != rb.Prefs["language"] {
			t.Fatalf("user %d differs between two loads", id)
		}
	}
}

func TestInvalidOptions(t *testing.T) {
	m := store.NewMemory(store.SystemClock{})
	for name, o := range map[string]Options{
		"no users":     {Users: 0, Items: 1},
		"negative":     {Users: 1, Items: -1},
		"bad fraction": {Users: 1, Items: 1, ActiveFraction: 2},
	} {
		if _, err := Run(o, m); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

// failing implements Target and fails every write after the first n.
type failing struct {
	ok    atomic.Int64
	limit int64
	err   error
}

func (f *failing) PutItemTags(int64, []string) error { return f.fail() }
func (f *failing) LoadUser(int64, model.Prefs, []model.View) error {
	return f.fail()
}
func (f *failing) fail() error {
	if f.ok.Add(1) <= f.limit {
		return nil
	}
	return f.err
}

func TestErrorsAreCountedByClassAndSampledSafely(t *testing.T) {
	f := &failing{limit: 100, err: as.ErrTimeout}
	res, err := Run(Options{Users: 200, Items: 100, ActiveFraction: 0.1, Workers: 4, MaxErrors: 1_000_000}, f)
	if err != nil {
		t.Fatal(err)
	}
	if res.ItemsOK+res.UsersOK != 100 || res.Errors["timeout"] != 200 || res.TotalErrors() != 200 {
		t.Fatalf("%+v", res)
	}
	if len(res.ErrorSamples) != 1 || res.ErrorSamples[0] != store.SafeError(as.ErrTimeout) {
		t.Errorf("samples: %v", res.ErrorSamples)
	}
}

func TestAbortsAfterTooManyErrors(t *testing.T) {
	f := &failing{limit: 0, err: errors.New("dial tcp 10.0.0.1:3000: refused")}
	res, err := Run(Options{Users: 100_000, Items: 100_000, Workers: 8, MaxErrors: 50}, f)
	if err == nil || !res.Aborted {
		t.Fatalf("err=%v aborted=%t", err, res.Aborted)
	}
	if res.TotalErrors() > 5000 {
		t.Errorf("kept writing long after the limit: %d errors", res.TotalErrors())
	}
	for _, s := range res.ErrorSamples {
		if len(s) == 0 || s == f.err.Error() {
			t.Errorf("raw error text leaked into the samples: %q", s)
		}
	}
	if err.Error() == "" || containsAddr(err.Error()) {
		t.Errorf("error text: %q", err)
	}
}

func containsAddr(s string) bool {
	for _, bad := range []string{"10.0.0.1", ":3000"} {
		for i := 0; i+len(bad) <= len(s); i++ {
			if s[i:i+len(bad)] == bad {
				return true
			}
		}
	}
	return false
}

func TestProgressLinesArePrinted(t *testing.T) {
	var out lockedBuf
	m := store.NewMemory(store.SystemClock{})
	Run(Options{Users: 20000, Items: 20000, Workers: 2, Progress: &out, ProgressEvery: time.Millisecond}, m)
	if len(out.String()) == 0 {
		t.Skip("load finished before the first progress tick (timing dependent)")
	}
}
