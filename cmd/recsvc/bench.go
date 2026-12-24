package main

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"math"
	"os"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/hirshberg-asaf/aerospike/internal/bench"
	"github.com/hirshberg-asaf/aerospike/internal/metrics"
	"github.com/hirshberg-asaf/aerospike/internal/service"
	"github.com/hirshberg-asaf/aerospike/internal/store"
	"github.com/hirshberg-asaf/aerospike/internal/synth"
)

type benchFlags struct {
	op               string
	users, active    int64
	items            int64
	concurrency      int
	duration, warmup time.Duration
	tags             bool
	seed             int64
	out              string

	// Open loop (a fixed request rate). A mixed operation is always open loop; a
	// plain operation is open loop when --rate is given.
	openLoop    bool
	rates       map[string]float64 // target requests per second per stream, scale already applied
	scale       float64
	maxInflight int // 0: AS_CONN_QUEUE_SIZE
	lateAfter   time.Duration

	// create_user and delete_user: how many users the run may create (create_user stops there)
	// or that are created beforehand for it to delete (delete_user). 0: a default size.
	poolUsers int64
}

func parseBenchFlags(args []string) (*benchFlags, error) {
	f := &benchFlags{}
	fs := flag.NewFlagSet("bench", flag.ContinueOnError)
	fs.StringVar(&f.op, "op", "", "operation: "+strings.Join(bench.Names(), ", ")+" (required)")
	fs.Int64Var(&f.users, "users", 0, "users loaded, IDs 0..users-1 (required)")
	fs.Int64Var(&f.active, "active-users", 0, "active users 0..active-1 that every operation targets (default users/10, the loader default)")
	fs.Int64Var(&f.items, "items", 0, "catalog items loaded (required for add_view and mixed; not used by create_user and delete_user)")
	fs.IntVar(&f.concurrency, "concurrency", 16, "closed loop only: workers, one outstanding call each")
	fs.DurationVar(&f.duration, "duration", 30*time.Second, "measured duration")
	fs.DurationVar(&f.warmup, "warmup", 5*time.Second, "warmup before the measured duration (not recorded)")
	fs.BoolVar(&f.tags, "tags", true, "read: also fetch the tags of the viewed items (--tags=false to skip the batch; mixed always reads with tags)")
	fs.Int64Var(&f.seed, "seed", 1, "seed of the random generators")
	fs.StringVar(&f.out, "out", "", "result file (default results/<op>-<utc-timestamp>.json)")
	fs.Int64Var(&f.poolUsers, "pool-users", 0, "create_user: stop after creating this many users; delete_user: users created beforehand, outside the measured window, for it to delete (default 200000 closed loop; open loop: sized from the rate and the duration)")
	// open loop
	rate := fs.Float64("rate", 0, "OPEN LOOP: requests per second of a single operation (issued on a fixed schedule, latency measured from the scheduled start)")
	fs.Float64Var(&f.scale, "scale", 1, "open loop: multiply every target rate by this factor (1.5 = 150% of the rates)")
	fs.IntVar(&f.maxInflight, "max-inflight", 0, "open loop: requests in flight at once over all streams; further slots are dropped and counted (default AS_CONN_QUEUE_SIZE)")
	fs.DurationVar(&f.lateAfter, "late-after", time.Millisecond, "open loop: a slot issued later than this after its schedule is counted as late")
	// one rate flag per stream of every mixed operation, with the customer's peak as default
	streamFlags := map[string]*float64{}
	for _, name := range bench.Names() {
		if op, _ := bench.Lookup(name); len(op.Streams) > 0 {
			for _, sp := range op.Streams {
				streamFlags[sp.Flag] = fs.Float64(sp.Flag, sp.DefaultRate, fmt.Sprintf("%s: target requests per second of the %s stream", name, sp.Name))
			}
		}
	}
	if err := fs.Parse(args); err != nil {
		return nil, err
	}
	explicit := map[string]bool{}
	fs.Visit(func(fl *flag.Flag) { explicit[fl.Name] = true })

	op, ok := bench.Lookup(f.op)
	if !ok {
		return nil, fmt.Errorf("bench: --op must be one of: %s", strings.Join(bench.Names(), ", "))
	}
	if f.users <= 0 {
		return nil, errors.New("bench: --users (the number of loaded users) is required")
	}
	if f.active == 0 {
		f.active = max(f.users/10, 1)
	}
	switch {
	case f.active < 0 || f.active > f.users:
		return nil, errors.New("bench: --active-users must be between 1 and --users")
	case f.duration <= 0 || f.warmup < 0:
		return nil, errors.New("bench: --duration must be positive and --warmup non-negative")
	case f.items < 0:
		return nil, errors.New("bench: --items must not be negative")
	}

	mixed := len(op.Streams) > 0
	f.openLoop = mixed || explicit["rate"]
	if f.poolUsers < 0 || f.poolUsers > 5_000_000 {
		return nil, errors.New("bench: --pool-users must be between 0 and 5000000 (each user is about 2.2 KB on each node)")
	}
	if !f.openLoop {
		for _, name := range []string{"scale", "max-inflight", "late-after"} {
			if explicit[name] {
				return nil, fmt.Errorf("bench: --%s only applies to an open-loop run (--op mixed, or --rate)", name)
			}
		}
		for flagName := range streamFlags {
			if explicit[flagName] {
				return nil, fmt.Errorf("bench: --%s only applies to a mixed run (--op mixed)", flagName)
			}
		}
		if f.concurrency <= 0 {
			return nil, errors.New("bench: --concurrency must be positive")
		}
		if explicit["pool-users"] && f.op != "create_user" && f.op != "delete_user" {
			return nil, errors.New("bench: --pool-users only applies to create_user and delete_user")
		}
		return f, nil
	}

	// open loop
	if explicit["concurrency"] {
		return nil, errors.New("bench: --concurrency is for closed-loop runs; an open-loop run is limited by --max-inflight")
	}
	if f.scale <= 0 || f.maxInflight < 0 || f.lateAfter <= 0 {
		return nil, errors.New("bench: --scale and --late-after must be positive and --max-inflight not negative")
	}
	f.rates = map[string]float64{}
	if mixed {
		if explicit["rate"] {
			return nil, errors.New("bench: --rate is for a single operation; a mixed run takes one rate flag per stream (--read-rate, --add-view-rate, --set-pref-rate)")
		}
		if explicit["tags"] && !f.tags {
			return nil, errors.New("bench: a mixed run reads with tags")
		}
		f.tags = true
		for _, sp := range op.Streams {
			r := *streamFlags[sp.Flag]
			if sp.Optional && r == 0 {
				continue // an optional stream that was not asked for
			}
			f.rates[sp.Name] = r * f.scale
		}
	} else {
		for flagName := range streamFlags {
			if explicit[flagName] {
				return nil, fmt.Errorf("bench: --%s only applies to a mixed run (--op mixed)", flagName)
			}
		}
		f.rates[op.Name] = *rate * f.scale
	}
	for name, r := range f.rates {
		if r <= 0 {
			return nil, fmt.Errorf("bench: the target rate of %s must be positive", name)
		}
	}
	if explicit["pool-users"] && f.rates["create_user"] == 0 && f.rates["delete_user"] == 0 {
		return nil, errors.New("bench: --pool-users only applies to create_user and delete_user")
	}
	return f, nil
}

