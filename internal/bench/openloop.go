package bench

import (
	"errors"
	"fmt"
	"io"
	"math/rand"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/hirshberg-asaf/aerospike/internal/metrics"
)

// Open-loop (fixed-rate) benchmarking.
//
// A closed-loop run starts the next request when the previous one finishes, so
// when the system slows down the offered load slows down with it and the queueing
// delay is never measured (coordinated omission). An open-loop run issues requests
// ON A SCHEDULE: slot i of a stream with rate R is due at start + i/R, whatever
// happened to the earlier requests. The latency of a request is measured from its
// SCHEDULED start, so the time it spent waiting to be issued counts.
//
// One dispatcher goroutine per stream walks the schedule, and every request runs
// in its own goroutine, so a slow request never delays the following ones. If a
// stream's dispatcher is late (a timer overshoots, the machine stalls) it issues
// every slot that is due, at once, and each of those slots carries its lateness in
// its latency. A slot is
//   - late     if it was issued more than LateAfter after its schedule, and
//   - dropped  if it could not be issued at all because MaxInflight requests were
//     already in flight (the client protects itself; the slot counts as not served).

// Stream is one request stream of an open-loop run.
type Stream struct {
	Name string  // label in the result (for a mixed run: read, add_view, set_pref)
	Op   Op      // the plain operation to run, which must have a Run function
	Rate float64 // target requests per second
}

// OpenOptions configure an open-loop run. The run lasts Warmup + Duration; only the
// slots scheduled inside the Duration are measured.
type OpenOptions struct {
	Duration, Warmup time.Duration
	Interval         time.Duration // interval statistics, default 5s
	MaxInflight      int           // requests in flight at once, over all streams
	LateAfter        time.Duration // a slot issued later than this after its schedule is late (default 1ms)
	DrainTimeout     time.Duration // how long to wait for requests still in flight at the end (default 10s)
	Seed             int64
	Progress         io.Writer
}

// StreamOutcome is the raw outcome of one stream, counted over the slots scheduled
// in the measured window.
type StreamOutcome struct {
	Name       string
	OpName     string
	TargetRate float64
	Scheduled  int64 // slots whose scheduled time is inside the window
	Issued     int64
	Dropped    int64
	Late       int64
	// Completions of the issued slots, from the scheduled start (the headline
	// latency), from the actual start (service time) and the issue delay.
	FromSchedule metrics.OpSnapshot
	Service      metrics.OpSnapshot
	IssueDelay   metrics.OpSnapshot
	Intervals    []Interval
}

// OpenOutcome is the raw outcome of an open-loop run.
type OpenOutcome struct {
	StartUTC, EndUTC time.Time
	Measured         time.Duration
	Streams          []StreamOutcome
	Steps            metrics.Snapshot // the decorators' per-step service times (measured window)
	Intervals        []Interval       // all streams together: total completions per second, the worst stream's p99
	Host             *HostCPU
	CPU              time.Duration
	CPUUtilization   float64
	TotalIssued      int64 // including warmup
	StillInFlight    int64 // requests that had not finished when the drain timeout expired
	MaxInflight      int
	LateAfter        time.Duration
}

type streamState struct {
	def Stream
	// rec holds the window-only statistics under the names "scheduled", "service"
	// and "issue_delay"; ivl holds every completion of the current interval.
	rec, ivl                         *metrics.Recorder
	scheduled, issued, dropped, late atomic.Int64
}

// ResolveStreams builds the streams of an operation. A mixed operation has one
// stream per StreamSpec, at rates[Name] (the spec's default if absent); a plain
// operation has one stream at rates[op.Name].
func ResolveStreams(op Op, rates map[string]float64) ([]Stream, error) {
	if len(op.Streams) == 0 {
		r := rates[op.Name]
		if r <= 0 {
			return nil, fmt.Errorf("bench: %s needs a positive request rate", op.Name)
		}
		return []Stream{{Name: op.Name, Op: op, Rate: r}}, nil
	}
	var out []Stream
	for _, sp := range op.Streams {
		sub, ok := Lookup(sp.Op)
		if !ok || sub.Run == nil {
			return nil, fmt.Errorf("bench: %s: stream %s refers to the unusable operation %q", op.Name, sp.Name, sp.Op)
		}
		r, set := rates[sp.Name]
		if !set {
			r = sp.DefaultRate
		}
		if sp.Optional && r == 0 {
			continue // an optional stream that was not asked for
		}
		if r <= 0 {
			return nil, fmt.Errorf("bench: stream %s needs a positive request rate (--%s)", sp.Name, sp.Flag)
		}
		out = append(out, Stream{Name: sp.Name, Op: sub, Rate: r})
	}
	return out, nil
}

