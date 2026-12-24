package bench

import (
	"errors"
	"fmt"
	"io"
	"sync"
	"sync/atomic"
	"time"

	"github.com/hirshberg-asaf/aerospike/internal/store"
	"github.com/hirshberg-asaf/aerospike/internal/synth"
)

// User IDs of the create_user and delete_user operations.
//
// The loaded users are 0..N-1 and the reserved range of tests, checks and spikes
// starts at 1<<62, so these ranges lie between them: far above any loaded user,
// far below the reserved range. Every run takes its OWN slice of the range (the
// salt comes from the start time), so the users left behind by a run that was
// killed before its cleanup never collide with a later run.
const (
	CreateIDBase = int64(1) << 40 // users made by create_user
	DeleteIDBase = int64(1) << 41 // users made beforehand for delete_user to delete

	runIDSpan = int64(10_000_000) // IDs reserved for one run
	runSalts  = int64(100_000)    // about 27.8 hours before a slice is used again
)

// ErrExhausted is returned by an operation whose ID pool is used up. A closed-loop
// run ends early (the measured window is shortened and the result says so); in an
// open loop it counts as a failed call.
var ErrExhausted = errors.New("bench: the user ID pool is used up")

// RunIDBase is the first ID of the slice of base that a run started at t uses.
func RunIDBase(base int64, t time.Time) int64 {
	return base + (t.Unix()%runSalts)*runIDSpan
}

// IDSource hands out fresh user IDs Base, Base+1, ... for create_user, up to Max
// of them (Max 0 means no limit).
type IDSource struct {
	Base, Max int64
	next      atomic.Int64
}

func (s *IDSource) Next() (int64, bool) {
	n := s.next.Add(1) - 1
	if s.Max > 0 && n >= s.Max {
		return 0, false
	}
	return s.Base + n, true
}

// Issued is how many IDs were handed out (the users to clean up).
func (s *IDSource) Issued() int64 {
	n := s.next.Load()
	if s.Max > 0 && n > s.Max {
		return s.Max
	}
	return n
}

// IDPool is the set of users Base..Base+N-1 that were created beforehand for
// delete_user; each call takes the next one.
type IDPool struct {
	Base, N int64
	next    atomic.Int64
}

func (p *IDPool) Next() (int64, bool) {
	n := p.next.Add(1) - 1
	if n >= p.N {
		return 0, false
	}
	return p.Base + n, true
}

// Consumed is how many users were handed to delete_user.
func (p *IDPool) Consumed() int64 { return min(p.next.Load(), p.N) }

// forEachID runs f for the IDs first..first+n-1 with the given number of workers
// and returns the first error (it keeps going: a cleanup must try everything).
func forEachID(first, n int64, workers int, progress io.Writer, label string, f func(id int64) error) (int64, error) {
	if n <= 0 {
		return 0, nil
	}
	workers = max(1, min(workers, int(n)))
	ids := make(chan int64, workers*4)
	var done, failed atomic.Int64
	var firstErr error
	var mu sync.Mutex
	var wg sync.WaitGroup
	for w := 0; w < workers; w++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for id := range ids {
				if err := f(id); err != nil {
					failed.Add(1)
					mu.Lock()
					if firstErr == nil {
						firstErr = err
					}
					mu.Unlock()
					continue
				}
				done.Add(1)
			}
		}()
	}
	var stopProgress chan struct{}
	if progress != nil && n >= 50_000 {
		stopProgress = make(chan struct{})
		go func() {
			t := time.NewTicker(5 * time.Second)
			defer t.Stop()
			for {
				select {
				case <-stopProgress:
					return
				case <-t.C:
					fmt.Fprintf(progress, "%s: %d of %d\n", label, done.Load(), n)
				}
			}
		}()
	}
	for id := first; id < first+n; id++ {
		ids <- id
	}
	close(ids)
	wg.Wait()
	if stopProgress != nil {
		close(stopProgress)
	}
	if failed.Load() > 0 {
		return done.Load(), fmt.Errorf("%s: %d of %d failed, first error: %w", label, failed.Load(), n, firstErr)
	}
	return done.Load(), nil
}

// SetupUsers creates the users base..base+n-1 with preferences of the standard
// size (synth.Prefs, the same generator and size as the loaded users) and no
// views. It is the setup phase of delete_user and runs before the measured window.
func SetupUsers(us store.ProfileStore, base, n int64, workers int, progress io.Writer) error {
	_, err := forEachID(base, n, workers, progress, "setup", func(id int64) error {
		return us.CreateUser(id, synth.Prefs(id))
	})
	return err
}

// CleanupUsers deletes the users first..first+n-1 with the store's delete (the
// configured durable delete) and returns how many deletes succeeded. Deleting a
// user that no longer exists is not an error.
func CleanupUsers(us store.ProfileStore, first, n int64, workers int, progress io.Writer) (int64, error) {
	return forEachID(first, n, workers, progress, "cleanup", us.DeleteUser)
}