// wants reports whether the run uses the create_user or delete_user operation.
func (f *benchFlags) wants(name string) bool {
	if f.openLoop {
		return f.rates[name] > 0
	}
	return f.op == name
}

// benchDeps is what a run needs besides the flags; recsvc bench fills it with
// the Aerospike store, the tests fill it with the in-memory fake.
type benchDeps struct {
	users         store.ProfileStore
	tags          store.TagStore
	policies      map[string]any
	configInfo    string // redacted
	durableDelete bool
	connQueue     int // default for --max-inflight
	progress      *os.File
}

// executeBench runs one operation and builds the result. It does not write the
// file or decide the exit status.
func executeBench(f *benchFlags, d benchDeps) (*bench.Result, *bench.Outcome, error) {
	op, _ := bench.Lookup(f.op)
	rec := metrics.NewRecorder()
	ms := metrics.WrapStore(d.users, d.tags, rec)
	pool := synth.PrefsPool(32) // same size and structure as the loaded documents
	env := &bench.Env{
		Svc: metrics.WrapService(service.New(ms, ms), rec), Users: ms,
		Items: f.items, Active: f.active, WithTags: f.tags, PrefsPool: pool,
	}
	finish, err := prepareIDs(f, d, env)
	if err != nil {
		return nil, nil, err
	}
	defer finish() // also on every error path; it runs only once
	if f.openLoop {
		res, err := executeOpen(f, d, op, env, rec)
		if res != nil {
			res.Notes = append(res.Notes, finish()...)
		}
		return res, nil, err
	}
	opts := bench.Options{Concurrency: f.concurrency, Duration: f.duration, Warmup: f.warmup, Seed: f.seed, Progress: d.progress}
	out, err := bench.Run(op, env, rec, opts)
	if err != nil {
		return nil, nil, err
	}
	meta := bench.Meta{
		Op: f.op, GitCommit: gitCommit, ConfigRedacted: d.configInfo, Opts: opts, Policies: d.policies,
		Dataset: bench.Dataset{Users: f.users, ActiveUsers: f.active, Items: f.items},
		Notes: []string{
			"closed loop: one outstanding call per worker; under overload it under-reports latency (coordinated omission); use --rate or --op mixed for an open-loop fixed-rate run",
			"the latency of every call is recorded, including failed ones (timeouts appear in the tail)",
		},
	}
	if f.op == "read" {
		t := f.tags
		meta.ReadWithTags = &t
	}
	if !d.durableDelete {
		meta.Notes = append(meta.Notes, "AS_DURABLE_DELETE=false: diagnostic run, not comparable with normal runs")
	}
	res := bench.BuildResult(op, meta, out)
	if res.ClientSaturation.CPUUtilization > 0.7 {
		res.Notes = append(res.Notes, fmt.Sprintf("client CPU utilization is %.0f%%: check the client before attributing limits to the servers", 100*res.ClientSaturation.CPUUtilization))
	}
	res.Notes = append(res.Notes, finish()...)
	return res, out, nil
}

