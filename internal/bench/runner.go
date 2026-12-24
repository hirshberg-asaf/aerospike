package bench

import (
	"errors"
	"fmt"
	"io"
	"math/rand"
	"sync"
	"sync/atomic"
	"time"

	"github.com/hirshberg-asaf/aerospike/internal/metrics"
)

// Options of one run. The run lasts Warmup + Duration; only Duration is measured.
type Options struct {
	Concurrency int
	Duration    time.Duration // measured time
	Warmup      time.Duration // not recorded
	Interval    time.Duration // interval statistics, default 5s
	Seed        int64
	Progress    io.Writer // interval lines (stderr); nil disables
}

// Interval is one interval of the time series.
type Interval struct {
	AtSec     float64 `json:"at_sec"`     // end of the interval, seconds since the run started
	LengthSec float64 `json:"length_sec"` // its length; the warmup's and the last one may be shorter than the interval setting
	Phase     string  `json:"phase"`      // "warmup" or "measure"
	Calls     int64   `json:"calls"`
	OpsPerSec float64 `json:"ops_per_sec"`
	P99US     int64   `json:"p99_us"`
	Errors    int64   `json:"errors"`
}

// Outcome is the raw outcome of a run, before it is turned into the result file.
type Outcome struct {
	StartUTC, EndUTC time.Time
	Measured         time.Duration
	Snapshot         metrics.Snapshot // the measured window only
	Intervals        []Interval
	Host             *HostCPU      // whole-machine CPU during the measured window (/proc/stat), nil where unavailable
	EndedEarly       string        // why the measured window is shorter than requested (the ID pool ran out); empty normally
	CPU              time.Duration // process CPU during the measured window
	CPUUtilization   float64
	TotalCalls       int64 // including warmup
}

// Run drives op with Concurrency closed-loop workers (one outstanding call each).
// rec is the recorder the decorators in env feed; Run resets it when the warmup
// ends, so the snapshot in the Outcome covers only the measured window.
func Run(op Op, env *Env, rec *metrics.Recorder, opts Options) (*Outcome, error) {
	if opts.Concurrency <= 0 || opts.Duration <= 0 || opts.Warmup < 0 {
		return nil, errors.New("bench: concurrency and duration must be positive, warmup non-negative")
	}
	if opts.Interval <= 0 {
		opts.Interval = 5 * time.Second
	}
	if op.Run == nil {
		return nil, fmt.Errorf("bench: %s runs only open loop (use a request rate)", op.Name)
	}
	if op.Check != nil {
		if err := op.Check(env); err != nil {
			return nil, fmt.Errorf("bench: %s: %w", op.Name, err)
		}
	}

	ivl := metrics.NewRecorder() // per-interval statistics of the whole call, reset on every tick
	var stop atomic.Bool
	exhausted := make(chan struct{}) // closed when an operation reports that its ID pool is used up
	var exhaustedOnce sync.Once
	begin := make(chan struct{}) // the workers wait here until the measurement has been set up
	var total atomic.Int64
	var wg sync.WaitGroup
	start := time.Now()
	for i := 0; i < opts.Concurrency; i++ {
		w := &Worker{ID: i, Env: env, Rng: rand.New(rand.NewSource(opts.Seed*1_000_003 + int64(i)))}
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-begin
			for !stop.Load() {
				t0 := time.Now()
				err := op.Run(w)
				if errors.Is(err, ErrExhausted) { // not a failed call: the run ends early
					exhaustedOnce.Do(func() { close(exhausted) })
					return
				}
				ivl.Record(op.Name, time.Since(t0), err)
				total.Add(1)
			}
		}()
	}

	out := &Outcome{StartUTC: start.UTC()}
	phase := "warmup"
	tick := time.NewTicker(opts.Interval)
	defer tick.Stop()
	lastEmit := start
	// emit closes the current interval under the given phase label. Only an interval
	// shorter than 1 ms is skipped (its rate would be meaningless); shorter-than-normal
	// intervals, such as the last one, are kept and say how long they are (LengthSec).
	emit := func(label string) {
		if time.Since(lastEmit) < time.Millisecond {
			return
		}
		lastEmit = time.Now()
		s := ivl.Snapshot(true)
		o, _ := s.Op(op.Name)
		iv := Interval{
			AtSec: time.Since(start).Seconds(), LengthSec: s.Elapsed.Seconds(), Phase: label, Calls: o.Count,
			OpsPerSec: float64(o.Count) / s.Elapsed.Seconds(), P99US: o.P99, Errors: o.Errors(),
		}
		out.Intervals = append(out.Intervals, iv)
		if opts.Progress != nil {
			fmt.Fprintf(opts.Progress, "[%-7s %6.1fs] ops/s=%.0f p99=%dus errors=%d\n", iv.Phase, iv.AtSec, iv.OpsPerSec, iv.P99US, iv.Errors)
		}
	}
	var cpu0 time.Duration
	var measureStart time.Time
	var host *hostWindow
	beginMeasure := func() {
		if opts.Warmup > 0 {
			emit("warmup") // close the (possibly partial) warmup interval, so no interval mixes the two phases
		}
		tick.Reset(opts.Interval) // measured intervals start exactly where the measured window starts
		rec.Snapshot(true)        // drop the warmup from the cumulative statistics
		cpu0 = processCPU()
		host = beginHost()
		measureStart = time.Now()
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
	close(begin) // with no warmup the measurement has just begun: nothing may run before it

	var measureEnd time.Time
	var cpu1 time.Duration
loop:
	for {
		select {
		case <-tick.C:
			emit(phase)
		case <-warmC:
			beginMeasure()
		case <-endT.C:
			measureEnd = time.Now()
			cpu1 = processCPU()
			out.Host = host.End()
			emit(phase) // the last interval: the final tick and the end of the run often coincide
			break loop
		case <-exhausted:
			if phase == "warmup" {
				stop.Store(true)
				wg.Wait()
				return nil, fmt.Errorf("bench: %s: the user ID pool was used up during the warmup, after %.1fs; use a larger --pool-users or a shorter --warmup", op.Name, time.Since(start).Seconds())
			}
			measureEnd = time.Now()
			cpu1 = processCPU()
			out.Host = host.End()
			emit(phase)
			out.EndedEarly = fmt.Sprintf("the user ID pool was used up after %.1fs of the %.1fs measured window requested; the window is shortened to what was measured",
				measureEnd.Sub(measureStart).Seconds(), opts.Duration.Seconds())
			break loop
		}
	}
	stop.Store(true)
	wg.Wait()

	out.EndUTC = time.Now().UTC()
	out.Measured = measureEnd.Sub(measureStart)
	out.Snapshot = rec.Snapshot(false)
	out.CPU = cpu1 - cpu0
	out.CPUUtilization = cpuUtilization(out.CPU, out.Measured)
	out.TotalCalls = total.Load()
	return out, nil
}
