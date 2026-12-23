package metrics

import (
	"fmt"
	"strings"
	"time"

	"github.com/hirshberg-asaf/aerospike/internal/model"
	"github.com/hirshberg-asaf/aerospike/internal/service"
	"github.com/hirshberg-asaf/aerospike/internal/store"
)

// Operation names recorded by the decorators. user_get and tags_batch are timed
// separately on purpose: the tag batch read is the main design risk.
const (
	OpUserGet      = "user_get"
	OpTagsBatch    = "tags_batch"
	OpProfileTotal = "profile_total"
	OpAddView      = "add_view"
	OpSetPref      = "set_pref"
	OpCreateUser   = "create_user"
	OpDeleteUser   = "delete_user"
	OpPutItemTags  = "put_item_tags"
)

// Store times every call of a ProfileStore and a TagStore. It implements both
// interfaces, so it drops in wherever the plain stores are used.
type Store struct {
	users store.ProfileStore
	tags  store.TagStore
	rec   *Recorder
}

var (
	_ store.ProfileStore = (*Store)(nil)
	_ store.TagStore     = (*Store)(nil)
)

func WrapStore(users store.ProfileStore, tags store.TagStore, rec *Recorder) *Store {
	return &Store{users: users, tags: tags, rec: rec}
}

// timed runs f and records its duration and outcome under name.
func (s *Store) timed(name string, f func() error) error {
	t0 := time.Now()
	err := f()
	s.rec.Record(name, time.Since(t0), err)
	return err
}

func (s *Store) CreateUser(userID int64, prefs model.Prefs) error {
	return s.timed(OpCreateUser, func() error { return s.users.CreateUser(userID, prefs) })
}

func (s *Store) AddView(userID, itemID int64, ts time.Time) error {
	return s.timed(OpAddView, func() error { return s.users.AddView(userID, itemID, ts) })
}

func (s *Store) SetPreferences(userID int64, prefs model.Prefs) error {
	return s.timed(OpSetPref, func() error { return s.users.SetPreferences(userID, prefs) })
}

func (s *Store) GetUser(userID int64) (rec *model.UserRecord, err error) {
	err = s.timed(OpUserGet, func() error { rec, err = s.users.GetUser(userID); return err })
	return rec, err
}

func (s *Store) DeleteUser(userID int64) error {
	return s.timed(OpDeleteUser, func() error { return s.users.DeleteUser(userID) })
}

func (s *Store) PutItemTags(itemID int64, tags []string) error {
	return s.timed(OpPutItemTags, func() error { return s.tags.PutItemTags(itemID, tags) })
}

func (s *Store) GetTags(itemIDs []int64) (out map[int64][]string, err error) {
	err = s.timed(OpTagsBatch, func() error { out, err = s.tags.GetTags(itemIDs); return err })
	return out, err
}

// Service times the whole read path as profile_total.
type Service struct {
	next service.ProfileReader
	rec  *Recorder
}

var _ service.ProfileReader = (*Service)(nil)

func WrapService(next service.ProfileReader, rec *Recorder) *Service {
	return &Service{next: next, rec: rec}
}

func (s *Service) GetProfile(userID int64, withTags bool) (p *model.Profile, err error) {
	t0 := time.Now()
	p, err = s.next.GetProfile(userID, withTags)
	s.rec.Record(OpProfileTotal, time.Since(t0), err)
	return p, err
}

// FormatTable renders a snapshot as a fixed-width text table (latencies in microseconds).
func FormatTable(s Snapshot) string {
	var b strings.Builder
	fmt.Fprintf(&b, "%-14s %8s %7s %7s %9s %6s %9s %9s %9s %9s %9s\n",
		"operation", "count", "ok", "timeout", "not_found", "other", "p50(us)", "p90(us)", "p99(us)", "p99.9(us)", "max(us)")
	for _, o := range s.Ops {
		fmt.Fprintf(&b, "%-14s %8d %7d %7d %9d %6d %9d %9d %9d %9d %9d\n",
			o.Name, o.Count, o.OK, o.Timeout, o.NotFound, o.Other, o.P50, o.P90, o.P99, o.P999, o.Max)
	}
	return b.String()
}