// prepareIDs sets up what create_user and delete_user need, OUTSIDE the measured window:
// a source of fresh user IDs for create_user, and for delete_user a pool of users created
// beforehand (with preferences of the standard size). It returns a function that cleans up
// what the run left behind (users created by create_user, users of the pool that were not
// deleted) and describes what it did; the function runs only once, however often it is called.
func prepareIDs(f *benchFlags, d benchDeps, env *bench.Env) (finish func() []string, err error) {
	var w io.Writer
	if d.progress != nil {
		w = d.progress
	}
	say := func(format string, args ...any) {
		if w != nil {
			fmt.Fprintf(w, format+"\n", args...)
		}
	}
	workers := 64
	if d.connQueue > 0 {
		workers = min(workers, d.connQueue)
	}
	now := time.Now()
	window := f.warmup + f.duration
	size := func(stream string) int64 {
		switch {
		case f.poolUsers > 0:
			return f.poolUsers
		case f.openLoop: // the schedule is fixed, so the need is known: rate x time, with 25% margin
			return int64(math.Ceil(f.rates[stream]*window.Seconds()*1.25)) + 1000
		}
		return 200_000
	}

	var cleanups []func() string
	if f.wants("create_user") {
		src := &bench.IDSource{Base: bench.RunIDBase(bench.CreateIDBase, now), Max: size("create_user")}
		env.CreateIDs = src
		cleanups = append(cleanups, func() string {
			n := src.Issued()
			done, err := bench.CleanupUsers(d.users, src.Base, n, workers, w)
			if err != nil {
				return fmt.Sprintf("create_user: %d users were created (IDs from %d); cleanup deleted %d and FAILED: %v", n, src.Base, done, err)
			}
			return fmt.Sprintf("create_user: %d users were created (at most %d allowed) with preferences of the standard size and no views, and deleted again afterwards (%d deletes)", n, src.Max, done)
		})
	}
	if f.wants("delete_user") {
		n := size("delete_user")
		pool := &bench.IDPool{Base: bench.RunIDBase(bench.DeleteIDBase, now), N: n}
		say("setup: creating %d users for delete_user (outside the measured window) ...", n)
		t0 := time.Now()
		if err := bench.SetupUsers(d.users, pool.Base, n, workers, w); err != nil {
			bench.CleanupUsers(d.users, pool.Base, n, workers, nil) // best effort: remove what was created
			return nil, fmt.Errorf("bench: setup of the delete_user pool failed: %w", err)
		}
		say("setup: %d users created in %v", n, time.Since(t0).Round(time.Millisecond))
		env.DeletePool = pool
		cleanups = append(cleanups, func() string {
			used := pool.Consumed()
			done, err := bench.CleanupUsers(d.users, pool.Base+used, n-used, workers, w)
			if err != nil {
				return fmt.Sprintf("delete_user: %d users were created beforehand, the run took %d; cleanup of the other %d deleted %d and FAILED: %v", n, used, n-used, done, err)
			}
			return fmt.Sprintf("delete_user: %d users were created beforehand (setup, outside the measured window, preferences of the standard size, no views); the run took %d of them and deleted them with the configured delete (durable_delete=%t); the other %d were deleted afterwards",
				n, used, d.durableDelete, n-used)
		})
	}
	var once sync.Once
	var notes []string
	return func() []string {
		once.Do(func() {
			for _, c := range cleanups {
				msg := c()
				say("cleanup: %s", msg)
				notes = append(notes, msg)
			}
		})
		return notes
	}, nil
}

