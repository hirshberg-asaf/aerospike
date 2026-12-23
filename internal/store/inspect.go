package store

import (
	"sort"

	astypes "github.com/aerospike/aerospike-client-go/v8/types"

	"github.com/hirshberg-asaf/aerospike/internal/model"
)

// RawRecord is a user record exactly as stored: the views are NOT filtered by
// age or capped, so verification can check the server's own invariants.
type RawRecord struct {
	Prefs      model.Prefs
	Views      []RawView // newest first, ties by ascending item ID
	Generation uint32
	Expiration uint32 // as returned by the server; the client's TTLDontExpire constant means "never"
}

// Inspect reads the raw record. ErrUserNotFound if it does not exist. It is
// specific to the Aerospike store (not part of ProfileStore) and is used by
// the inspect and verify subcommands.
func (a *Aerospike) Inspect(userID int64) (*RawRecord, error) {
	key, err := a.key(a.users, userID, "inspect")
	if err != nil {
		return nil, err
	}
	rec, aerr := a.client.Get(a.pol.Read, key, model.BinPrefs, model.BinViews)
	if aerr != nil {
		if isCode(aerr, astypes.KEY_NOT_FOUND_ERROR) {
			return nil, model.ErrUserNotFound
		}
		return nil, &OpError{Op: "inspect", Err: aerr}
	}
	if rec == nil {
		return nil, model.ErrUserNotFound
	}
	views := DecodeViewMap(rec.Bins[model.BinViews])
	sort.Slice(views, func(i, j int) bool {
		if views[i].TSMillis != views[j].TSMillis {
			return views[i].TSMillis > views[j].TSMillis
		}
		return views[i].ItemID < views[j].ItemID
	})
	return &RawRecord{
		Prefs: DecodePrefs(rec.Bins[model.BinPrefs]), Views: views,
		Generation: rec.Generation, Expiration: rec.Expiration,
	}, nil
}

// Exists reports whether the user record exists.
func (a *Aerospike) Exists(userID int64) (bool, error) {
	key, err := a.key(a.users, userID, "exists")
	if err != nil {
		return false, err
	}
	ok, aerr := a.client.Exists(a.pol.Read, key)
	if aerr != nil {
		return false, &OpError{Op: "exists", Err: aerr}
	}
	return ok, nil
}
