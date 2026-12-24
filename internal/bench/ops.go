// Package bench is the closed-loop, single-operation benchmark runner.
//
// Operations are registered by name in this file. The runner and the result
// format know nothing about specific operations, so create_user, delete_user or a
// mixed workload can be added later by calling Register, without touching
// runner.go or result.go.
package bench

import (
	"fmt"
	"math/rand"
	"sort"
	"sync"
	"time"

	"github.com/hirshberg-asaf/aerospike/internal/model"
	"github.com/hirshberg-asaf/aerospike/internal/service"
	"github.com/hirshberg-asaf/aerospike/internal/store"
	"github.com/hirshberg-asaf/aerospike/internal/synth"
)

// Env is everything an operation may use. The stores and the service passed in
// are normally the timing decorators of package metrics, so every step is recorded.
type Env struct {
	Svc      service.ProfileReader
	Users    store.ProfileStore
	Items    int64 // catalog size: item IDs are 0..Items-1
	Active   int64 // active users: reads and writes target only user IDs 0..Active-1
	WithTags bool  // read: also fetch the tags of the viewed items
	// PrefsPool is a fixed set of generated preference documents for set_pref, so
	// the benchmark measures the database, not the generator.
	PrefsPool []model.Prefs
	// CreateIDs gives create_user its fresh user IDs; DeletePool is the set of users
	// created beforehand for delete_user. They are set up by the caller, outside the
	// measured window, and only for the operations that use them.
	CreateIDs  *IDSource
	DeletePool *IDPool
}

// Worker is one closed-loop worker: it owns its deterministic RNG.
type Worker struct {
	ID  int
	Rng *rand.Rand
	Env *Env
}

// StreamSpec names one stream of a mixed operation: which registered operation it
// runs, at which default rate (requests per second) and under which flag the rate
// can be changed.
type StreamSpec struct {
	Name        string
	Op          string
	DefaultRate float64
	Flag        string
	// Optional streams have the default rate 0 and are left out of a run unless
	// their rate flag is given, so adding one does not change existing runs.
	Optional bool
}

// Op is one benchmarkable operation. A plain operation has a Run function and
// can run closed loop (workers, one outstanding call each) or open loop (a fixed
// request rate, see openloop.go). A mixed operation has Streams instead of Run:
// it runs only open loop, several registered operations at once, each at its own
// rate.
type Op struct {
	Name string
	// Primary is the recorder name (see package metrics) whose counts and errors
	// define throughput and the error rate of a run of this operation.
	Primary string
	Run     func(w *Worker) error
	Streams []StreamSpec
	// Check validates the Env for this operation before the run starts.
	Check func(env *Env) error
}

var (
	regMu    sync.RWMutex
	registry = map[string]Op{}
)

// Register adds an operation. It panics on an empty or duplicate name.
func Register(op Op) {
	regMu.Lock()
	defer regMu.Unlock()
	if op.Name == "" || op.Primary == "" || (op.Run == nil && len(op.Streams) == 0) {
		panic("bench: an operation needs a name, a primary metric and either a Run function or streams")
	}
	if _, dup := registry[op.Name]; dup {
		panic("bench: duplicate operation " + op.Name)
	}
	registry[op.Name] = op
}

func Lookup(name string) (Op, bool) {
	regMu.RLock()
	defer regMu.RUnlock()
	op, ok := registry[name]
	return op, ok
}

// Names lists the registered operations, sorted.
func Names() []string {
	regMu.RLock()
	defer regMu.RUnlock()
	out := make([]string, 0, len(registry))
	for n := range registry {
		out = append(out, n)
	}
	sort.Strings(out)
	return out
}

func needActive(env *Env) error {
	if env.Active <= 0 {
		return fmt.Errorf("active users must be positive")
	}
	return nil
}

