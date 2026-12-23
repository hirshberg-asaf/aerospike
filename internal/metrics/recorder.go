// Package metrics records per-operation latency and error counts.
package metrics

import (
	"errors"
	"sort"
	"sync"
	"sync/atomic"
	"time"

	"github.com/HdrHistogram/hdrhistogram-go"
	astypes "github.com/aerospike/aerospike-client-go/v8/types"

	"github.com/hirshberg-asaf/aerospike/internal/model"
	"github.com/hirshberg-asaf/aerospike/internal/store"
)

// Latency histogram range: 1 microsecond to 10 seconds, 3 significant digits.
const (
	minMicros = 1
	maxMicros = 10 * 1000 * 1000
	sigDigits = 3
)

// Error classes. not_found is expected in some tests (a missing user), so it is
// counted apart from real failures.
const (
	ClassOK       = "ok"
	ClassTimeout  = "timeout"
	ClassNotFound = "not_found"
	ClassOther    = "other"
)

// Classify maps an error to one of the classes. It goes by sentinel errors and
// result codes, never by message text.
func Classify(err error) string {
	switch {
	case err == nil:
		return ClassOK
	case errors.Is(err, model.ErrUserNotFound):
		return ClassNotFound
	}
	if rc, ok := store.ResultCode(err); ok {
		switch rc {
		case astypes.TIMEOUT:
			return ClassTimeout
		case astypes.KEY_NOT_FOUND_ERROR:
			return ClassNotFound
		}
	}
	return ClassOther
}

type opStats struct {
	mu                           sync.Mutex // guards h
	h                            *hdrhistogram.Histogram
	ok, timeout, notFound, other atomic.Int64
}

// Recorder keeps one histogram per operation name plus atomic counters. The
// histogram holds the latency of EVERY call, successful or not, so that
// timeouts show up in the tail; errors are counted by class as well. One mutex
// per operation is enough at the rates of phase 1 (per-worker sharding is a
// later optimization).
type Recorder struct {
	mu    sync.RWMutex
	ops   map[string]*opStats
	since time.Time
}

func NewRecorder() *Recorder {
	return &Recorder{ops: map[string]*opStats{}, since: time.Now()}
}

func (r *Recorder) op(name string) *opStats {
	r.mu.RLock()
	o := r.ops[name]
	r.mu.RUnlock()
	if o != nil {
		return o
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if o = r.ops[name]; o == nil {
		o = &opStats{h: hdrhistogram.New(minMicros, maxMicros, sigDigits)}
		r.ops[name] = o
	}
	return o
}

// Record adds one call of operation name that took d and returned err.
func (r *Recorder) Record(name string, d time.Duration, err error) {
	o := r.op(name)
	us := d.Microseconds()
	if us < minMicros {
		us = minMicros
	}
	if us > maxMicros {
		us = maxMicros
	}
	o.mu.Lock()
	o.h.RecordValue(us)
	o.mu.Unlock()
	switch Classify(err) {
	case ClassOK:
		o.ok.Add(1)
	case ClassTimeout:
		o.timeout.Add(1)
	case ClassNotFound:
		o.notFound.Add(1)
	default:
		o.other.Add(1)
	}
}

// OpSnapshot is the statistics of one operation, latencies in microseconds.
type OpSnapshot struct {
	Name     string `json:"name"`
	Count    int64  `json:"count"`
	OK       int64  `json:"ok"`
	Timeout  int64  `json:"timeout"`
	NotFound int64  `json:"not_found"`
	Other    int64  `json:"other"`
	P50      int64  `json:"p50_us"`
	P90      int64  `json:"p90_us"`
	P99      int64  `json:"p99_us"`
	P999     int64  `json:"p99_9_us"`
	Max      int64  `json:"max_us"`
}

// Errors is the number of calls that did not return ok.
func (s OpSnapshot) Errors() int64 { return s.Timeout + s.NotFound + s.Other }

// Snapshot is a point-in-time copy of all operations, sorted by name.
type Snapshot struct {
	Ops     []OpSnapshot  `json:"ops"`
	Elapsed time.Duration `json:"elapsed_ns"` // since creation or the last reset
}

// Op returns the snapshot of one operation, if it was recorded.
func (s Snapshot) Op(name string) (OpSnapshot, bool) {
	for _, o := range s.Ops {
		if o.Name == name {
			return o, true
		}
	}
	return OpSnapshot{}, false
}

// Snapshot copies the statistics. With reset=true the histograms and counters
// are cleared afterwards, so the next snapshot covers only the interval since.
func (r *Recorder) Snapshot(reset bool) Snapshot {
	r.mu.RLock()
	names := make([]string, 0, len(r.ops))
	for n := range r.ops {
		names = append(names, n)
	}
	r.mu.RUnlock()
	sort.Strings(names)

	snap := Snapshot{Elapsed: time.Since(r.since)}
	for _, n := range names {
		o := r.op(n)
		o.mu.Lock()
		s := OpSnapshot{
			Name: n, Count: o.h.TotalCount(),
			P50: o.h.ValueAtQuantile(50), P90: o.h.ValueAtQuantile(90),
			P99: o.h.ValueAtQuantile(99), P999: o.h.ValueAtQuantile(99.9), Max: o.h.Max(),
		}
		if reset {
			o.h.Reset()
		}
		o.mu.Unlock()
		if reset {
			s.OK, s.Timeout, s.NotFound, s.Other = o.ok.Swap(0), o.timeout.Swap(0), o.notFound.Swap(0), o.other.Swap(0)
		} else {
			s.OK, s.Timeout, s.NotFound, s.Other = o.ok.Load(), o.timeout.Load(), o.notFound.Load(), o.other.Load()
		}
		snap.Ops = append(snap.Ops, s)
	}
	if reset {
		r.mu.Lock()
		r.since = time.Now()
		r.mu.Unlock()
	}
	return snap
}
