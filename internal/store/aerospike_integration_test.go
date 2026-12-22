//go:build integration

package store

import (
	"os"
	"testing"

	as "github.com/aerospike/aerospike-client-go/v8"

	"github.com/hirshberg-asaf/aerospike/internal/config"
	"github.com/hirshberg-asaf/aerospike/internal/model"
)

func integrationEnv(t *testing.T) (*config.Config, *Policies) {
	t.Helper()
	if os.Getenv("AS_SEEDS") == "" {
		t.Skip("AS_SEEDS is not set: skipping integration tests (source your .env first)")
	}
	cfg, err := config.FromEnv()
	if err != nil {
		t.Fatalf("config: %v", err)
	}
	return cfg, NewPolicies(cfg)
}

// TestConnectAndDurableDelete is the step 2 smoke test; the full suite comes in step 7.
func TestConnectAndDurableDelete(t *testing.T) {
	cfg, pol := integrationEnv(t)
	c, err := Connect(cfg, pol)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	if n := len(c.GetNodes()); n < 1 {
		t.Fatalf("expected at least 1 node, got %d", n)
	}
	key, aerr := as.NewKey(cfg.Namespace, cfg.UsersSet, model.ReservedIDBase+2)
	if aerr != nil {
		t.Fatal(SafeError(aerr))
	}
	if aerr := c.Put(pol.Write, key, as.BinMap{model.BinPrefs: map[string]any{"t": 1}}); aerr != nil {
		t.Fatal(SafeError(aerr))
	}
	if _, aerr := c.Delete(pol.Delete, key); aerr != nil {
		t.Fatalf("durable delete not accepted: %s", SafeError(aerr))
	}
}