func init() {
	Register(Op{
		Name:    "create_user",
		Primary: "create_user",
		Check: func(env *Env) error {
			if env.CreateIDs == nil {
				return fmt.Errorf("create_user needs a source of fresh user IDs")
			}
			return nil
		},
		Run: func(w *Worker) error {
			id, ok := w.Env.CreateIDs.Next()
			if !ok {
				return ErrExhausted
			}
			// the same generator, hence the same size, as the loaded users; no views
			return w.Env.Users.CreateUser(id, synth.Prefs(id))
		},
	})
	Register(Op{
		Name:    "delete_user",
		Primary: "delete_user",
		Check: func(env *Env) error {
			if env.DeletePool == nil || env.DeletePool.N <= 0 {
				return fmt.Errorf("delete_user needs users created beforehand (a setup phase)")
			}
			return nil
		},
		Run: func(w *Worker) error {
			id, ok := w.Env.DeletePool.Next()
			if !ok {
				return ErrExhausted
			}
			return w.Env.Users.DeleteUser(id) // the store's configured (durable) delete
		},
	})
	Register(Op{
		Name:    "read",
		Primary: "profile_total",
		Check:   needActive,
		Run: func(w *Worker) error {
			_, err := w.Env.Svc.GetProfile(w.Rng.Int63n(w.Env.Active), w.Env.WithTags)
			return err
		},
	})
	Register(Op{
		Name:    "add_view",
		Primary: "add_view",
		Check: func(env *Env) error {
			if err := needActive(env); err != nil {
				return err
			}
			if env.Items <= 0 {
				return fmt.Errorf("add_view needs a catalog: items must be positive")
			}
			return nil
		},
		Run: func(w *Worker) error {
			return w.Env.Users.AddView(w.Rng.Int63n(w.Env.Active), w.Rng.Int63n(w.Env.Items), time.Now())
		},
	})
	Register(Op{
		Name:    "set_pref",
		Primary: "set_pref",
		Check: func(env *Env) error {
			if err := needActive(env); err != nil {
				return err
			}
			if len(env.PrefsPool) == 0 {
				return fmt.Errorf("set_pref needs a non-empty preferences pool")
			}
			return nil
		},
		Run: func(w *Worker) error {
			return w.Env.Users.SetPreferences(w.Rng.Int63n(w.Env.Active), w.Env.PrefsPool[w.Rng.Intn(len(w.Env.PrefsPool))])
		},
	})
}

// the customer's peak rates, per stream, in requests per second
const (
	PeakReadRate    = 10_000
	PeakAddViewRate = 15_000
	PeakSetPrefRate = 1_000
)

func init() {
	// mixed: the customer's peak as three simultaneous open-loop streams, each on
	// active users only (the sub-operations are the plain ones above).
	Register(Op{
		Name:    "mixed",
		Primary: "mixed",
		Streams: []StreamSpec{
			{Name: "read", Op: "read", DefaultRate: PeakReadRate, Flag: "read-rate"},
			{Name: "add_view", Op: "add_view", DefaultRate: PeakAddViewRate, Flag: "add-view-rate"},
			{Name: "set_pref", Op: "set_pref", DefaultRate: PeakSetPrefRate, Flag: "set-pref-rate"},
			// new and deleted users: off unless a rate is given (the customer's burst is 50 per second each)
			{Name: "create_user", Op: "create_user", DefaultRate: 0, Flag: "create-rate", Optional: true},
			{Name: "delete_user", Op: "delete_user", DefaultRate: 0, Flag: "delete-rate", Optional: true},
		},
		Check: func(env *Env) error {
			if !env.WithTags {
				return fmt.Errorf("mixed reads with tags")
			}
			for _, name := range []string{"read", "add_view", "set_pref"} {
				if op, ok := Lookup(name); ok && op.Check != nil {
					if err := op.Check(env); err != nil {
						return fmt.Errorf("%s: %w", name, err)
					}
				}
			}
			return nil
		},
	})
}
