package bench

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"github.com/hirshberg-asaf/aerospike/internal/metrics"
)

// ErrorRateThreshold: a run fails if more than this fraction of the calls of its
// primary operation did not succeed.
const ErrorRateThreshold = 0.01

// Result is the content of results/<op>-<utc-timestamp>.json. It contains no
// host addresses and no credentials: the configuration is the redacted string
// and the policies are numbers and flags only.
type Result struct {
	Schema           int                  `json:"schema"`
	Run              RunInfo              `json:"run"`
	Dataset          Dataset              `json:"dataset"`
	Policies         map[string]any       `json:"effective_client_policies"`
	Config           string               `json:"config_redacted"`
	Throughput       Throughput           `json:"throughput"`
	Latency          []metrics.OpSnapshot `json:"latency_us"`
	ClientSaturation Saturation           `json:"client_saturation"`
	Intervals        []Interval           `json:"intervals"`
	Verdict          Verdict              `json:"verdict"`
	// Additive fields, absent when not applicable (a closed-loop result has no
	// open_loop section; host_cpu is absent where /proc/stat cannot be read).
	OpenLoop *OpenLoopResult `json:"open_loop,omitempty"`
	HostCPU  *HostCPU        `json:"host_cpu,omitempty"`
	Notes    []string        `json:"notes,omitempty"`
}

type RunInfo struct {
	Op          string  `json:"op"`
	Mode        string  `json:"mode,omitempty"`           // "open_loop"; absent for closed-loop runs
	ReadTags    *bool   `json:"read_with_tags,omitempty"` // only for ops where it applies
	Concurrency int     `json:"concurrency"`
	DurationSec float64 `json:"duration_sec"`
	WarmupSec   float64 `json:"warmup_sec"`
	MeasuredSec float64 `json:"measured_sec"`
	EndedEarly  string  `json:"ended_early,omitempty"` // set when the ID pool ran out before the requested duration
	StartUTC    string  `json:"start_utc"`
	EndUTC      string  `json:"end_utc"`
	Seed        int64   `json:"seed"`
	GitCommit   string  `json:"git_commit"`
	GoVersion   string  `json:"go_version"`
	GoMaxProcs  int     `json:"gomaxprocs"`
	NumCPU      int     `json:"num_cpu"`
	Nproc       int     `json:"nproc"` // what the nproc command prints (same value as num_cpu); next to gomaxprocs on purpose
}

type Dataset struct {
	Users       int64 `json:"users"`
	ActiveUsers int64 `json:"active_users"`
	Items       int64 `json:"items"`
}

type Throughput struct {
	PrimaryMetric string  `json:"primary_metric"`
	Calls         int64   `json:"calls"`
	OK            int64   `json:"ok"`
	Timeout       int64   `json:"timeout"`
	NotFound      int64   `json:"not_found"`
	Other         int64   `json:"other"`
	OKPerSec      float64 `json:"ok_ops_per_sec"`
	CallsPerSec   float64 `json:"calls_per_sec"`
}

// Saturation answers "was the client the limit?": if the CPU utilization is
// high, do not attribute limits to the servers before checking the client.
type Saturation struct {
	CPUSeconds     float64 `json:"process_cpu_seconds"`
	CPUUtilization float64 `json:"cpu_utilization"` // cpu time / (wall time x cores)
	Cores          int     `json:"cores"`
}

type Verdict struct {
	ErrorRate          float64 `json:"error_rate"`
	ErrorRateThreshold float64 `json:"error_rate_threshold"`
	Exceeded           bool    `json:"error_rate_exceeded"`
	Passed             bool    `json:"passed"`
	Reason             string  `json:"reason"`
	// Open-loop runs only: every stream must achieve at least RateThreshold of its target.
	RateThreshold float64     `json:"rate_threshold,omitempty"`
	RateChecks    []RateCheck `json:"rate_checks,omitempty"`
}

// RateCheck is the achieved-versus-target check of one stream.
type RateCheck struct {
	Stream   string  `json:"stream"`
	Target   float64 `json:"target_per_sec"`
	Achieved float64 `json:"achieved_ok_per_sec"`
	Fraction float64 `json:"fraction_of_target"`
	Passed   bool    `json:"passed"`
}

