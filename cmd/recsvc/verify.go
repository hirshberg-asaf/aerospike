package main

import (
	"errors"
	"flag"
	"fmt"
	"math/rand"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/hirshberg-asaf/aerospike/internal/model"
	"github.com/hirshberg-asaf/aerospike/internal/store"
	"github.com/hirshberg-asaf/aerospike/internal/synth"
)

// findings of one user check.
type userFindings struct {
	hard        []string      // invariant violations
	staleRaw    int           // raw view entries older than 7 days (informational)
	oldestStale time.Duration // age of the oldest of them
}

// checkUser applies the invariants to one user. raw is the record as stored,
// got is what GetUser returns.
//
// Hard invariants: at most MaxViews entries are STORED (the trim happens on
// write); the prefs keep the generated structure; GetUser returns at most
// MaxViews views, none older than 7 days, newest first.
//
// Stored entries older than 7 days are NOT a violation: retention is enforced on
// write and on read, so a user who has not been written to for a while can still
// hold expired entries until the next write. They are counted as information.
func checkUser(raw *store.RawRecord, got *model.UserRecord, now time.Time) userFindings {
	var f userFindings
	cutoff := now.Add(-model.MaxViewAge)
	if len(raw.Views) > model.MaxViews {
		f.hard = append(f.hard, fmt.Sprintf("%d views stored, want at most %d", len(raw.Views), model.MaxViews))
	}
	if err := synth.ValidatePrefsStructure(raw.Prefs); err != nil {
		f.hard = append(f.hard, "prefs: "+err.Error())
	}
	for _, v := range raw.Views {
		if t := time.UnixMilli(v.TSMillis); t.Before(cutoff) {
			f.staleRaw++
			if age := now.Sub(t); age > f.oldestStale {
				f.oldestStale = age
			}
		}
	}
	if len(got.Views) > model.MaxViews {
		f.hard = append(f.hard, fmt.Sprintf("GetUser returned %d views", len(got.Views)))
	}
	for i, v := range got.Views {
		if v.TS.Before(cutoff) {
			f.hard = append(f.hard, fmt.Sprintf("GetUser returned a view older than 7 days (item %d)", v.ItemID))
		}
		if i > 0 && v.TS.After(got.Views[i-1].TS) {
			f.hard = append(f.hard, "GetUser views are not newest first")
		}
	}
	return f
}

// sampleIDs picks n distinct user IDs from [0, users), deterministically from
// seed; if n >= users it returns every ID.
func sampleIDs(users int64, n int, seed int64) []int64 {
	if int64(n) >= users {
		out := make([]int64, users)
		for i := range out {
			out[i] = int64(i)
		}
		return out
	}
	rng := rand.New(rand.NewSource(seed))
	seen := make(map[int64]struct{}, n)
	out := make([]int64, 0, n)
	for len(out) < n {
		id := rng.Int63n(users)
		if _, dup := seen[id]; dup {
			continue
		}
		seen[id] = struct{}{}
		out = append(out, id)
	}
	sort.Slice(out, func(i, j int) bool { return out[i] < out[j] })
	return out
}

// runVerify samples users loaded by `recsvc load` (IDs 0..users-1) and checks the
// invariants. Run it after the add_view and set_pref benchmarks.
func runVerify(args []string) error {
	fs := flag.NewFlagSet("verify", flag.ContinueOnError)
	users := fs.Int64("users", 0, "number of loaded users, IDs 0..users-1 (required)")
	sample := fs.Int("sample", 1000, "how many users to check")
	workers := fs.Int("workers", 8, "parallel readers")
	seed := fs.Int64("seed", 1, "sampling seed")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if *users <= 0 || *sample <= 0 || *workers <= 0 {
		return errors.New("verify: --users must be set (the number of loaded users); --sample and --workers must be positive")
	}
	a, err := openApp()
	if err != nil {
		return err
	}
	defer a.close()

	ids := sampleIDs(*users, *sample, *seed)
	fmt.Printf("verify: checking %d of %d users (seed %d, %d readers)\n", len(ids), *users, *seed, *workers)
	start := time.Now()
	now := time.Now()

	var (
		mu                             sync.Mutex
		missing, hardUsers, staleUsers int
		oldestStale                    time.Duration
		violations                     []string
		wg                             sync.WaitGroup
	)
	work := make(chan int64)
	for w := 0; w < *workers; w++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for id := range work {
				raw, err := a.st.Inspect(id)
				var got *model.UserRecord
				if err == nil {
					got, err = a.st.GetUser(id)
				}
				mu.Lock()
				switch {
				case errors.Is(err, model.ErrUserNotFound):
					missing++
					violations = append(violations, fmt.Sprintf("user %d: record missing", id))
				case err != nil:
					hardUsers++
					violations = append(violations, fmt.Sprintf("user %d: read failed: %v", id, err))
				default:
					f := checkUser(raw, got, now)
					if len(f.hard) > 0 {
						hardUsers++
						violations = append(violations, fmt.Sprintf("user %d: %s", id, strings.Join(f.hard, "; ")))
					}
					if f.staleRaw > 0 {
						staleUsers++
						if f.oldestStale > oldestStale {
							oldestStale = f.oldestStale
						}
					}
				}
				mu.Unlock()
			}
		}()
	}
	for _, id := range ids {
		work <- id
	}
	close(work)
	wg.Wait()

	sort.Strings(violations)
	fmt.Printf("verify: checked %d users in %v\n", len(ids), time.Since(start).Round(time.Millisecond))
	fmt.Printf("  records missing:              %d\n", missing)
	fmt.Printf("  users with a violation:       %d\n", hardUsers)
	fmt.Printf("INFO  users holding stored views older than 7 days (retention is enforced on write and read, so this is expected for users not written to since): %d, oldest %v\n",
		staleUsers, oldestStale.Round(time.Minute))
	if len(violations) == 0 {
		fmt.Println("PASS  all invariants hold on the sample")
		return nil
	}
	for i, v := range violations {
		if i == 10 {
			fmt.Printf("  ... and %d more\n", len(violations)-10)
			break
		}
		fmt.Println("  VIOLATION", v)
	}
	return fmt.Errorf("verify failed: %d violation(s)", len(violations))
}
