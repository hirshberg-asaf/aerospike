// Package service implements the read path: one user read, then one tag batch.
package service

import (
	"fmt"

	"github.com/hirshberg-asaf/aerospike/internal/model"
	"github.com/hirshberg-asaf/aerospike/internal/store"
)

// ProfileReader is the read path as a small interface, so decorators (timing,
// later a cache) can wrap the service without changing its callers.
type ProfileReader interface {
	GetProfile(userID int64, withTags bool) (*model.Profile, error)
}

var _ ProfileReader = (*ProfileService)(nil)

// ProfileService is the recommendation read path. It depends only on the store
// interfaces, so a cache decorator or another store plugs in without changes.
type ProfileService struct {
	users store.ProfileStore
	tags  store.TagStore
}

func New(users store.ProfileStore, tags store.TagStore) *ProfileService {
	return &ProfileService{users: users, tags: tags}
}

// GetProfile does step 1 (GetUser) and, when withTags is true and there are
// views, step 2: exactly ONE GetTags for the viewed item IDs. Views keep the
// order returned by the store (newest first). With withTags=false the batch is
// skipped entirely (used to separate the cost of the two steps).
func (s *ProfileService) GetProfile(userID int64, withTags bool) (*model.Profile, error) {
	rec, err := s.users.GetUser(userID)
	if err != nil {
		return nil, err
	}
	p := &model.Profile{UserID: userID, Prefs: rec.Prefs, Views: rec.Views}
	if !withTags || len(rec.Views) == 0 {
		return p, nil
	}
	ids := make([]int64, len(rec.Views))
	for i, v := range rec.Views {
		ids[i] = v.ItemID
	}
	tags, err := s.tags.GetTags(ids)
	if err != nil {
		return nil, fmt.Errorf("profile %d: %w", userID, err)
	}
	for i := range p.Views {
		p.Views[i].Tags = tags[p.Views[i].ItemID] // missing item -> empty, never an error
	}
	return p, nil
}
