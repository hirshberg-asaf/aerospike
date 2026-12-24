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
}

// Worker is one closed-loop worker: it owns its deterministic RNG.
type Worker struct {
	ID  int
	Rng *rand.Rand
	Env *Env
}

// Op is one benchmarkable operation.
type Op struct {
	Name string
	// Primary is the recorder name (see package metrics) whose counts and errors
	// define throughput and the error rate of a run of this operation.
	Primary string
	Run     func(w *Worker) error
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
	if op.Name == "" || op.Run == nil || op.Primary == "" {
		panic("bench: an operation needs a name, a primary metric and a Run function")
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
