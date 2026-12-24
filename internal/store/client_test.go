package store

import (
	"errors"
	"fmt"
	"regexp"
	"testing"

	as "github.com/aerospike/aerospike-client-go/v8"
	astypes "github.com/aerospike/aerospike-client-go/v8/types"

	"github.com/hirshberg-asaf/aerospike/internal/config"
)

// addressLike matches IPv4 addresses, host:port pairs and the dotted host names
// used as test input below (Go type names such as *errors.errorString are fine).
var addressLike = regexp.MustCompile(`\d+\.\d+\.\d+\.\d+|:\d{2,5}\b|\.cluster\.example|node-1`)

func TestSafeErrorKeepsOnlyTheResultCode(t *testing.T) {
	got := SafeError(as.ErrKeyNotFound)
	want := "aerospike result_code=" + astypes.KEY_NOT_FOUND_ERROR.String()
	if got != want {
		t.Fatalf("SafeError = %q, want %q", got, want)
	}
	if addressLike.MatchString(got) {
		t.Errorf("address-like text in %q", got)
	}
}

func TestSafeErrorHidesNonAerospikeText(t *testing.T) {
	raw := errors.New("dial tcp 10.1.2.3:3000: connect: refused by node-1.cluster.example")
	got := SafeError(raw)
	if addressLike.MatchString(got) {
		t.Errorf("address-like text in %q", got)
	}
	if got == "" || got == raw.Error() {
		t.Errorf("unexpected output %q", got)
	}
	if SafeError(nil) != "" {
		t.Error("SafeError(nil) must be empty")
	}
}

func TestSafeErrorThroughWrapping(t *testing.T) {
	wrapped := fmt.Errorf("while reading 10.9.8.7:3000: %w", as.ErrKeyNotFound)
	got := SafeError(wrapped)
	if addressLike.MatchString(got) || got != "aerospike result_code="+astypes.KEY_NOT_FOUND_ERROR.String() {
		t.Errorf("SafeError(wrapped) = %q", got)
	}
}

func TestOpErrorTextIsSafeAndUnwraps(t *testing.T) {
	e := &OpError{Op: "add_view", Err: as.ErrTimeout}
	if addressLike.MatchString(e.Error()) {
		t.Errorf("address-like text in %q", e.Error())
	}
	want := "add_view: aerospike result_code=" + astypes.TIMEOUT.String()
	if e.Error() != want {
		t.Errorf("Error() = %q, want %q", e.Error(), want)
	}
	if rc, ok := ResultCode(e); !ok || rc != astypes.TIMEOUT {
		t.Errorf("ResultCode through OpError = %v, %v", rc, ok)
	}
	if !errors.Is(e, as.ErrTimeout) {
		t.Error("errors.Is must see through OpError")
	}
	plain := &OpError{Op: "x", Err: errors.New("failed at 192.168.0.1:3000")}
	if addressLike.MatchString(plain.Error()) {
		t.Errorf("address-like text in %q", plain.Error())
	}
}

func TestResultCodeNonAerospike(t *testing.T) {
	if _, ok := ResultCode(errors.New("x")); ok {
		t.Error("plain error must not have a result code")
	}
}

// as.ErrTimeout and friends are a different concrete type than *as.AerospikeError;
// both must be classified, otherwise timeouts would be reported as "other".
func TestResultCodeCoversSentinelAndRegularErrors(t *testing.T) {
	cases := []struct {
		name string
		err  error
		want astypes.ResultCode
	}{
		{"sentinel timeout", as.ErrTimeout, astypes.TIMEOUT},
		{"sentinel key not found", as.ErrKeyNotFound, astypes.KEY_NOT_FOUND_ERROR},
		{"sentinel pool exhausted", as.ErrConnectionPoolExhausted, astypes.NO_AVAILABLE_CONNECTIONS_TO_NODE},
		{"regular key exists", &as.AerospikeError{ResultCode: astypes.KEY_EXISTS_ERROR}, astypes.KEY_EXISTS_ERROR},
		{"wrapped sentinel", fmt.Errorf("ctx: %w", as.ErrTimeout), astypes.TIMEOUT},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			rc, ok := ResultCode(tc.err)
			if !ok || rc != tc.want {
				t.Fatalf("ResultCode = %v, %v; want %v", rc, ok, tc.want)
			}
			if got := SafeError(tc.err); got != "aerospike result_code="+tc.want.String() {
				t.Errorf("SafeError = %q", got)
			}
		})
	}
}

func TestEffectivePoliciesAreReadable(t *testing.T) {
	for commit, want := range map[string]string{"all": "COMMIT_ALL", "master": "COMMIT_MASTER"} {
		cfg := &config.Config{
			Seeds: []string{"seed-a:3000"}, Namespace: "ns", UsersSet: "u", ItemsSet: "i", DurableDelete: true,
			ReadTimeoutMS: 100, WriteTimeoutMS: 200, ConnQueueSize: 256, MinConnsPerNode: 64, CommitLevel: commit,
		}
		eff := NewPolicies(cfg).Effective()
		if eff["commit_level"] != want {
			t.Errorf("commit level %q is reported as %v, want %s", commit, eff["commit_level"], want)
		}
		if eff["durable_delete"] != true || eff["read_total_timeout_ms"] != int64(100) || eff["write_total_timeout_ms"] != int64(200) {
			t.Errorf("effective values: %v", eff)
		}
		for k, v := range eff {
			if s, ok := v.(string); ok && addressLike.MatchString(s) {
				t.Errorf("%s = %q looks like an address", k, s)
			}
		}
	}
}
