package store

import (
	"maps"
	"slices"
	"sync"
	"time"

	"github.com/hirshberg-asaf/aerospike/internal/model"
)

// Memory is an in-memory fake of ProfileStore and TagStore with the same
// semantics as the Aerospike implementation: CREATE_ONLY / UPDATE_ONLY, dedup by
// item (last write wins), age removal, trim to MaxViews, idempotent delete.
// Safe for concurrent use. Ties at the trim boundary are broken by ascending
// item ID, which is the fake's own choice (the server's behavior is not asserted).
type Memory struct {
	mu    sync.Mutex
	clock Clock
	users map[int64]*memUser
	items map[int64][]string

	getTagsCalls int
}

type memUser struct {
	prefs model.Prefs
	views map[int64]int64 // item ID -> unix ms
}

var (
	_ ProfileStore = (*Memory)(nil)
	_ TagStore     = (*Memory)(nil)
)

func NewMemory(clock Clock) *Memory {
	return &Memory{clock: clock, users: map[int64]*memUser{}, items: map[int64][]string{}}
}

// GetTagsCalls returns how many times GetTags was called (to prove that
// withTags=false skips the batch).
func (m *Memory) GetTagsCalls() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.getTagsCalls
}

// HasUser reports whether a record exists (tests use it to prove "no record created").
func (m *Memory) HasUser(userID int64) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	_, ok := m.users[userID]
	return ok
}

func (m *Memory) CreateUser(userID int64, prefs model.Prefs) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if _, ok := m.users[userID]; ok {
		return model.ErrUserExists
	}
	m.users[userID] = &memUser{prefs: maps.Clone(prefs), views: map[int64]int64{}}
	return nil
}

func (m *Memory) AddView(userID, itemID int64, ts time.Time) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	u, ok := m.users[userID]
	if !ok {
		return model.ErrUserNotFound
	}
	u.views[itemID] = ts.UnixMilli()
	cutoff := m.clock.Now().Add(-model.MaxViewAge).UnixMilli()
	for id, t := range u.views {
		if t < cutoff {
			delete(u.views, id)
		}
	}
	if len(u.views) > model.MaxViews {
		raw := make([]RawView, 0, len(u.views))
		for id, t := range u.views {
			raw = append(raw, RawView{ItemID: id, TSMillis: t})
		}
		slices.SortFunc(raw, func(a, b RawView) int {
			if a.TSMillis != b.TSMillis {
				return int(b.TSMillis - a.TSMillis) // newest first
			}
			return int(a.ItemID - b.ItemID)
		})
		for _, r := range raw[model.MaxViews:] {
			delete(u.views, r.ItemID)
		}
	}
	return nil
}

func (m *Memory) SetPreferences(userID int64, prefs model.Prefs) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	u, ok := m.users[userID]
	if !ok {
		return model.ErrUserNotFound
	}
	u.prefs = maps.Clone(prefs)
	return nil
}

func (m *Memory) GetUser(userID int64) (*model.UserRecord, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	u, ok := m.users[userID]
	if !ok {
		return nil, model.ErrUserNotFound
	}
	raw := make([]RawView, 0, len(u.views))
	for id, t := range u.views {
		raw = append(raw, RawView{ItemID: id, TSMillis: t})
	}
	return &model.UserRecord{Prefs: maps.Clone(u.prefs), Views: SelectViews(raw, m.clock.Now())}, nil
}

func (m *Memory) DeleteUser(userID int64) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	delete(m.users, userID)
	return nil
}

func (m *Memory) PutItemTags(itemID int64, tags []string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.items[itemID] = slices.Clone(tags)
	return nil
}

func (m *Memory) GetTags(itemIDs []int64) (map[int64][]string, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.getTagsCalls++
	out := make(map[int64][]string, len(itemIDs))
	for _, id := range itemIDs {
		if t, ok := m.items[id]; ok {
			out[id] = slices.Clone(t)
		} else {
			out[id] = []string{}
		}
	}
	return out, nil
}

// LoadUser mirrors Aerospike.LoadUser: create or overwrite the record, prefs
// replaced, views merged into the existing map.
func (m *Memory) LoadUser(userID int64, prefs model.Prefs, views []model.View) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	u, ok := m.users[userID]
	if !ok {
		u = &memUser{views: map[int64]int64{}}
		m.users[userID] = u
	}
	u.prefs = maps.Clone(prefs)
	for _, v := range views {
		u.views[v.ItemID] = v.TS.UnixMilli()
	}
	return nil
}

// Truncate empties users and items.
func (m *Memory) Truncate() error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.users = map[int64]*memUser{}
	m.items = map[int64][]string{}
	return nil
}

// UserCount and ItemCount report how many records exist (loader tests).
func (m *Memory) UserCount() int { m.mu.Lock(); defer m.mu.Unlock(); return len(m.users) }
func (m *Memory) ItemCount() int { m.mu.Lock(); defer m.mu.Unlock(); return len(m.items) }