// Meta is what the caller knows and the runner does not.
type Meta struct {
	Op, GitCommit, ConfigRedacted string
	ReadWithTags                  *bool
	Opts                          Options
	OpenOpts                      OpenOptions // set for open-loop runs
	Dataset                       Dataset
	Policies                      map[string]any
	Notes                         []string
}

// BuildResult turns an Outcome into the result structure and decides the verdict.
func BuildResult(op Op, m Meta, o *Outcome) *Result {
	r := &Result{
		Schema: 1,
		Run: RunInfo{
			Op: m.Op, ReadTags: m.ReadWithTags, Concurrency: m.Opts.Concurrency,
			DurationSec: m.Opts.Duration.Seconds(), WarmupSec: m.Opts.Warmup.Seconds(), MeasuredSec: o.Measured.Seconds(),
			StartUTC: o.StartUTC.Format(time.RFC3339), EndUTC: o.EndUTC.Format(time.RFC3339), Seed: m.Opts.Seed,
			GitCommit: m.GitCommit, GoVersion: runtime.Version(), GoMaxProcs: runtime.GOMAXPROCS(0), NumCPU: runtime.NumCPU(), Nproc: nproc(),
		},
		HostCPU: o.Host,
		Dataset: m.Dataset, Policies: m.Policies, Config: m.ConfigRedacted,
		Latency:   o.Snapshot.Ops,
		Intervals: o.Intervals,
		Notes:     m.Notes,
		ClientSaturation: Saturation{
			CPUSeconds: o.CPU.Seconds(), CPUUtilization: o.CPUUtilization, Cores: runtime.NumCPU(),
		},
	}
	if o.EndedEarly != "" {
		r.Run.EndedEarly = o.EndedEarly
		r.Notes = append(r.Notes, "ended early: "+o.EndedEarly)
	}
	p, _ := o.Snapshot.Op(op.Primary)
	r.Throughput = Throughput{
		PrimaryMetric: op.Primary, Calls: p.Count, OK: p.OK, Timeout: p.Timeout, NotFound: p.NotFound, Other: p.Other,
	}
	if s := o.Measured.Seconds(); s > 0 {
		r.Throughput.OKPerSec = float64(p.OK) / s
		r.Throughput.CallsPerSec = float64(p.Count) / s
	}
	v := Verdict{ErrorRateThreshold: ErrorRateThreshold}
	switch {
	case p.Count == 0:
		v.Exceeded, v.Passed, v.Reason = true, false, "no calls were recorded in the measured window"
	default:
		v.ErrorRate = float64(p.Errors()) / float64(p.Count)
		v.Exceeded = v.ErrorRate > ErrorRateThreshold
		v.Passed = !v.Exceeded
		if v.Exceeded {
			v.Reason = fmt.Sprintf("%d of %d calls failed (%.2f%%), more than the %.0f%% allowed",
				p.Errors(), p.Count, 100*v.ErrorRate, 100*ErrorRateThreshold)
		} else {
			v.Reason = fmt.Sprintf("%d of %d calls failed (%.2f%%), within the %.0f%% allowed",
				p.Errors(), p.Count, 100*v.ErrorRate, 100*ErrorRateThreshold)
		}
	}
	r.Verdict = v
	return r
}

// DefaultOutPath is results/<name>-<utc-timestamp>.json.
func DefaultOutPath(name string, t time.Time) string {
	return filepath.Join("results", fmt.Sprintf("%s-%s.json", name, t.UTC().Format("20060102T150405Z")))
}

// NextFreePath returns path if no file exists there, otherwise path with -2, -3,
// ... inserted before the extension. The default result names have one-second
// resolution, so two runs started within the same second must not overwrite each
// other (an explicit --out is still written as given).
func NextFreePath(path string) string {
	if _, err := os.Stat(path); os.IsNotExist(err) {
		return path
	}
	ext := filepath.Ext(path)
	base := strings.TrimSuffix(path, ext)
	for i := 2; ; i++ {
		p := fmt.Sprintf("%s-%d%s", base, i, ext)
		if _, err := os.Stat(p); os.IsNotExist(err) {
			return p
		}
	}
}

// WriteJSON writes v as indented JSON, creating the directory if needed. It is
// used for both the benchmark and the load result files.
func WriteJSON(path string, v any) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	b, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(path, append(b, '\n'), 0o644)
}
