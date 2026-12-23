// Package store holds the persistence interfaces and their implementations:
// Aerospike (aerospike.go) and an in-memory fake with the same semantics (memory.go).
package store

import (
	"sync"
	"time"

	"github.com/hirshberg-asaf/aerospike/internal/model"
)

// The interfaces take no context.Context: the Aerospike Go client enforces
// policy timeouts, and faking cancellation would be misleading.

// ProfileStore is the user record: preferences plus recent views.
type ProfileStore interface {
	// CreateUser writes prefs only. ErrUserExists if the user is present.
	CreateUser(userID int64, prefs model.Prefs) error
	// AddView records a view atomically (dedup by item, drop views older than
	// MaxViewAge, keep the newest MaxViews). ErrUserNotFound if the user is absent;
	// it never creates a record and never touches prefs.
	AddView(userID, itemID int64, ts time.Time) error
	// SetPreferences replaces prefs only. ErrUserNotFound if the user is absent.
	SetPreferences(userID int64, prefs model.Prefs) error
	// GetUser returns prefs and at most MaxViews views, newest first, none older
	// than MaxViewAge. ErrUserNotFound if absent.
	GetUser(userID int64) (*model.UserRecord, error)
	// DeleteUser removes the record. Deleting a missing user is not an error.
	DeleteUser(userID int64) error
}

// TagStore is the item catalog.
type TagStore interface {
	PutItemTags(itemID int64, tags []string) error
	// GetTags returns an entry for every requested ID; items without a record
	// get an empty (non-nil) slice, not an error.
	GetTags(itemIDs []int64) (map[int64][]string, error)
}

// Clock lets tests control time.
type Clock interface {
	Now() time.Time
}

// SystemClock is the real clock.
type SystemClock struct{}

func (SystemClock) Now() time.Time { return time.Now() }

// FakeClock is a settable clock for tests.
type FakeClock struct {
	mu sync.Mutex
	t  time.Time
}

func NewFakeClock(t time.Time) *FakeClock { return &FakeClock{t: t} }

func (c *FakeClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.t
}

func (c *FakeClock) Set(t time.Time) {
	c.mu.Lock()
	c.t = t
	c.mu.Unlock()
}

func (c *FakeClock) Advance(d time.Duration) {
	c.mu.Lock()
	c.t = c.t.Add(d)
	c.mu.Unlock()
}
