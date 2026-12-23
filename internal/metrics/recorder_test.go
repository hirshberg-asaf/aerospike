package metrics

import (
	"errors"
	"fmt"
	"sync"
	"testing"
	"time"

	as "github.com/aerospike/aerospike-client-go/v8"

	"github.com/hirshberg-asaf/aerospike/internal/model"
)

func TestClassify(t *testing.T) {
	cases := []struct {
		name string
		err  error
		want string
	}{
		{"nil", nil, ClassOK},
		{"user not found", model.ErrUserNotFound, ClassNotFound},
		{"wrapped user not found", fmt.Errorf("x: %w", model.ErrUserNotFound), ClassNotFound},
		{"key not found sentinel", as.ErrKeyNotFound, ClassNotFound},
		{"timeout sentinel (a different client error type)", as.ErrTimeout, ClassTimeout},
		{"network timeout sentinel", as.ErrNetTimeout, ClassTimeout},
		{"wrapped timeout", fmt.Errorf("x: %w", as.ErrTimeout), ClassTimeout},
		{"pool exhausted", as.ErrConnectionPoolExhausted, ClassOther},
		{"user exists", model.ErrUserExists, ClassOther},
		{"plain error", errors.New("boom"), ClassOther},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := Classify(tc.err); got != tc.want {
				t.Fatalf("Classify = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestRecorderCountsAndPercentiles(t *testing.T) {
	r := NewRecorder()
	for i := 1; i <= 1000; i++ { // 1 ms .. 1000 ms in 1 ms steps
		r.Record("op", time.Duration(i)*time.Millisecond, nil)
	}
	r.Record("op", 5*time.Millisecond, as.ErrTimeout)
	r.Record("op", 5*time.Millisecond, model.ErrUserNotFound)
	r.Record("op", 5*time.Millisecond, errors.New("boom"))

	op, ok := r.Snapshot(false).Op("op")
	if !ok {
		t.Fatal("op missing from the snapshot")
	}
	if op.Count != 1003 || op.OK != 1000 || op.Timeout != 1 || op.NotFound != 1 || op.Other != 1 || op.Errors() != 3 {
		t.Fatalf("counts: %+v", op)
	}
	near := func(name string, got, want int64) {
		if d := got - want; d < -want/100 || d > want/100 { // within 1%
			t.Errorf("%s = %d us, want about %d", name, got, want)
		}
	}
	near("p50", op.P50, 500_000)
	near("p90", op.P90, 900_000)
	near("p99", op.P99, 990_000)
	near("max", op.Max, 1_000_000)
}

func TestRecorderClampsOutOfRangeValues(t *testing.T) {
	r := NewRecorder()
	r.Record("op", 0, nil)           // below the 1 us floor
	r.Record("op", time.Minute, nil) // above the 10 s ceiling
	op, _ := r.Snapshot(false).Op("op")
	if op.Count != 2 || op.Max < 9_000_000 || op.Max > 10_100_000 {
		t.Fatalf("%+v", op)
	}
}

func TestSnapshotReset(t *testing.T) {
	r := NewRecorder()
	r.Record("op", time.Millisecond, nil)
	r.Record("op", time.Millisecond, as.ErrTimeout)
	first := r.Snapshot(true)
	if op, _ := first.Op("op"); op.Count != 2 || op.OK != 1 || op.Timeout != 1 {
		t.Fatalf("first: %+v", op)
	}
	if op, _ := r.Snapshot(false).Op("op"); op.Count != 0 || op.OK != 0 || op.Timeout != 0 {
		t.Fatalf("after reset: %+v", op)
	}
	r.Record("op", time.Millisecond, nil)
	if op, _ := r.Snapshot(false).Op("op"); op.Count != 1 {
		t.Fatalf("interval after reset: %+v", op)
	}
}

func TestRecorderIsSafeForConcurrentUse(t *testing.T) {
	r := NewRecorder()
	var wg sync.WaitGroup
	for g := 0; g < 8; g++ {
		wg.Add(1)
		go func(g int) {
			defer wg.Done()
			for i := 0; i < 2000; i++ {
				r.Record(fmt.Sprintf("op%d", g%3), time.Duration(i)*time.Microsecond, nil)
				if i%500 == 0 {
					r.Snapshot(false)
				}
			}
		}(g)
	}
	wg.Wait()
	var total int64
	for _, o := range r.Snapshot(false).Ops {
		total += o.Count
	}
	if total != 8*2000 {
		t.Fatalf("recorded %d calls, want %d", total, 8*2000)
	}
}

func TestFormatTableHasEveryOperation(t *testing.T) {
	r := NewRecorder()
	r.Record("b_op", time.Millisecond, nil)
	r.Record("a_op", time.Millisecond, model.ErrUserNotFound)
	out := FormatTable(r.Snapshot(false))
	for _, want := range []string{"operation", "a_op", "b_op", "not_found", "p99.9(us)"} {
		if !contains(out, want) {
			t.Errorf("table lacks %q:\n%s", want, out)
		}
	}
}

func contains(s, sub string) bool {
	for i := 0; i+len(sub) <= len(s); i++ {
		if s[i:i+len(sub)] == sub {
			return true
		}
	}
	return false
}
