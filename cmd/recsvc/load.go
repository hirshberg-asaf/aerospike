package main

import (
	"errors"
	"flag"
	"fmt"
	"os"
	"runtime"
	"strconv"
	"time"

	"github.com/hirshberg-asaf/aerospike/internal/bench"
	"github.com/hirshberg-asaf/aerospike/internal/config"
	"github.com/hirshberg-asaf/aerospike/internal/loader"
	"github.com/hirshberg-asaf/aerospike/internal/metrics"
)

// replicationFactor is the task's fixed replication factor; `recsvc check`
// fails if the namespace has another one.
const replicationFactor = 2

type loadFlags struct {
	users, items   int64
	activeFraction float64
	workers        int
	truncate, yes  bool
	out            string
}

func parseLoadFlags(args []string) (*loadFlags, error) {
	f := &loadFlags{}
	fs := flag.NewFlagSet("load", flag.ContinueOnError)
	fs.Int64Var(&f.users, "users", 0, "users to load, IDs 0..users-1 (required)")
	fs.Int64Var(&f.items, "items", 0, "catalog items to load, IDs 0..items-1 (required)")
	fs.Float64Var(&f.activeFraction, "active-fraction", 0.1, "the first fraction of the users are active and get 5 to 20 views")
	fs.IntVar(&f.workers, "workers", 64, "parallel writers")
	fs.BoolVar(&f.truncate, "truncate", false, "EMPTY the users and items sets first (needs --yes)")
	fs.BoolVar(&f.yes, "yes", false, "confirm --truncate")
	fs.StringVar(&f.out, "out", "", "result file (default results/load-<utc-timestamp>.json)")
	if err := fs.Parse(args); err != nil {
		return nil, err
	}
	switch {
	case f.users <= 0 || f.items <= 0:
		return nil, errors.New("load: --users and --items are required and must be positive")
	case f.activeFraction < 0 || f.activeFraction > 1:
		return nil, errors.New("load: --active-fraction must be between 0 and 1")
	case f.workers <= 0:
		return nil, errors.New("load: --workers must be positive")
	case f.yes && !f.truncate:
		return nil, errors.New("load: --yes only confirms --truncate")
	}
	return f, nil
}

// explainCount says how a server-side object count (summed over the nodes)
// relates to the number of records the load wrote. It does not assume which of
// the two the server counts.
func explainCount(sum, expected int64, rf int64) string {
	switch {
	case sum == expected:
		return fmt.Sprintf("matches the %d records written (the counter counts unique records)", expected)
	case sum == expected*rf:
		return fmt.Sprintf("matches the %d records written x replication factor %d (the counter counts every stored copy)", expected, rf)
	default:
		return fmt.Sprintf("DOES NOT MATCH: %d records were written (%d if every copy is counted); records from an earlier load, an unfinished truncate, or stale statistics would explain it", expected, expected*rf)
	}
}

type loadResultFile struct {
	Schema       int                  `json:"schema"`
	StartUTC     string               `json:"start_utc"`
	EndUTC       string               `json:"end_utc"`
	GitCommit    string               `json:"git_commit"`
	GoVersion    string               `json:"go_version"`
	Flags        map[string]any       `json:"flags"`
	Counts       map[string]int64     `json:"counts"`
	DurationSec  float64              `json:"duration_sec"`
	Rates        map[string]float64   `json:"rates_per_sec"`
	Errors       map[string]int64     `json:"errors_by_class"`
	ErrorSamples []string             `json:"error_samples,omitempty"`
	Latency      []metrics.OpSnapshot `json:"latency_us"`
	// ServerObjects is the per-node set statistics read after the load (no node names).
	ServerObjects map[string][]map[string]string `json:"server_set_statistics"`
	ServerCheck   map[string]string              `json:"server_count_check"`
	Policies      map[string]any                 `json:"effective_client_policies"`
	// BytesPerRecord is data_used_bytes / objects per node (it includes 48 bytes per tombstone).
	BytesPerRecord map[string][]float64 `json:"server_bytes_per_record"`
	Config         string               `json:"config_redacted"`
	Notes          []string             `json:"notes,omitempty"`
}