// executeOpen runs the open-loop (fixed-rate) streams of op.
func executeOpen(f *benchFlags, d benchDeps, op bench.Op, env *bench.Env, rec *metrics.Recorder) (*bench.Result, error) {
	streams, err := bench.ResolveStreams(op, f.rates)
	if err != nil {
		return nil, err
	}
	maxIn := f.maxInflight
	if maxIn == 0 {
		maxIn = d.connQueue
	}
	if maxIn == 0 {
		maxIn = 256
	}
	opts := bench.OpenOptions{
		Duration: f.duration, Warmup: f.warmup, MaxInflight: maxIn, LateAfter: f.lateAfter,
		Seed: f.seed, Progress: d.progress,
	}
	out, err := bench.RunOpen(streams, env, rec, opts)
	if err != nil {
		return nil, err
	}
	meta := bench.Meta{
		Op: f.op, GitCommit: gitCommit, ConfigRedacted: d.configInfo, OpenOpts: opts, Policies: d.policies,
		Dataset: bench.Dataset{Users: f.users, ActiveUsers: f.active, Items: f.items},
		Notes: []string{
			"open loop: requests are issued on a fixed schedule (slot i of a stream with rate R is due at start + i/R) and a slow request never delays the next one; open_loop.streams[].latency_from_scheduled_start_us is measured from the SCHEDULED start, so queueing counts (no coordinated omission)",
			"service_time_us starts when the request was actually issued and issue_delay_us is the difference, the load generator's own lateness; a slot is late if issued more than late_after_us after its schedule and dropped if max_inflight requests were already in flight (it then counts as not served)",
			"latency_us holds the decorators' per-step service times; the top-level intervals add up all streams (total completions per second, the worst stream's p99), the per-stream intervals are under open_loop",
			"the load generator runs on the machine it measures from: see client_saturation (this process) and host_cpu (the whole machine, including steal)",
			"the latency of every call is recorded, including failed ones",
		},
	}
	if f.op == "read" || len(op.Streams) > 0 {
		t := f.tags
		meta.ReadWithTags = &t
	}
	if f.scale != 1 {
		meta.Notes = append(meta.Notes, fmt.Sprintf("all target rates were multiplied by %g (--scale)", f.scale))
	}
	if !d.durableDelete {
		meta.Notes = append(meta.Notes, "AS_DURABLE_DELETE=false: diagnostic run, not comparable with normal runs")
	}
	res := bench.BuildOpenResult(op, meta, out)
	if res.ClientSaturation.CPUUtilization > 0.7 {
		res.Notes = append(res.Notes, fmt.Sprintf("client CPU utilization is %.0f%%: check the client before attributing limits to the servers", 100*res.ClientSaturation.CPUUtilization))
	}
	return res, nil
}

