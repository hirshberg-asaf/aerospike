package bench

import (
	"fmt"
	"runtime"
	"strings"
	"time"

	"github.com/hirshberg-asaf/aerospike/internal/metrics"
)

// RateThreshold: in an open-loop run every stream must achieve at least this
// fraction of its target rate (successful completions per second), or the run fails.
const RateThreshold = 0.95

// OpenLoopResult is the open_loop section of the result file.
type OpenLoopResult struct {
	MaxInflight   int     `json:"max_inflight"`
	LateAfterUS   int64   `json:"late_after_us"` // a slot issued later than this after its schedule is "late"
	RateThreshold float64 `json:"rate_threshold"`
	StillInFlight int64   `json:"still_in_flight_after_drain"`
	// Saturated is true when any slot was dropped: at some moment more than MaxInflight
	// requests were in flight at once, so the system, the network or the client was not
	// keeping up. It is a warning only; it does not change the verdict.
	Saturated    bool           `json:"saturated"`
	DroppedTotal int64          `json:"dropped_slots_total"`
	LateTotal    int64          `json:"late_slots_total"`
	Streams      []StreamResult `json:"streams"`
}

// StreamResult is one stream. Counts are over the slots SCHEDULED inside the measured window.
type StreamResult struct {
	Name           string  `json:"name"`
	Op             string  `json:"op"`
	TargetPerSec   float64 `json:"target_per_sec"`
	IssuedPerSec   float64 `json:"issued_per_sec"`
	AchievedPerSec float64 `json:"achieved_ok_per_sec"`
	FractionTarget float64 `json:"fraction_of_target"`
	ScheduledSlots int64   `json:"scheduled_slots"`
	Issued         int64   `json:"issued"`
	Dropped        int64   `json:"dropped_slots"`
	Saturated      bool    `json:"saturated"` // this stream had dropped slots
	Late           int64   `json:"late_slots"`
	Calls          int64   `json:"calls"` // completions of the issued slots
	OK             int64   `json:"ok"`
	Timeout        int64   `json:"timeout"`
	NotFound       int64   `json:"not_found"`
	Other          int64   `json:"other"`
	ErrorRate      float64 `json:"error_rate"`
	// The headline latency is measured from the SCHEDULED start of each request, so
	// the time spent waiting to be issued counts (no coordinated omission). The
	// service time starts when the request was actually issued, and the issue delay
	// is the difference: how late the load generator itself was.
	FromScheduledStart metrics.OpSnapshot `json:"latency_from_scheduled_start_us"`
	ServiceTime        metrics.OpSnapshot `json:"service_time_us"`
	IssueDelay         metrics.OpSnapshot `json:"issue_delay_us"`
	Intervals          []Interval         `json:"intervals"`
}