// RunOpen runs the streams for Warmup + Duration. rec is the recorder the
// decorators in env feed; it is reset when the warmup ends, like in Run.
func RunOpen(streams []Stream, env *Env, rec *metrics.Recorder, opts OpenOptions) (*OpenOutcome, error) {
	if len(streams) == 0 || opts.Duration <= 0 || opts.Warmup < 0 {
		return nil, errors.New("bench: open loop needs at least one stream, a positive duration and a non-negative warmup")
	}
	if opts.MaxInflight <= 0 {
		return nil, errors.New("bench: --max-inflight must be positive")
	}
	if opts.Interval <= 0 {
		opts.Interval = 5 * time.Second
	}
	if opts.LateAfter <= 0 {
		opts.LateAfter = time.Millisecond
	}
	if opts.DrainTimeout <= 0 {
		opts.DrainTimeout = 10 * time.Second
	}
	for _, s := range streams {
		if s.Rate <= 0 || s.Op.Run == nil {
			return nil, fmt.Errorf("bench: stream %s needs a positive rate and an operation with a Run function", s.Name)
		}
		if s.Op.Check != nil {
			if err := s.Op.Check(env); err != nil {
				return nil, fmt.Errorf("bench: %s: %w", s.Name, err)
			}
		}
	}

	states := make([]*streamState, len(streams))
	for i, s := range streams {
		states[i] = &streamState{def: s, rec: metrics.NewRecorder(), ivl: metrics.NewRecorder()}
	}
	// Workers carry the random generators; a request takes one from the pool for
	// its duration, so no generator is ever used by two requests at once. The IDs
	// are uniform and seeded, but which request gets which generator depends on
	// scheduling, so a run is not reproducible request by request.
	var workerSeq atomic.Int64
	pool := sync.Pool{New: func() any {
		n := workerSeq.Add(1)
		return &Worker{ID: int(n), Env: env, Rng: rand.New(rand.NewSource(opts.Seed*1_000_003 + n))}
	}}

	start := time.Now()
	windowStart := start.Add(opts.Warmup)
	windowEnd := windowStart.Add(opts.Duration)

	var inflight, totalIssued atomic.Int64
	var reqWG, dispWG sync.WaitGroup
	begin := make(chan struct{}) // the dispatchers wait here until the measurement has been set up

	dispatch := func(st *streamState) {
		defer dispWG.Done()
		<-begin
		for i := int64(0); ; i++ {
			sched := start.Add(time.Duration(float64(i) * 1e9 / st.def.Rate))
			if !sched.Before(windowEnd) {
				return
			}
			if wait := time.Until(sched); wait > 0 {
				time.Sleep(wait)
			}
			inWindow := !sched.Before(windowStart)
			if inWindow {
				st.scheduled.Add(1)
			}
			if inflight.Add(1) > int64(opts.MaxInflight) {
				inflight.Add(-1)
				if inWindow {
					st.dropped.Add(1)
				}
				continue
			}
			issuedAt := time.Now()
			delay := issuedAt.Sub(sched)
			if inWindow {
				st.issued.Add(1)
				if delay > opts.LateAfter {
					st.late.Add(1)
				}
			}
			totalIssued.Add(1)
			reqWG.Add(1)
			go func() {
				w := pool.Get().(*Worker)
				err := st.def.Op.Run(w)
				done := time.Now()
				pool.Put(w)
				inflight.Add(-1)
				st.ivl.Record("x", done.Sub(sched), err)
				if inWindow {
					st.rec.Record("scheduled", done.Sub(sched), err)
					st.rec.Record("service", done.Sub(issuedAt), err)
					st.rec.Record("issue_delay", delay, nil)
				}
				reqWG.Done()
			}()
		}
	}
	for _, st := range states {
		dispWG.Add(1)
		go dispatch(st)
	}

	out := &OpenOutcome{StartUTC: start.UTC(), MaxInflight: opts.MaxInflight, LateAfter: opts.LateAfter}
	out.Streams = make([]StreamOutcome, len(states))
	phase := "warmup"
	tick := time.NewTicker(opts.Interval)
	defer tick.Stop()
	lastEmit := start
	emit := func(label string) {
		el := time.Since(lastEmit)
		if el < time.Millisecond {
			return
		}
		lastEmit = time.Now()
		at := time.Since(start).Seconds()
		var line strings.Builder
		agg := Interval{AtSec: at, LengthSec: el.Seconds(), Phase: label}
		for i, st := range states {
			o, _ := st.ivl.Snapshot(true).Op("x")
			iv := Interval{AtSec: at, LengthSec: el.Seconds(), Phase: label, Calls: o.Count,
				OpsPerSec: float64(o.Count) / el.Seconds(), P99US: o.P99, Errors: o.Errors()}
			out.Streams[i].Intervals = append(out.Streams[i].Intervals, iv)
			agg.Calls += o.Count
			agg.OpsPerSec += iv.OpsPerSec
			agg.Errors += o.Errors()
			agg.P99US = max(agg.P99US, o.P99)
			fmt.Fprintf(&line, " %s=%.0f/s p99=%dus", st.def.Name, iv.OpsPerSec, o.P99)
		}
		out.Intervals = append(out.Intervals, agg)
		if opts.Progress != nil {
			var drop, late int64
			for _, st := range states {
				drop += st.dropped.Load()
				late += st.late.Load()
			}
			fmt.Fprintf(opts.Progress, "[%-7s %6.1fs]%s errors=%d dropped=%d late=%d inflight=%d\n",
				label, at, line.String(), agg.Errors, drop, late, inflight.Load())
		}
	}

	var cpu0 time.Duration
	var host *hostWindow
	beginMeasure := func() {
		if opts.Warmup > 0 {
			emit("warmup")
		}
		tick.Reset(opts.Interval)
		rec.Snapshot(true) // drop the warmup from the decorators' statistics
		cpu0 = processCPU()
		host = beginHost()
		phase = "measure"
	}
	var warmC <-chan time.Time
	if opts.Warmup > 0 {
		t := time.NewTimer(opts.Warmup)
		defer t.Stop()
		warmC = t.C
	} else {
		beginMeasure()
	}
	endT := time.NewTimer(opts.Warmup + opts.Duration)
	defer endT.Stop()
	close(begin) // with no warmup the measurement has just begun: no request may be issued before it

	var cpu1 time.Duration
loop:
	for {
		select {
		case <-tick.C:
			emit(phase)
		case <-warmC:
			beginMeasure()
		case <-endT.C:
			cpu1 = processCPU()
			out.Host = host.End()
			emit(phase)
			break loop
		}
	}

	// The dispatchers finish by themselves once every slot before windowEnd has been
	// handled (a late dispatcher still issues its due slots). Then wait for the
	// requests still in flight, up to the drain timeout.
	dispWG.Wait()
	drained := make(chan struct{})
	go func() { reqWG.Wait(); close(drained) }()
	select {
	case <-drained:
	case <-time.After(opts.DrainTimeout):
		out.StillInFlight = inflight.Load()
	}

	out.EndUTC = time.Now().UTC()
	out.Measured = opts.Duration
	out.Steps = rec.Snapshot(false)
	out.CPU = cpu1 - cpu0
	out.CPUUtilization = cpuUtilization(out.CPU, opts.Duration)
	out.TotalIssued = totalIssued.Load()
	for i, st := range states {
		snap := st.rec.Snapshot(false)
		so := &out.Streams[i]
		so.Name, so.OpName, so.TargetRate = st.def.Name, st.def.Op.Name, st.def.Rate
		so.Scheduled, so.Issued, so.Dropped, so.Late = st.scheduled.Load(), st.issued.Load(), st.dropped.Load(), st.late.Load()
		so.FromSchedule, _ = snap.Op("scheduled")
		so.Service, _ = snap.Op("service")
		so.IssueDelay, _ = snap.Op("issue_delay")
	}
	return out, nil
}
