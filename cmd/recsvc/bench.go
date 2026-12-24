package main

import (
	"errors"
	"flag"
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/hirshberg-asaf/aerospike/internal/bench"
	"github.com/hirshberg-asaf/aerospike/internal/metrics"
	"github.com/hirshberg-asaf/aerospike/internal/model"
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
}

func parseBenchFlags(args []string) (*benchFlags, error) {
	f := &benchFlags{}
	fs := flag.NewFlagSet("bench", flag.ContinueOnError)
	fs.StringVar(&f.op, "op", "", "operation: "+strings.Join(bench.Names(), ", ")+" (required)")
	fs.Int64Var(&f.users, "users", 0, "users loaded, IDs 0..users-1 (required)")
	fs.Int64Var(&f.active, "active-users", 0, "active users 0..active-1 that every operation targets (default users/10, the loader default)")
	fs.Int64Var(&f.items, "items", 0, "catalog items loaded (required for add_view)")
	fs.IntVar(&f.concurrency, "concurrency", 16, "closed-loop workers, one outstanding call each")
	fs.DurationVar(&f.duration, "duration", 30*time.Second, "measured duration")
	fs.DurationVar(&f.warmup, "warmup", 5*time.Second, "warmup before the measured duration (not recorded)")
	fs.BoolVar(&f.tags, "tags", true, "read: also fetch the tags of the viewed items (--tags=false to skip the batch)")
	fs.Int64Var(&f.seed, "seed", 1, "seed of the per-worker random generators")
	fs.StringVar(&f.out, "out", "", "result file (default results/<op>-<utc-timestamp>.json)")
	if err := fs.Parse(args); err != nil {
		return nil, err
	}
	if _, ok := bench.Lookup(f.op); !ok {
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
	case f.concurrency <= 0 || f.duration <= 0 || f.warmup < 0:
		return nil, errors.New("bench: --concurrency and --duration must be positive and --warmup non-negative")
	case f.items < 0:
		return nil, errors.New("bench: --items must not be negative")
	}
	return f, nil
}

// benchDeps is what a run needs besides the flags; recsvc bench fills it with
// the Aerospike store, the tests fill it with the in-memory fake.
type benchDeps struct {
	users         store.ProfileStore
	tags          store.TagStore
	policies      map[string]any
	configInfo    string // redacted
	durableDelete bool
	progress      *os.File
}

// executeBench runs one operation and builds the result. It does not write the
// file or decide the exit status.
func executeBench(f *benchFlags, d benchDeps) (*bench.Result, *bench.Outcome, error) {
	op, _ := bench.Lookup(f.op)
	rec := metrics.NewRecorder()
	ms := metrics.WrapStore(d.users, d.tags, rec)
	pool := make([]model.Prefs, 32)
	for i := range pool {
		pool[i] = synth.Prefs(int64(1_000_000 + i))
	}
	env := &bench.Env{
		Svc: metrics.WrapService(service.New(ms, ms), rec), Users: ms,
		Items: f.items, Active: f.active, WithTags: f.tags, PrefsPool: pool,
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
			"closed loop: one outstanding call per worker; under overload it under-reports latency (coordinated omission); an open-loop fixed-rate mode is a later-phase item",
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
	return res, out, nil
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
	if f.concurrency > a.cfg.ConnQueueSize {
		return fmt.Errorf("bench: --concurrency (%d) must not exceed AS_CONN_QUEUE_SIZE (%d)", f.concurrency, a.cfg.ConnQueueSize)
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
	fmt.Printf("bench: op=%s users=%d active=%d items=%d concurrency=%d warmup=%v duration=%v tags=%t\n",
		f.op, f.users, f.active, f.items, f.concurrency, f.warmup, f.duration, f.tags)

	start := time.Now()
	res, _, err := executeBench(f, benchDeps{
		users: a.st, tags: a.st, policies: a.pol.Effective(), configInfo: a.cfg.Redacted(),
		durableDelete: a.cfg.DurableDelete, progress: os.Stderr,
	})
	if err != nil {
		return err
	}

	fmt.Print(metrics.FormatTable(metrics.Snapshot{Ops: res.Latency}))
	t := res.Throughput
	fmt.Printf("bench: %d calls in %.1fs: %.0f ok/s; timeout=%d not_found=%d other=%d\n",
		t.Calls, res.Run.MeasuredSec, t.OKPerSec, t.Timeout, t.NotFound, t.Other)
	fmt.Printf("bench: client CPU %.1fs, utilization %.0f%% of %d cores\n",
		res.ClientSaturation.CPUSeconds, 100*res.ClientSaturation.CPUUtilization, res.ClientSaturation.Cores)

	out := f.out
	if out == "" {
		out = bench.NextFreePath(bench.DefaultOutPath(f.op, start))
	}
	if err := bench.WriteJSON(out, res); err != nil {
		return fmt.Errorf("bench: writing %s: %w", out, err)
	}
	fmt.Println("bench: result written to", out)
	if !res.Verdict.Passed {
		return fmt.Errorf("bench failed: %s", res.Verdict.Reason)
	}
	fmt.Println("bench: PASS:", res.Verdict.Reason)
	return nil
}