// BuildOpenResult turns an OpenOutcome into the result structure and decides the
// verdict: every stream at 95% of its target or better, and at most 1% of all
// calls failed.
func BuildOpenResult(op Op, m Meta, o *OpenOutcome) *Result {
	secs := o.Measured.Seconds()
	ol := &OpenLoopResult{
		MaxInflight: o.MaxInflight, LateAfterUS: o.LateAfter.Microseconds(),
		RateThreshold: RateThreshold, StillInFlight: o.StillInFlight,
	}
	var calls, ok, timeout, notFound, other int64
	var checks []RateCheck
	var failures []string
	for _, s := range o.Streams {
		sr := StreamResult{
			Name: s.Name, Op: s.OpName, TargetPerSec: s.TargetRate,
			ScheduledSlots: s.Scheduled, Issued: s.Issued, Dropped: s.Dropped, Late: s.Late,
			Calls: s.FromSchedule.Count, OK: s.FromSchedule.OK, Timeout: s.FromSchedule.Timeout,
			NotFound: s.FromSchedule.NotFound, Other: s.FromSchedule.Other,
			FromScheduledStart: s.FromSchedule, ServiceTime: s.Service, IssueDelay: s.IssueDelay,
			Intervals: s.Intervals,
		}
		sr.FromScheduledStart.Name, sr.ServiceTime.Name, sr.IssueDelay.Name = "from_scheduled_start", "service_time", "issue_delay"
		if secs > 0 {
			sr.IssuedPerSec = float64(s.Issued) / secs
			sr.AchievedPerSec = float64(sr.OK) / secs
		}
		if s.TargetRate > 0 {
			sr.FractionTarget = sr.AchievedPerSec / s.TargetRate
		}
		if sr.Calls > 0 {
			sr.ErrorRate = float64(sr.Calls-sr.OK) / float64(sr.Calls)
		}
		sr.Saturated = s.Dropped > 0
		ol.Streams = append(ol.Streams, sr)
		ol.DroppedTotal += s.Dropped
		ol.LateTotal += s.Late
		calls += sr.Calls
		ok += sr.OK
		timeout += sr.Timeout
		notFound += sr.NotFound
		other += sr.Other

		passed := sr.FractionTarget >= RateThreshold
		checks = append(checks, RateCheck{Stream: s.Name, Target: s.TargetRate, Achieved: sr.AchievedPerSec, Fraction: sr.FractionTarget, Passed: passed})
		if !passed {
			f := fmt.Sprintf("stream %s achieved %.0f/s of the %.0f/s target (%.1f%%), below the %.0f%% required",
				s.Name, sr.AchievedPerSec, s.TargetRate, 100*sr.FractionTarget, 100*RateThreshold)
			if s.Dropped > 0 {
				f += fmt.Sprintf("; %d slots were dropped because %d requests were already in flight", s.Dropped, o.MaxInflight)
			}
			if sr.Calls > sr.OK {
				f += fmt.Sprintf("; %d of %d calls failed", sr.Calls-sr.OK, sr.Calls)
			}
			failures = append(failures, f)
		}
	}

	ol.Saturated = ol.DroppedTotal > 0
	r := &Result{
		Schema: 1,
		Run: RunInfo{
			Op: m.Op, Mode: "open_loop", Concurrency: 0,
			DurationSec: m.OpenOpts.Duration.Seconds(), WarmupSec: m.OpenOpts.Warmup.Seconds(), MeasuredSec: secs,
			StartUTC: o.StartUTC.Format(time.RFC3339), EndUTC: o.EndUTC.Format(time.RFC3339), Seed: m.OpenOpts.Seed,
			GitCommit: m.GitCommit, GoVersion: runtime.Version(), GoMaxProcs: runtime.GOMAXPROCS(0), NumCPU: runtime.NumCPU(), Nproc: nproc(),
		},
		Dataset: m.Dataset, Policies: m.Policies, Config: m.ConfigRedacted,
		Latency:   o.Steps.Ops,
		Intervals: o.Intervals,
		Notes:     m.Notes,
		OpenLoop:  ol,
		HostCPU:   o.Host,
		ClientSaturation: Saturation{
			CPUSeconds: o.CPU.Seconds(), CPUUtilization: o.CPUUtilization, Cores: runtime.NumCPU(),
		},
	}
	if m.ReadWithTags != nil {
		r.Run.ReadTags = m.ReadWithTags
	}
	if w := ol.SaturationWarning(); w != "" {
		r.Notes = append(r.Notes, w)
	}
	r.Throughput = Throughput{PrimaryMetric: op.Primary, Calls: calls, OK: ok, Timeout: timeout, NotFound: notFound, Other: other}
	if secs > 0 {
		r.Throughput.OKPerSec = float64(ok) / secs
		r.Throughput.CallsPerSec = float64(calls) / secs
	}

	v := Verdict{ErrorRateThreshold: ErrorRateThreshold, RateThreshold: RateThreshold, RateChecks: checks}
	if calls > 0 {
		v.ErrorRate = float64(calls-ok) / float64(calls)
		v.Exceeded = v.ErrorRate > ErrorRateThreshold
	}
	switch {
	case calls == 0:
		v.Exceeded = true
		failures = append(failures, "no calls were recorded in the measured window")
	case v.Exceeded:
		failures = append(failures, fmt.Sprintf("%d of %d calls failed (%.2f%%), more than the %.0f%% allowed", calls-ok, calls, 100*v.ErrorRate, 100*ErrorRateThreshold))
	}
	if o.StillInFlight > 0 {
		failures = append(failures, fmt.Sprintf("%d requests had not finished when the drain timeout expired", o.StillInFlight))
	}
	v.Passed = len(failures) == 0
	if v.Passed {
		v.Reason = fmt.Sprintf("every stream reached at least %.0f%% of its target and %d of %d calls failed (%.2f%%)", 100*RateThreshold, calls-ok, calls, 100*v.ErrorRate)
	} else {
		v.Reason = strings.Join(failures, "; ")
	}
	r.Verdict = v
	return r
}

// SaturationWarning is the WARNING line for a run in which slots were dropped, or ""
// if none were. It does not say the run failed: the pass/fail rule is separate.
func (ol *OpenLoopResult) SaturationWarning() string {
	if ol == nil || ol.DroppedTotal == 0 {
		return ""
	}
	var parts []string
	for _, s := range ol.Streams {
		if s.Dropped > 0 {
			parts = append(parts, fmt.Sprintf("%s %d", s.Name, s.Dropped))
		}
	}
	return fmt.Sprintf("WARNING: SATURATED: %d slots were dropped (%s) because %d requests were already in flight; at those moments the system, the network or this client was not keeping up. This does not change the pass/fail result; see open_loop.saturated and dropped_slots in the result file",
		ol.DroppedTotal, strings.Join(parts, ", "), ol.MaxInflight)
}