// formatOpenSummary renders the open-loop part of a result as text.
func formatOpenSummary(res *bench.Result) string {
	var b strings.Builder
	ol := res.OpenLoop
	fmt.Fprintf(&b, "%-9s %9s %11s %7s %9s %8s %7s | %7s %7s %8s %9s | %9s %9s | %6s\n",
		"stream", "target/s", "achieved/s", "%target", "issued", "dropped", "late",
		"p50(us)", "p99(us)", "p99.9(us)", "max(us)", "svc p99", "delay p99", "errors")
	for _, s := range ol.Streams {
		fmt.Fprintf(&b, "%-9s %9.0f %11.1f %6.1f%% %9d %8d %7d | %7d %7d %8d %9d | %9d %9d | %6d\n",
			s.Name, s.TargetPerSec, s.AchievedPerSec, 100*s.FractionTarget, s.Issued, s.Dropped, s.Late,
			s.FromScheduledStart.P50, s.FromScheduledStart.P99, s.FromScheduledStart.P999, s.FromScheduledStart.Max,
			s.ServiceTime.P99, s.IssueDelay.P99, s.Calls-s.OK)
	}
	fmt.Fprintf(&b, "latency columns: microseconds, measured from the SCHEDULED start; svc = service time from the actual start; delay = issue delay (the generator's lateness)\n")
	fmt.Fprintf(&b, "dropped slots %d, late slots %d (late = issued more than %dus after the schedule), max in flight %d\n",
		ol.DroppedTotal, ol.LateTotal, ol.LateAfterUS, ol.MaxInflight)
	return b.String()
}

// formatHostLine renders the machine information of a result.
func formatHostLine(res *bench.Result) string {
	run := res.Run
	line := fmt.Sprintf("machine: nproc=%d GOMAXPROCS=%d", run.Nproc, run.GoMaxProcs)
	if h := res.HostCPU; h != nil {
		line += fmt.Sprintf(" | CPU during the window: user %.1f%% system %.1f%% idle %.1f%% iowait %.1f%% steal %.1f%% irq+softirq %.1f%% | ctx switches %.0f/s",
			h.UserPct+h.NicePct, h.SystemPct, h.IdlePct, h.IowaitPct, h.StealPct, h.IrqPct+h.SoftirqPct, h.CtxSwitchesPerSec)
		if h.CgroupCPUMax != "" {
			line += " | cgroup cpu.max " + h.CgroupCPUMax
		}
	} else {
		line += " | host CPU: not available (/proc/stat could not be read)"
	}
	return line
}

