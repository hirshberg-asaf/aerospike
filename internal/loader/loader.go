// Package loader bulk-loads synthetic users and items with a worker pool.
package loader

import (
	"errors"
	"fmt"
	"io"
	"math"
	"sort"
	"sync"
	"sync/atomic"
	"time"

	"github.com/hirshberg-asaf/aerospike/internal/metrics"
	"github.com/hirshberg-asaf/aerospike/internal/model"
	"github.com/hirshberg-asaf/aerospike/internal/store"
	"github.com/hirshberg-asaf/aerospike/internal/synth"
)

// Target is what the loader writes to. *store.Aerospike and *store.Memory both
// implement it.
type Target interface {
	PutItemTags(itemID int64, tags []string) error
	LoadUser(userID int64, prefs model.Prefs, views []model.View) error
}

type Options struct {
	Users, Items   int64
	ActiveFraction float64 // the first round(Users*fraction) users are active and get views
	Workers        int     // default 64
	MaxErrors      int64   // abort after this many failed writes (default 1000)
	Now            func() time.Time
	Progress       io.Writer     // progress lines; nil disables
	ProgressEvery  time.Duration // default 5s
}

// Result is the outcome of a load.
type Result struct {
	Users, ActiveUsers, Items int64
	UsersOK, ItemsOK          int64
	ViewsWritten              int64
	Errors                    map[string]int64 // by class: timeout, not_found, other
	ErrorSamples              []string         // first distinct sanitized errors
	Duration                  time.Duration
	Aborted                   bool
	Latency                   []metrics.OpSnapshot // load_item, load_user
}

func (r *Result) TotalErrors() int64 {
	var n int64
	for _, c := range r.Errors {
		n += c
	}
	return n
}

// ActiveCount is how many users are active: round(users * fraction), clamped to [0, users].
func ActiveCount(users int64, fraction float64) int64 {
	n := int64(math.Round(float64(users) * fraction))
	return min(max(n, 0), users)
}

type job struct {
	item bool
	id   int64
}

// Run loads items 0..Items-1 (tags) and users 0..Users-1 (prefs; the first
// ActiveCount users also get 5 to 20 views). It keeps going past individual
// write errors and counts them, and aborts once MaxErrors is exceeded.
func Run(opts Options, t Target) (*Result, error) {
	if opts.Users <= 0 || opts.Items < 0 {
		return nil, errors.New("loader: users must be positive and items non-negative")
	}
	if opts.ActiveFraction < 0 || opts.ActiveFraction > 1 {
		return nil, errors.New("loader: active fraction must be between 0 and 1")
	}
	if opts.Workers <= 0 {
		opts.Workers = 64
	}
	if opts.MaxErrors <= 0 {
		opts.MaxErrors = 1000
	}
	if opts.Now == nil {
		opts.Now = time.Now
	}
	if opts.ProgressEvery <= 0 {
		opts.ProgressEvery = 5 * time.Second
	}
	active := ActiveCount(opts.Users, opts.ActiveFraction)

	var (
		itemsOK, usersOK, viewsWritten, errCount atomic.Int64
		aborted                                  atomic.Bool
		mu                                       sync.Mutex
		errClasses                               = map[string]int64{}
		samples                                  = map[string]bool{}
		rec                                      = metrics.NewRecorder()
	)
	fail := func(err error) {
		mu.Lock()
		errClasses[metrics.Classify(err)]++
		if s := store.SafeError(err); len(samples) < 5 {
			samples[s] = true
		}
		mu.Unlock()
		if errCount.Add(1) > opts.MaxErrors {
			aborted.Store(true)
		}
	}

	jobs := make(chan job, opts.Workers*4)
	go func() {
		defer close(jobs)
		for i := int64(0); i < opts.Items && !aborted.Load(); i++ {
			jobs <- job{item: true, id: i}
		}
		for i := int64(0); i < opts.Users && !aborted.Load(); i++ {
			jobs <- job{id: i}
		}
	}()

	start := time.Now()
	var wg sync.WaitGroup
	for w := 0; w < opts.Workers; w++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for j := range jobs {
				if aborted.Load() {
					continue // drain
				}
				t0 := time.Now()
				if j.item {
					err := t.PutItemTags(j.id, synth.ItemTags(j.id))
					rec.Record("load_item", time.Since(t0), err)
					if err != nil {
						fail(err)
						continue
					}
					itemsOK.Add(1)
					continue
				}
				var views []model.View
				if j.id < active {
					for _, v := range synth.Views(j.id, opts.Now(), opts.Items) {
						views = append(views, model.View{ItemID: v.ItemID, TS: v.TS})
					}
				}
				err := t.LoadUser(j.id, synth.Prefs(j.id), views)
				rec.Record("load_user", time.Since(t0), err)
				if err != nil {
					fail(err)
					continue
				}
				usersOK.Add(1)
				viewsWritten.Add(int64(len(views)))
			}
		}()
	}

	done := make(chan struct{})
	if opts.Progress != nil {
		go func() {
			tick := time.NewTicker(opts.ProgressEvery)
			defer tick.Stop()
			for {
				select {
				case <-done:
					return
				case <-tick.C:
					el := time.Since(start).Seconds()
					fmt.Fprintf(opts.Progress, "load: %5.0fs items %d/%d users %d/%d (%.0f writes/s) errors %d\n",
						el, itemsOK.Load(), opts.Items, usersOK.Load(), opts.Users,
						float64(itemsOK.Load()+usersOK.Load())/el, errCount.Load())
				}
			}
		}()
	}
	wg.Wait()
	close(done)

	res := &Result{
		Users: opts.Users, ActiveUsers: active, Items: opts.Items,
		UsersOK: usersOK.Load(), ItemsOK: itemsOK.Load(), ViewsWritten: viewsWritten.Load(),
		Errors: errClasses, Duration: time.Since(start), Aborted: aborted.Load(),
		Latency: rec.Snapshot(false).Ops,
	}
	for s := range samples {
		res.ErrorSamples = append(res.ErrorSamples, s)
	}
	sort.Strings(res.ErrorSamples)
	if res.Aborted {
		return res, fmt.Errorf("load aborted after more than %d write errors", opts.MaxErrors)
	}
	return res, nil
}
