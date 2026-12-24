package store

import (
	"errors"
	"fmt"
	"time"

	as "github.com/aerospike/aerospike-client-go/v8"
	astypes "github.com/aerospike/aerospike-client-go/v8/types"

	"github.com/hirshberg-asaf/aerospike/internal/config"
)

// Policies holds every policy used by the store. All policy construction lives here.
type Policies struct {
	Client *as.ClientPolicy
	Read   *as.BasePolicy
	Batch  *as.BatchPolicy // BatchGet on items; same total timeout as Read
	Write  *as.WritePolicy // item writes; TTL "never expire", default record-exists action
	// CreateOnly and UpdateOnly are Write with the record-exists action fixed.
	// No policy in this package ever uses a replace action.
	CreateOnly *as.WritePolicy
	UpdateOnly *as.WritePolicy
	Delete     *as.WritePolicy // DurableDelete per config
	// Views is the map policy for every put into the views bin: KEY_VALUE_ORDERED
	// (the order applies when the map is created by the first put).
	Views *as.MapPolicy
	Info  *as.InfoPolicy
}

// NewPolicies builds the policies from config. Replica and read-mode policies
// are left at client defaults in phase 1.
func NewPolicies(cfg *config.Config) *Policies {
	cp := as.NewClientPolicy()
	cp.ConnectionQueueSize = cfg.ConnQueueSize
	cp.MinConnectionsPerNode = cfg.MinConnsPerNode
	if cfg.AuthUser != "" {
		cp.User = cfg.AuthUser
		cp.Password = cfg.AuthPassword
	}

	rp := as.NewPolicy()
	rp.TotalTimeout = time.Duration(cfg.ReadTimeoutMS) * time.Millisecond
	bp := as.NewBatchPolicy()
	bp.TotalTimeout = rp.TotalTimeout

	commit := as.COMMIT_ALL
	if cfg.CommitLevel == "master" {
		commit = as.COMMIT_MASTER
	}
	newWrite := func(action as.RecordExistsAction) *as.WritePolicy {
		wp := as.NewWritePolicy(0, as.TTLDontExpire)
		wp.TotalTimeout = time.Duration(cfg.WriteTimeoutMS) * time.Millisecond
		wp.CommitLevel = commit
		wp.RecordExistsAction = action
		return wp
	}
	dp := newWrite(as.UPDATE)
	dp.DurableDelete = cfg.DurableDelete

	return &Policies{
		Client: cp, Read: rp, Batch: bp,
		Write:      newWrite(as.UPDATE),
		CreateOnly: newWrite(as.CREATE_ONLY),
		UpdateOnly: newWrite(as.UPDATE_ONLY),
		Delete:     dp,
		Views:      as.NewMapPolicyWithFlags(as.MapOrder.KEY_VALUE_ORDERED, as.MapWriteFlagsDefault),
		Info:       as.NewInfoPolicy(),
	}
}

// Effective returns the effective policy values for result files (no addresses, no credentials).
func (p *Policies) Effective() map[string]any {
	return map[string]any{
		"read_total_timeout_ms":  p.Read.TotalTimeout.Milliseconds(),
		"write_total_timeout_ms": p.Write.TotalTimeout.Milliseconds(),
		"conn_queue_size":        p.Client.ConnectionQueueSize,
		"min_conns_per_node":     p.Client.MinConnectionsPerNode,
		"limit_conns_to_queue":   p.Client.LimitConnectionsToQueueSize,
		"commit_level":           commitLevelName(p.Write.CommitLevel),
		"durable_delete":         p.Delete.DurableDelete,
		"batch_total_timeout_ms": p.Batch.TotalTimeout.Milliseconds(),
		"read_replica":           fmt.Sprint(p.Read.ReplicaPolicy),
		"read_mode_ap":           fmt.Sprint(p.Read.ReadModeAP),
		"max_retries_read":       p.Read.MaxRetries,
		"max_retries_write":      p.Write.MaxRetries,
		"record_ttl":             "never_expire",
	}
}

// commitLevelName gives the commit level a readable name: the client prints the
// bare number (COMMIT_ALL is 0), which says nothing in a result file.
func commitLevelName(c as.CommitLevel) string {
	switch c {
	case as.COMMIT_ALL:
		return "COMMIT_ALL"
	case as.COMMIT_MASTER:
		return "COMMIT_MASTER"
	}
	return fmt.Sprintf("unknown(%d)", int(c))
}

// Connect opens a client against the configured seeds. Errors are sanitized:
// the client's error text embeds node addresses, so it must not be surfaced.
func Connect(cfg *config.Config, pol *Policies) (*as.Client, error) {
	hosts, err := as.NewHosts(cfg.Seeds...)
	if err != nil {
		return nil, errors.New("AS_SEEDS: invalid host:port list")
	}
	c, aerr := as.NewClientWithPolicyAndHost(pol.Client, hosts...)
	if aerr != nil {
		return nil, fmt.Errorf("connect failed: %s", SafeError(aerr))
	}
	return c, nil
}

// SafeError renders an error without anything that could contain an address.
// *as.AerospikeError.Error() includes the node, so only the result code is kept.
func SafeError(err error) string {
	if err == nil {
		return ""
	}
	if rc, ok := ResultCode(err); ok {
		return "aerospike result_code=" + rc.String()
	}
	var ase as.Error
	if errors.As(err, &ase) {
		return "aerospike error (result code not classified)"
	}
	return fmt.Sprintf("non-aerospike error (%T)", err)
}

// ResultCode returns the Aerospike result code of err, if it is an Aerospike error.
//
// The client has two concrete error types: *as.AerospikeError (what commands
// return) and a separate sentinel type behind as.ErrTimeout, as.ErrKeyNotFound,
// as.ErrConnectionPoolExhausted and friends. errors.As to *as.AerospikeError does
// not match the sentinels, and their code is only reachable through errors.Is,
// so the fallback scans the code range with errors.Is (error path only).
func ResultCode(err error) (astypes.ResultCode, bool) {
	var ae *as.AerospikeError
	if errors.As(err, &ae) {
		return ae.ResultCode, true
	}
	var ase as.Error
	if !errors.As(err, &ase) {
		return 0, false
	}
	for c := astypes.ResultCode(-24); c <= 400; c++ {
		if errors.Is(err, &as.AerospikeError{ResultCode: c}) {
			return c, true
		}
	}
	return 0, false
}