func runBench(args []string) error {
	f, err := parseBenchFlags(args)
	if err != nil {
		return err
	}
	a, err := openApp()
	if err != nil {
		return err
	}
	defer a.close()
	if !f.openLoop && f.concurrency > a.cfg.ConnQueueSize {
		return fmt.Errorf("bench: --concurrency (%d) must not exceed AS_CONN_QUEUE_SIZE (%d)", f.concurrency, a.cfg.ConnQueueSize)
	}
	if f.openLoop && f.maxInflight > a.cfg.ConnQueueSize {
		return fmt.Errorf("bench: --max-inflight (%d) must not exceed AS_CONN_QUEUE_SIZE (%d)", f.maxInflight, a.cfg.ConnQueueSize)
	}
	// The first and the last target user must exist, otherwise nothing is loaded.
	for _, id := range []int64{0, f.active - 1} {
		ok, err := a.st.Exists(id)
		if err != nil {
			return err
		}
		if !ok {
			return fmt.Errorf("bench: user %d does not exist: load first (recsvc load --users %d --items N)", id, f.users)
		}
	}
	fmt.Println("bench: config:", a.cfg.Redacted())
	if f.openLoop {
		var parts []string
		for _, name := range sortedKeys(f.rates) {
			parts = append(parts, fmt.Sprintf("%s=%.0f/s", name, f.rates[name]))
		}
		fmt.Printf("bench: op=%s OPEN LOOP rates: %s (scale %g) users=%d active=%d items=%d warmup=%v duration=%v\n",
			f.op, strings.Join(parts, " "), f.scale, f.users, f.active, f.items, f.warmup, f.duration)
	} else {
		fmt.Printf("bench: op=%s users=%d active=%d items=%d concurrency=%d warmup=%v duration=%v tags=%t\n",
			f.op, f.users, f.active, f.items, f.concurrency, f.warmup, f.duration, f.tags)
	}

	start := time.Now()
	res, _, err := executeBench(f, benchDeps{
		users: a.st, tags: a.st, policies: a.pol.Effective(), configInfo: a.cfg.Redacted(),
		durableDelete: a.cfg.DurableDelete, connQueue: a.cfg.ConnQueueSize, progress: os.Stderr,
	})
	if err != nil {
		return err
	}

	fmt.Print(metrics.FormatTable(metrics.Snapshot{Ops: res.Latency}))
	if res.OpenLoop != nil {
		fmt.Println()
		fmt.Print(formatOpenSummary(res))
	}
	t := res.Throughput
	fmt.Printf("bench: %d calls in %.1fs: %.0f ok/s; timeout=%d not_found=%d other=%d\n",
		t.Calls, res.Run.MeasuredSec, t.OKPerSec, t.Timeout, t.NotFound, t.Other)
	fmt.Printf("bench: client CPU %.1fs, utilization %.0f%% of %d cores\n",
		res.ClientSaturation.CPUSeconds, 100*res.ClientSaturation.CPUUtilization, res.ClientSaturation.Cores)
	fmt.Println("bench:", formatHostLine(res))

	out := f.out
	if out == "" {
		out = bench.NextFreePath(bench.DefaultOutPath(f.op, start))
	}
	if err := bench.WriteJSON(out, res); err != nil {
		return fmt.Errorf("bench: writing %s: %w", out, err)
	}
	fmt.Println("bench: result written to", out)
	if w := res.OpenLoop.SaturationWarning(); w != "" {
		fmt.Println("bench:", w) // before the verdict, so it is the last thing read
	}
	if !res.Verdict.Passed {
		return fmt.Errorf("bench FAILED: %s", res.Verdict.Reason)
	}
	fmt.Println("bench: PASS:", res.Verdict.Reason)
	return nil
}

// sortedKeys orders stream names: read, add_view, set_pref, create_user, delete_user, then any others alphabetically.
func sortedKeys(m map[string]float64) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	rank := map[string]int{"read": 0, "add_view": 1, "set_pref": 2, "create_user": 3, "delete_user": 4}
	sort.Slice(keys, func(i, j int) bool {
		ri, iok := rank[keys[i]]
		rj, jok := rank[keys[j]]
		switch {
		case iok && jok:
			return ri < rj
		case iok != jok:
			return iok
		}
		return keys[i] < keys[j]
	})
	return keys
}