// runLoad bulk-loads synthetic data. With --truncate it first prints the
// namespace and sets it will empty and refuses to continue without --yes.
func runLoad(args []string) error {
	f, err := parseLoadFlags(args)
	if err != nil {
		return err
	}
	if f.truncate {
		cfg, err := config.FromEnv()
		if err != nil {
			return err
		}
		fmt.Printf("load: --truncate will EMPTY namespace %q: sets %q and %q (every record in them is deleted)\n", cfg.Namespace, cfg.UsersSet, cfg.ItemsSet)
		if !f.yes {
			return errors.New("load: refusing to truncate without --yes")
		}
	}
	a, err := openApp()
	if err != nil {
		return err
	}
	defer a.close()
	if f.workers > a.cfg.ConnQueueSize {
		return fmt.Errorf("load: --workers (%d) must not exceed AS_CONN_QUEUE_SIZE (%d)", f.workers, a.cfg.ConnQueueSize)
	}
	fmt.Println("load: config:", a.cfg.Redacted())
	if f.truncate {
		if err := a.st.Truncate(); err != nil {
			return err
		}
		fmt.Println("load: truncate requested for both sets")
	}
	active := loader.ActiveCount(f.users, f.activeFraction)
	fmt.Printf("load: %d users (%d active, with views), %d items, %d workers\n", f.users, active, f.items, f.workers)

	start := time.Now()
	res, runErr := loader.Run(loader.Options{
		Users: f.users, Items: f.items, ActiveFraction: f.activeFraction, Workers: f.workers, Progress: os.Stdout,
	}, a.st)
	end := time.Now()

	secs := res.Duration.Seconds()
	fmt.Printf("load: done in %v: %d users, %d items, %d views written, %d errors\n",
		res.Duration.Round(time.Millisecond), res.UsersOK, res.ItemsOK, res.ViewsWritten, res.TotalErrors())
	if secs > 0 {
		fmt.Printf("load: %.0f users/s, %.0f items/s, %.0f writes/s\n", float64(res.UsersOK)/secs, float64(res.ItemsOK)/secs, float64(res.UsersOK+res.ItemsOK)/secs)
	}
	for _, s := range res.ErrorSamples {
		fmt.Println("load: error sample:", s)
	}
	fmt.Print(metrics.FormatTable(metrics.Snapshot{Ops: res.Latency}))

	// The server's own object count per set, per node.
	serverObjects := map[string][]map[string]string{}
	serverCheck := map[string]string{}
	bytesPerRecordByNode := map[string][]float64{}
	var notes []string
	for _, c := range []struct {
		set      string
		expected int64
	}{{a.st.UsersSet(), res.UsersOK}, {a.st.ItemsSet(), res.ItemsOK}} {
		perNode, err := a.st.SetInfo(c.set)
		if err != nil {
			fmt.Printf("load: could not read the server statistics of set %q: %v\n", c.set, err)
			continue
		}
		serverObjects[c.set] = perNode
		for _, m := range perNode {
			if b, ok := bytesPerRecord(m); ok {
				bytesPerRecordByNode[c.set] = append(bytesPerRecordByNode[c.set], b)
			}
		}
		fmt.Printf("load: server object count of set %q (%d records written):\n", c.set, c.expected)
		var sum int64
		for i, m := range perNode {
			obj, ok := m["objects"]
			if !ok {
				fmt.Printf("  node %d/%d: objects not found in the info output (the info command or field name may differ)\n", i+1, len(perNode))
				continue
			}
			n, _ := strconv.ParseInt(obj, 10, 64)
			sum += n
			fmt.Printf("  node %d/%d: %s\n", i+1, len(perNode), nodeStatLine(m))
		}
		verdict := explainCount(sum, c.expected, replicationFactor)
		serverCheck[c.set] = fmt.Sprintf("sum over nodes %d: %s", sum, verdict)
		fmt.Printf("  sum over nodes: %d, %s\n", sum, verdict)
	}
	if !f.truncate {
		notes = append(notes, "no --truncate: server counts include records from earlier loads")
	}
	if !a.cfg.DurableDelete {
		notes = append(notes, "AS_DURABLE_DELETE=false: diagnostic run")
	}

	out := f.out
	if out == "" {
		out = bench.NextFreePath(bench.DefaultOutPath("load", start))
	}
	file := loadResultFile{
		Schema: 1, StartUTC: start.UTC().Format(time.RFC3339), EndUTC: end.UTC().Format(time.RFC3339),
		GitCommit: gitCommit, GoVersion: runtime.Version(),
		Flags:       map[string]any{"users": f.users, "items": f.items, "active_fraction": f.activeFraction, "workers": f.workers, "truncate": f.truncate},
		Counts:      map[string]int64{"users_ok": res.UsersOK, "items_ok": res.ItemsOK, "active_users": res.ActiveUsers, "views_written": res.ViewsWritten},
		DurationSec: secs,
		Rates: map[string]float64{
			"users": float64(res.UsersOK) / max(secs, 1e-9), "items": float64(res.ItemsOK) / max(secs, 1e-9),
			"writes": float64(res.UsersOK+res.ItemsOK) / max(secs, 1e-9),
		},
		Errors: res.Errors, ErrorSamples: res.ErrorSamples, Latency: res.Latency,
		ServerObjects: serverObjects, ServerCheck: serverCheck, BytesPerRecord: bytesPerRecordByNode,
		Policies: a.pol.Effective(), Config: a.cfg.Redacted(), Notes: notes,
	}
	if err := bench.WriteJSON(out, file); err != nil {
		return fmt.Errorf("load: writing %s: %w", out, err)
	}
	fmt.Println("load: result written to", out)

	switch {
	case runErr != nil:
		return runErr
	case res.TotalErrors() > 0:
		return fmt.Errorf("load finished with %d write errors", res.TotalErrors())
	}
	return nil
}

func orNA(s string) string {
	if s == "" {
		return "n/a"
	}
	return s
}
