package store

import (
	"fmt"
	"time"

	as "github.com/aerospike/aerospike-client-go/v8"
	astypes "github.com/aerospike/aerospike-client-go/v8/types"

	"github.com/hirshberg-asaf/aerospike/internal/config"
	"github.com/hirshberg-asaf/aerospike/internal/model"
)

// OpError wraps a client error with the operation name. Its text is built with
// SafeError, so printing it never leaks a node address; Unwrap still exposes the
// original for errors.Is / errors.As and ResultCode.
type OpError struct {
	Op  string
	Err error
}

func (e *OpError) Error() string { return e.Op + ": " + SafeError(e.Err) }
func (e *OpError) Unwrap() error { return e.Err }

// Aerospike implements ProfileStore and TagStore with Model A: one record per
// user (set users: prefs, views) and one per item (set items: tags).
type Aerospike struct {
	client *as.Client
	pol    *Policies
	ns     string
	users  string
	items  string
	clock  Clock
}

var (
	_ ProfileStore = (*Aerospike)(nil)
	_ TagStore     = (*Aerospike)(nil)
)

func NewAerospike(client *as.Client, pol *Policies, cfg *config.Config, clock Clock) *Aerospike {
	return &Aerospike{client: client, pol: pol, ns: cfg.Namespace, users: cfg.UsersSet, items: cfg.ItemsSet, clock: clock}
}

func (a *Aerospike) key(set string, id int64, op string) (*as.Key, error) {
	k, aerr := as.NewKey(a.ns, set, id)
	if aerr != nil {
		return nil, &OpError{Op: op, Err: aerr}
	}
	return k, nil
}

// isCode reports whether err (non-nil) carries the given Aerospike result code.
// Errors are mapped by result code, never by message text.
func isCode(err error, code astypes.ResultCode) bool {
	rc, ok := ResultCode(err)
	return ok && rc == code
}

// CreateUser: Put of prefs only, CREATE_ONLY.
func (a *Aerospike) CreateUser(userID int64, prefs model.Prefs) error {
	key, err := a.key(a.users, userID, "create_user")
	if err != nil {
		return err
	}
	aerr := a.client.Put(a.pol.CreateOnly, key, as.BinMap{model.BinPrefs: map[string]any(prefs)})
	if aerr == nil {
		return nil
	}
	if isCode(aerr, astypes.KEY_EXISTS_ERROR) {
		return model.ErrUserExists
	}
	return &OpError{Op: "create_user", Err: aerr}
}

// AddView is ONE Operate with UPDATE_ONLY: ordered-map put, remove everything
// older than the cutoff, trim to the newest MaxViews. Verified by the spike on
// the cluster; the results (OpResults) are ignored.
func (a *Aerospike) AddView(userID, itemID int64, ts time.Time) error {
	key, err := a.key(a.users, userID, "add_view")
	if err != nil {
		return err
	}
	cutoff := a.clock.Now().Add(-model.MaxViewAge).UnixMilli()
	_, aerr := a.client.Operate(a.pol.UpdateOnly, key,
		as.MapPutOp(a.pol.Views, model.BinViews, itemID, ts.UnixMilli()),
		as.MapRemoveByValueRangeOp(model.BinViews, nil, cutoff, as.MapReturnType.COUNT),
		as.MapRemoveByRankRangeOp(model.BinViews, -model.MaxViews, as.MapReturnType.NONE|as.MapReturnType.INVERTED),
	)
	if aerr == nil {
		return nil
	}
	if isCode(aerr, astypes.KEY_NOT_FOUND_ERROR) {
		return model.ErrUserNotFound
	}
	return &OpError{Op: "add_view", Err: aerr}
}

// SetPreferences: Put of prefs only, UPDATE_ONLY (never a replace action).
func (a *Aerospike) SetPreferences(userID int64, prefs model.Prefs) error {
	key, err := a.key(a.users, userID, "set_preferences")
	if err != nil {
		return err
	}
	aerr := a.client.Put(a.pol.UpdateOnly, key, as.BinMap{model.BinPrefs: map[string]any(prefs)})
	if aerr == nil {
		return nil
	}
	if isCode(aerr, astypes.KEY_NOT_FOUND_ERROR) {
		return model.ErrUserNotFound
	}
	return &OpError{Op: "set_preferences", Err: aerr}
}

// GetUser: Get of prefs and views, then the pure decode/filter/sort functions.
func (a *Aerospike) GetUser(userID int64) (*model.UserRecord, error) {
	key, err := a.key(a.users, userID, "get_user")
	if err != nil {
		return nil, err
	}
	rec, aerr := a.client.Get(a.pol.Read, key, model.BinPrefs, model.BinViews)
	if aerr != nil {
		if isCode(aerr, astypes.KEY_NOT_FOUND_ERROR) {
			return nil, model.ErrUserNotFound
		}
		return nil, &OpError{Op: "get_user", Err: aerr}
	}
	if rec == nil {
		return nil, model.ErrUserNotFound
	}
	return &model.UserRecord{
		Prefs: DecodePrefs(rec.Bins[model.BinPrefs]),
		Views: SelectViews(DecodeViewMap(rec.Bins[model.BinViews]), a.clock.Now()),
	}, nil
}

// DeleteUser: Delete with the durable-delete policy. A missing user is not an error.
func (a *Aerospike) DeleteUser(userID int64) error {
	key, err := a.key(a.users, userID, "delete_user")
	if err != nil {
		return err
	}
	_, aerr := a.client.Delete(a.pol.Delete, key)
	if aerr == nil || isCode(aerr, astypes.KEY_NOT_FOUND_ERROR) {
		return nil
	}
	return &OpError{Op: "delete_user", Err: aerr}
}

// PutItemTags: Put of the tags bin.
func (a *Aerospike) PutItemTags(itemID int64, tags []string) error {
	key, err := a.key(a.items, itemID, "put_item_tags")
	if err != nil {
		return err
	}
	if aerr := a.client.Put(a.pol.Write, key, as.BinMap{model.BinTags: tags}); aerr != nil {
		return &OpError{Op: "put_item_tags", Err: aerr}
	}
	return nil
}

// GetTags: one BatchGet. A nil record at a position means "no tags".
func (a *Aerospike) GetTags(itemIDs []int64) (map[int64][]string, error) {
	out := make(map[int64][]string, len(itemIDs))
	if len(itemIDs) == 0 {
		return out, nil
	}
	keys := make([]*as.Key, len(itemIDs))
	for i, id := range itemIDs {
		k, err := a.key(a.items, id, "get_tags")
		if err != nil {
			return nil, err
		}
		keys[i] = k
	}
	recs, aerr := a.client.BatchGet(a.pol.Batch, keys, model.BinTags)
	if aerr != nil {
		return nil, &OpError{Op: "get_tags", Err: aerr}
	}
	if len(recs) != len(itemIDs) {
		return nil, fmt.Errorf("get_tags: batch returned %d records for %d keys", len(recs), len(itemIDs))
	}
	for i, id := range itemIDs {
		if recs[i] == nil {
			out[id] = []string{}
			continue
		}
		out[id] = DecodeTags(recs[i].Bins[model.BinTags])
	}
	return out, nil
}
