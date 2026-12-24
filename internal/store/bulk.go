package store

import (
	"fmt"
	"regexp"
	"strings"

	as "github.com/aerospike/aerospike-client-go/v8"

	"github.com/hirshberg-asaf/aerospike/internal/model"
)

// LoadUser is the bulk-load write: it creates or overwrites one user record in
// ONE command. An active user gets prefs and all its views in a single Operate
// (a put of the prefs bin plus one ordered-map put per view, so the views map is
// created KEY_VALUE_ORDERED); a user without views gets a plain Put of prefs.
// It is not part of ProfileStore: only the loader uses it. Re-running it over
// existing records overwrites prefs and merges the views into the existing map;
// use --truncate for a clean load.
func (a *Aerospike) LoadUser(userID int64, prefs model.Prefs, views []model.View) error {
	key, err := a.key(a.users, userID, "load_user")
	if err != nil {
		return err
	}
	pm := map[string]any(prefs)
	if len(views) == 0 {
		if aerr := a.client.Put(a.pol.Write, key, as.BinMap{model.BinPrefs: pm}); aerr != nil {
			return &OpError{Op: "load_user", Err: aerr}
		}
		return nil
	}
	ops := make([]*as.Operation, 0, len(views)+1)
	ops = append(ops, as.PutOp(as.NewBin(model.BinPrefs, pm)))
	for _, v := range views {
		ops = append(ops, as.MapPutOp(a.pol.Views, model.BinViews, v.ItemID, v.TS.UnixMilli()))
	}
	if _, aerr := a.client.Operate(a.pol.Write, key, ops...); aerr != nil {
		return &OpError{Op: "load_user", Err: aerr}
	}
	return nil
}

// Truncate empties the users and items sets of the configured namespace. The
// server call is asynchronous; per the client docs, records written after it
// returns get a later last-update time and are not removed.
func (a *Aerospike) Truncate() error {
	for _, set := range []string{a.users, a.items} {
		if aerr := a.client.Truncate(a.pol.Info, a.ns, set, nil); aerr != nil {
			return &OpError{Op: "truncate", Err: aerr}
		}
	}
	return nil
}

// Namespace and set names, for messages that must say what will be touched.
func (a *Aerospike) Namespace() string { return a.ns }
func (a *Aerospike) UsersSet() string  { return a.users }
func (a *Aerospike) ItemsSet() string  { return a.items }

// setInfoKeys are the only statistics ever read from a set's info output (all
// numeric): the object count and the data size figures used to calibrate sizes.
var setInfoKeys = []string{"objects", "tombstones", "data_used_bytes", "memory_data_bytes", "device_data_bytes"}

var digits = regexp.MustCompile(`^[0-9]+$`)

// ParseSetInfo extracts the allowlisted numeric statistics of one set from an
// info response. The response is a list of entries separated by ';', each a list
// of key=value fields separated by ':'. An entry that names a different set is
// skipped; an entry without a set field is accepted (a per-set command).
func ParseSetInfo(resp, set string) map[string]string {
	for _, entry := range strings.Split(strings.TrimSpace(resp), ";") {
		fields := map[string]string{}
		for _, f := range strings.Split(entry, ":") {
			if i := strings.Index(f, "="); i > 0 {
				fields[f[:i]] = f[i+1:]
			}
		}
		if s, ok := fields["set"]; ok && s != set {
			continue
		}
		out := map[string]string{}
		for _, k := range setInfoKeys {
			if v, ok := fields[k]; ok && digits.MatchString(v) {
				out[k] = v
			}
		}
		if len(out) > 0 {
			return out
		}
	}
	return map[string]string{}
}

// SetInfo returns, per node (in cluster order, no names), the numeric statistics
// of one set. Command names are NOT verified against the docs; see the log.
func (a *Aerospike) SetInfo(set string) ([]map[string]string, error) {
	var out []map[string]string
	for _, n := range a.client.GetNodes() {
		var got map[string]string
		for _, cmd := range []string{fmt.Sprintf("sets/%s/%s", a.ns, set), "sets"} {
			resp, aerr := n.RequestInfo(a.pol.Info, cmd)
			if aerr != nil {
				return nil, &OpError{Op: "set_info", Err: aerr}
			}
			if got = ParseSetInfo(resp[cmd], set); got["objects"] != "" {
				break
			}
		}
		out = append(out, got)
	}
	return out, nil
}
